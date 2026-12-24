package check

import (
	"context"
	"fmt"
)

// question asks an extension something with a known answer.
type question struct {
	// prepare installs the extension, and adds data and an index.
	prepare string
	// ask returns one text. It runs without table scans, so that the answer
	// comes from the index.
	ask    string
	answer string
}

// questions has one entry for each extension in the image. An installed
// extension without an entry is a problem.
var questions = map[string]question{
	"plpgsql": {
		prepare: `create function check_plpgsql(n int) returns int language plpgsql as 'begin return n * 2; end'`,
		ask:     `select check_plpgsql(21)::text`,
		answer:  "42",
	},
	"hstore": {
		prepare: `create extension hstore;
			create table check_hstore as select n, hstore('key', n::text) as h from generate_series(1, 1000) n;
			create index on check_hstore using gin (h)`,
		ask:    `select string_agg(n::text, ',') from check_hstore where h @> 'key=>500'`,
		answer: "500",
	},
	"pg_trgm": {
		prepare: `create extension pg_trgm;
			create table check_pg_trgm as select 'word ' || n as w from generate_series(1, 1000) n;
			create index on check_pg_trgm using gin (w gin_trgm_ops)`,
		ask:    `select string_agg(w, ',' order by w) from check_pg_trgm where w like '%rd 99%'`,
		answer: "word 99,word 990,word 991,word 992,word 993,word 994,word 995,word 996,word 997,word 998,word 999",
	},
}

// PrepareExtensions installs extensions with their test data. A case calls it
// at its start, and the check asks the questions at the end.
func PrepareExtensions(ctx context.Context, dsn string, names ...string) error {
	c, err := connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	for _, name := range names {
		q, ok := questions[name]
		if !ok {
			return fmt.Errorf("extension %s has no question", name)
		}
		if _, err := c.Exec(ctx, q.prepare); err != nil {
			return fmt.Errorf("extension %s: %w", name, err)
		}
	}
	return nil
}

// askExtensions asks each installed extension in the main database.
func askExtensions(ctx context.Context, dsn string) (problems []string, _ error) {
	c, err := connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer c.Close(ctx)
	if _, err := c.Exec(ctx, "set enable_seqscan = off"); err != nil {
		return nil, err
	}
	// Postgres installs plpgsql itself, so it can be there without test data.
	installed, err := column(ctx, c, `select extname from pg_extension
		where extname <> 'plpgsql' or to_regproc('check_plpgsql') is not null order by extname`)
	if err != nil {
		return nil, err
	}
	for _, name := range installed {
		q, ok := questions[name]
		if !ok {
			problems = append(problems, name+" has no question with a known answer")
			continue
		}
		var answer *string
		if err := c.QueryRow(ctx, q.ask).Scan(&answer); err != nil {
			problems = append(problems, name+": "+err.Error())
		} else if answer == nil || *answer != q.answer {
			problems = append(problems, name+" gives a wrong answer")
		}
	}
	return problems, nil
}
