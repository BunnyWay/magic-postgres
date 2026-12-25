package scale

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Result is the result of one verification.
type Result struct {
	Server Server `json:"server"`
	// Size and Data are measured. See Usage.
	Size Bytes `json:"size"`
	Data Bytes `json:"data"`
	// Manifest is the sum of the manifest that the data was compared with.
	Manifest string   `json:"manifest"`
	Problems []string `json:"problems"`
}

// Verify reads all data and compares it with the manifest. For a restored copy,
// source is the result of the verified source. For the source itself, it is nil.
// After each chunk, Verify calls progress.
func Verify(ctx context.Context, dsn string, m Manifest, source *Result, progress func(done, all int)) (r Result, _ error) {
	if err := m.complete(); err != nil {
		return r, err
	}
	r.Manifest = m.Sum()
	s := &session{dsn: dsn}
	defer s.close()
	if err := s.do(ctx, func(c *pgx.Conn) (err error) {
		if r.Server, err = describe(ctx, c); err != nil {
			return err
		}
		u, err := measure(ctx, c)
		r.Size, r.Data = u.Size, u.Data
		return err
	}); err != nil {
		return r, err
	}
	if r.Server.SystemID != m.Server.SystemID {
		r.Problems = append(r.Problems, "this is a different database, and not the source or a copy of it")
	}
	if source != nil {
		r.Problems = append(r.Problems, notRestored(source.Server, r.Server)...)
	}
	for _, part := range []func() ([]string, error){
		func() ([]string, error) { return verifyData(ctx, s, m, progress) },
		func() ([]string, error) { return verifyIndexes(ctx, s) },
	} {
		found, err := part()
		r.Problems = append(r.Problems, found...)
		if err != nil {
			return r, err
		}
	}
	return r, nil
}

// notRestored tells why a server is not a restored copy of the source.
func notRestored(source, copy Server) (problems []string) {
	if copy.SystemID != source.SystemID {
		problems = append(problems, "this is a different database, and not a copy of the verified source")
	}
	if copy.Timeline <= source.Timeline {
		problems = append(problems, fmt.Sprintf("this is not a restored copy: its timeline is %d, and the verified source had %d",
			copy.Timeline, source.Timeline))
	}
	return problems
}

// chunkDigest is the number of the rows, and the same sum that insertChunk saves.
const chunkDigest = "count(*), coalesce(sum(hash_record_extended(t, 0)::numeric), 0)::text"

func (got Digest) differs(want Digest) []string {
	if got == want {
		return nil
	}
	return []string{fmt.Sprintf("chunk %d of %s is different: %d rows with sum %s, and not %d rows with sum %s",
		want.Chunk, want.Table, got.Rows, got.Sum, want.Rows, want.Sum)}
}

// verifyData compares each chunk, and looks for rows outside of all chunks.
func verifyData(ctx context.Context, s *session, m Manifest, progress func(done, all int)) (problems []string, _ error) {
	for i, want := range m.Digests {
		got := Digest{Chunk: want.Chunk, Table: want.Table}
		t, err := tableOf(want.Table)
		if err != nil {
			return problems, err
		}
		if err := s.do(ctx, func(c *pgx.Conn) error {
			// The read uses the primary key, so it also finds a row that is not
			// in the index.
			if _, err := c.Exec(ctx, "set enable_seqscan = off"); err != nil {
				return err
			}
			return c.QueryRow(ctx, "select "+chunkDigest+" from magic_scale."+t.name+" t where id between $1 and $2",
				int64(want.Chunk)*t.rows+1, int64(want.Chunk+1)*t.rows).Scan(&got.Rows, &got.Sum)
		}); err != nil {
			return problems, fmt.Errorf("chunk %d of %s: %w", want.Chunk, want.Table, err)
		}
		problems = append(problems, got.differs(want)...)
		if progress != nil && (i+1)%len(tables) == 0 {
			progress((i+1)/len(tables), m.Layout.Chunks)
		}
	}
	for _, t := range tables {
		var unknown int64
		if err := s.do(ctx, func(c *pgx.Conn) error {
			return c.QueryRow(ctx, "select count(*) from magic_scale."+t.name+" where id < 1 or id > $1",
				int64(m.Layout.Chunks)*t.rows).Scan(&unknown)
		}); err != nil {
			return problems, fmt.Errorf("%s: %w", t.name, err)
		}
		if unknown > 0 {
			problems = append(problems, fmt.Sprintf("%s has %d unknown rows", t.name, unknown))
		}
	}
	return problems, nil
}

func tableOf(name string) (table, error) {
	for _, t := range tables {
		if t.name == name {
			return t, nil
		}
	}
	return table{}, fmt.Errorf("the manifest has an unknown table %q", name)
}

// verifyIndexes checks the structure of each index, inside a transaction that
// does not commit. The read of the data already used the primary keys, so only
// the other index is compared with its table.
func verifyIndexes(ctx context.Context, s *session) (problems []string, _ error) {
	return problems, s.do(ctx, func(c *pgx.Conn) error {
		problems = nil
		tx, err := c.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		if _, err := tx.Exec(ctx, "create extension if not exists amcheck"); err != nil {
			return err
		}
		var schema string
		if err := tx.QueryRow(ctx, `select quote_ident(nspname) from pg_extension
			join pg_namespace n on n.oid = extnamespace where extname = 'amcheck'`).Scan(&schema); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select indexrelid::regclass::text, not indisprimary, indisvalid and indisready from pg_index
			join pg_class c on c.oid = indrelid where relnamespace = 'magic_scale'::regnamespace order by 1`)
		if err != nil {
			return err
		}
		type index struct {
			Name        string
			Full, Valid bool
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[index])
		if err != nil {
			return err
		}
		for _, i := range list {
			if !i.Valid {
				problems = append(problems, "index "+i.Name+" is not valid")
				continue
			}
			// A failed check ends only the inner transaction.
			err := pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error {
				_, err := inner.Exec(ctx, "select "+schema+".bt_index_check($1::text::regclass, $2)", i.Name, i.Full)
				return err
			})
			if err != nil && temporary(c, err) {
				return err
			}
			if err != nil {
				problems = append(problems, "index "+i.Name+": "+err.Error())
			}
		}
		return nil
	})
}
