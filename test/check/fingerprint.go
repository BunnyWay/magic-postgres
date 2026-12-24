package check

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
)

// catalogs hold the structure: tables, rights, functions, users, and so on. A
// restore copies them exactly, so we compare them like normal tables. The
// value lists the columns that Postgres changes on its own.
var catalogs = map[string]string{
	"pg_attrdef": "", "pg_attribute": "", "pg_auth_members": "", "pg_authid": "", "pg_cast": "",
	"pg_collation": "", "pg_constraint": "", "pg_db_role_setting": "", "pg_default_acl": "",
	"pg_depend": "", "pg_description": "", "pg_enum": "", "pg_event_trigger": "", "pg_extension": "",
	"pg_index": "", "pg_inherits": "", "pg_language": "", "pg_largeobject": "",
	"pg_largeobject_metadata": "", "pg_namespace": "", "pg_opclass": "", "pg_operator": "",
	"pg_partitioned_table": "", "pg_policy": "", "pg_proc": "", "pg_publication": "",
	"pg_range": "", "pg_rewrite": "", "pg_sequence": "", "pg_shdescription": "",
	"pg_statistic_ext": "", "pg_tablespace": "", "pg_trigger": "", "pg_type": "",
	"pg_class":    "relpages,reltuples,relallvisible,relallfrozen,relfrozenxid,relminmxid",
	"pg_database": "datfrozenxid,datminmxid",
}

// fingerprint describes all data of a server.
type fingerprint struct {
	// tables has the row count and a sum over all rows, for each table.
	tables map[string]string
	// sequences has the last value, counted in the direction of the sequence.
	sequences map[string]int64
}

func takeFingerprint(ctx context.Context, dsn string) (fingerprint, error) {
	f := fingerprint{tables: map[string]string{}, sequences: map[string]int64{}}
	err := eachDatabase(ctx, dsn, func(database string, c *pgx.Conn) error {
		if _, err := c.Exec(ctx, "set timezone = 'UTC'; set datestyle = 'ISO'; set extra_float_digits = 1; set bytea_output = 'hex'"); err != nil {
			return err
		}
		sum := func(name, table, row string) error {
			var text string
			err := c.QueryRow(ctx, `select count(*) || ' rows, sum ' || coalesce(sum(hashtextextended(`+row+`, 0)::numeric), 0)
				from `+table+` t`).Scan(&text)
			f.tables[database+"."+name] = text
			return err
		}
		for name, volatile := range catalogs {
			if err := sum(name, "pg_catalog."+name, "(to_jsonb(t) - string_to_array('"+volatile+"', ','))::text"); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		// A crash empties unlogged tables, so a restore does too.
		tables, err := column(ctx, c, `select format('%I.%I', nspname, relname) from pg_class c
			join pg_namespace n on n.oid = relnamespace
			where relkind in ('r', 'm') and relpersistence = 'p' and nspname not in ('pg_catalog', 'information_schema')`)
		if err != nil {
			return err
		}
		for _, name := range tables {
			if err := sum(name, name, "t::text"); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
		rows, err := c.Query(ctx, `select seqrelid::regclass::text, pg_sequence_last_value(seqrelid) * sign(seqincrement)::bigint
			from pg_sequence where pg_sequence_last_value(seqrelid) is not null`)
		if err != nil {
			return err
		}
		var name string
		var value int64
		_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error {
			f.sequences[database+"."+name] = value
			return nil
		})
		return err
	})
	return f, err
}

// compare returns the differences between the live database and a copy.
func (live fingerprint) compare(copied fingerprint) (problems []string) {
	for name, want := range live.tables {
		got, ok := copied.tables[name]
		switch {
		case !ok:
			problems = append(problems, name+" is missing in the restored copy")
		case got != want:
			problems = append(problems, fmt.Sprintf("%s is different in the restored copy: %s, and not %s", name, got, want))
		}
	}
	for name := range copied.tables {
		if _, ok := live.tables[name]; !ok {
			problems = append(problems, name+" exists only in the restored copy")
		}
	}
	// Postgres writes sequences ahead of time. So a copy can skip some values,
	// but it must never give a value again.
	for name, want := range live.sequences {
		if got, ok := copied.sequences[name]; !ok || got < want {
			problems = append(problems, "sequence "+name+" goes back in the restored copy")
		}
	}
	sort.Strings(problems)
	return problems
}
