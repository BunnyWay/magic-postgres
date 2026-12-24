package collation

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/jackc/pgx/v5"
)

// databases lists all databases. Template 0 has a fixed number, and it is
// pristine as long as nobody can connect to it. Postgres sets the limit -2 when
// it did not complete a "drop database". Nobody can ever use such a database.
const databases = `
select datname::text, datallowconn, oid = 4 and datistemplate and not datallowconn,
	datlocprovider::text, datcollate, datctype, coalesce(datlocale, ''),
	coalesce(datcollversion, ''), coalesce(pg_database_collation_actual_version(oid), '')
from pg_database where datconnlimit <> -2 order by datname`

// objects lists the indexes and split tables of one database, with their
// collations. The indexes of Postgres itself use only "C", so the list needs no
// exception for them.
//
// The columns of an index name most collations. Two kinds do not appear there:
//   - collations inside a type: a range, a composite type, or jsonb, which
//     always compares with the default of the database;
//   - collations inside an expression or a condition. Only the stored form of
//     the expression has them. An "=" between texts compares bytes, so
//     "where status = 'active'" does not count.
//
// Some extensions also use the default of the database, for a column with any
// collation: they compare or cut the text in small letters.
//
// It reports a few indexes too many, for example hash indexes.
const objects = `
with recursive entry as (
	select i.indexrelid as id, 'index' as kind, i.indcollation::oid[] as named,
		concat(i.indexprs::text, i.indpred::text) as tree
	from pg_index i join pg_class c on c.oid = i.indexrelid
	where c.relkind = 'i' and c.relpersistence <> 't' and i.indisvalid
	union all
	select p.partrelid, 'partition', p.partcollation::oid[], coalesce(p.partexprs::text, '')
	from pg_partitioned_table p
	where p.partstrat = 'r' or exists (select from pg_collation c where c.oid = any (p.partcollation::oid[]) and not c.collisdeterministic)
), part as (
	select e.id, a.atttypid as type, 0::oid as rules
	from entry e join pg_attribute a on a.attrelid = e.id
	left join pg_index i on i.indexrelid = e.id
	left join pg_partitioned_table p on p.partrelid = e.id
	where a.attnum between 1 and i.indnkeyatts or a.attnum = any (p.partattrs::int2[])
	union
	select part.id, inner_type.type, inner_type.rules
	from part join pg_type t on t.oid = part.type
	cross join lateral (
		select t.typbasetype, 0::oid where t.typtype = 'd'
		union all select t.typelem, 0::oid where t.typcategory = 'A'
		union all select a.atttypid, a.attcollation from pg_attribute a
			where t.typtype = 'c' and a.attrelid = t.typrelid and a.attnum > 0 and not a.attisdropped
		union all select r.rngsubtype, r.rngcollation from pg_range r where t.oid in (r.rngtypid, r.rngmultitypid)
	) inner_type (type, rules)
), used as (
	select id, unnest(named) as rules from entry
	union select id, rules from part
	union select id, 100::oid from part where type = 'jsonb'::regtype
	union select i.indexrelid, 100::oid from pg_index i join pg_opclass o on o.oid = any (i.indclass::oid[])
		where o.opcname in ('citext_ops', 'citext_pattern_ops', 'gin_trgm_ops', 'gist_trgm_ops')
	union
	select id, regexp_split_to_table(trim(found[1]), ' +')::oid
	from entry cross join lateral regexp_matches(
		regexp_replace(tree, '\{(SCALARARRAY)?OPEXPR :opno (98|531|1054|1057) [^{}]*?:inputcollid 100 ', '', 'g'),
		':inputcollids? (?:\(o )?([0-9 ]+)', 'g') as found
	where tree <> ''
)
select concat(c.relnamespace::regnamespace, '.', quote_ident(c.relname)), e.kind, array_agg(distinct u.rules::int8 order by u.rules::int8)
from entry e join pg_class c on c.oid = e.id join used u on u.id = e.id
where u.rules <> 0
group by 1, 2`

// evidence reads one database in one answer. The answer is one line, also for
// the single-user mode. "Readable" tells if this Postgres stores expressions in
// the form that "objects" understands: the views of Postgres itself always have
// a collation. "Collations" has all collations, also those that nothing uses.
const evidence = `
select jsonb_build_object(
	'Readable', exists (select from pg_rewrite where ev_action::text ~ ':inputcollid [1-9]'),
	'Collations', (select jsonb_agg(jsonb_build_object(
		'OID', oid::int8, 'Name', concat(collnamespace::regnamespace, '.', quote_ident(collname)), 'Provider', collprovider::text,
		'Collate', coalesce(collcollate, ''), 'Ctype', coalesce(collctype, ''), 'Locale', coalesce(colllocale, ''),
		'Recorded', coalesce(collversion, ''), 'Actual', coalesce(pg_collation_actual_version(oid), '')) order by oid)
		from pg_collation where collprovider <> 'd'),
	'Objects', (select jsonb_agg(jsonb_build_object('Name', name, 'Kind', kind, 'Collations', rules) order by name, kind)
		from (` + objects + `) as o (name, kind, rules))
)::text as answer`

// session are options for each connection. Settings of the customer must not
// change the answers, and a trigger of the customer must not run.
var session = [][2]string{
	{"event_triggers", "off"},
	{"role", "none"},
	{"search_path", "pg_catalog"},
	{"default_transaction_read_only", "on"},
	{"statement_timeout", "0"},
	{"transaction_timeout", "0"},
	{"client_encoding", "UTF8"},
}

// Alone are the statements that read one database in the single-user mode of
// Postgres. Give the last answer to Read.
func Alone() []string {
	var all []string
	for _, option := range session {
		all = append(all, "select pg_catalog.set_config('"+option[0]+"', '"+option[1]+"', false)")
	}
	return append(all, "begin isolation level repeatable read, read only", strings.Join(strings.Fields(evidence), " "))
}

// Inspect reads the evidence from all databases of a server. The user must be
// an administrator. Call it before others can connect, and while no job of the
// customer runs.
//
// It connects to each database, so it can take some time. Set a limit in the
// context. A database that is Closed has a Problem, until Read gets its answer.
func Inspect(ctx context.Context, config *pgx.ConnConfig) ([]Database, error) {
	var list []Database
	err := look(ctx, config, config.Database, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, databases)
		if err != nil {
			return err
		}
		var d Database
		var open bool
		s := &d.Default
		_, err = pgx.ForEachRow(rows, []any{&d.Name, &open, &d.Pristine, &s.Provider, &s.Collate, &s.Ctype, &s.Locale, &s.Recorded, &s.Actual}, func() error {
			s.Database, s.OID = d.Name, DefaultOID
			d.Closed = !open
			list = append(list, d)
			return nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	for i := range list {
		d := &list[i]
		switch {
		case d.Pristine:
		case d.Closed:
			d.Problem = "the database accepts no connections"
		default:
			if err := look(ctx, config, d.Name, func(tx pgx.Tx) error {
				var answer string
				if err := tx.QueryRow(ctx, evidence).Scan(&answer); err != nil {
					return err
				}
				d.Read(answer)
				return nil
			}); err != nil {
				d.Problem = err.Error()
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return list, nil
}

// Read adds the evidence of one database. A wrong answer is a problem.
func (d *Database) Read(answer string) {
	var content struct {
		Readable   bool
		Collations []Source
		Objects    []Object
	}
	d.Problem = ""
	if err := json.Unmarshal([]byte(answer), &content); err != nil {
		d.Problem = "its answer is not complete: " + err.Error()
		return
	}
	// Each database has some collations of Postgres itself.
	if !content.Readable || len(content.Collations) == 0 {
		d.Problem = "this Postgres stores expressions in an unknown form"
		return
	}
	for i := range content.Collations {
		content.Collations[i].Database = d.Name
	}
	d.Collations, d.Objects = content.Collations, content.Objects
}

// look runs a function in one database, in a transaction that cannot write.
func look(ctx context.Context, config *pgx.ConnConfig, database string, f func(pgx.Tx) error) error {
	config = config.Copy()
	config.Database = database
	for _, option := range session {
		config.RuntimeParams[option[0]] = option[1]
	}
	c, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	// The context can be over.
	defer c.Close(context.WithoutCancel(ctx))
	return pgx.BeginTxFunc(ctx, c, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, f)
}
