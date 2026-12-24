package check

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// internals reads each table and index of each database, and compares each
// index with its table. The extension "amcheck" does the work, inside a
// transaction that does not commit. So the check leaves nothing behind.
func internals(ctx context.Context, dsn string) (problems []string, _ error) {
	err := eachDatabase(ctx, dsn, func(database string, c *pgx.Conn) error {
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "create extension if not exists amcheck"); err != nil {
			return err
		}
		var schema string
		if err := tx.QueryRow(ctx, `select quote_ident(nspname) from pg_extension e
			join pg_namespace n on n.oid = extnamespace where extname = 'amcheck'`).Scan(&schema); err != nil {
			return err
		}

		invalid, err := column(ctx, tx, "select indexrelid::regclass::text from pg_index where not indisvalid or not indisready")
		if err != nil {
			return err
		}
		for _, name := range invalid {
			problems = append(problems, fmt.Sprintf("%s: index %s is not valid", database, name))
		}

		// Each query returns one text for each damage, or fails. An empty text
		// is no damage.
		checks, err := column(ctx, tx, `
			select case
				when relkind <> 'i' then format('select msg from `+schema+`.verify_heapam(%s)', c.oid)
				when amname = 'btree' then format('select `+schema+`.bt_index_check(%s, true)::text', c.oid)
				when amname = 'gin' then format('select `+schema+`.gin_index_check(%s)::text', c.oid)
				else 'select '''''
			end
			from pg_class c
			left join pg_am a on a.oid = relam
			left join pg_index i on indexrelid = c.oid
			where relpersistence <> 't'
				and (relkind in ('r', 'm', 't') or relkind = 'i' and indisvalid and indisready)
			order by c.oid`)
		if err != nil {
			return err
		}
		names, err := column(ctx, tx, `
			select c.oid::regclass::text from pg_class c left join pg_index i on indexrelid = c.oid
			where relpersistence <> 't'
				and (relkind in ('r', 'm', 't') or relkind = 'i' and indisvalid and indisready)
			order by c.oid`)
		if err != nil {
			return err
		}
		if len(names) != len(checks) {
			return fmt.Errorf("the list of tables changed during the check")
		}
		for i, sql := range checks {
			// A failed query ends only this inner transaction.
			inner, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			damages, err := column(ctx, inner, sql)
			inner.Rollback(ctx)
			damages = slices.DeleteFunc(damages, func(text string) bool { return text == "" })
			if err != nil {
				damages = append(damages, err.Error())
			}
			if len(damages) > 0 {
				problems = append(problems, fmt.Sprintf("%s: %s has %d damages. The first: %s",
					database, names[i], len(damages), damages[0]))
			}
		}
		return nil
	})
	return problems, err
}
