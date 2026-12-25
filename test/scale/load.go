package scale

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
)

// table is one table of the data. Postgres itself makes the rows, so a load
// sends almost nothing through the network and needs no files.
type table struct {
	name string
	rows int64 // per chunk
	// insert adds the rows from $2 to $3. $1 is the seed.
	insert string
}

// tables cover the usual storage: rows in the table, large values outside of
// the table, and small rows with indexes. SHA-512 output does not compress.
var tables = []table{
	{"documents", 17000, `
		select id, timestamptz '2026-01-01 00:00:00+00' + id * interval '1 second',
			(select string_agg(sha512($1::bytea || 'd' || int8send(id) || int4send(i)), ''::bytea order by i) from generate_series(1, 17) i)
		from generate_series($2::bigint, $3::bigint) id`},
	{"files", 300, `
		select id,
			(select string_agg(sha512($1::bytea || 'f' || int8send(id) || int4send(i)), ''::bytea order by i) from generate_series(1, 500) i)
		from generate_series($2::bigint, $3::bigint) id`},
	// The code starts with the row group, so a load writes only to a small part
	// of the index. A fully random index is too slow for a volume with 10 MB/s.
	{"events", 16500, `
		select id, id * 17 % 1000003, (id * 7919 % 100000)::int,
			lpad(to_hex((id - 1) / 16500), 8, '0') || '-' || md5($1::bytea || 'e' || int8send(id))
		from generate_series($2::bigint, $3::bigint) id`},
}

// The load controls the cleanup of these tables itself. See vacuum.
const schema = `
	create schema magic_scale;
	create table magic_scale.layout (layout jsonb not null);
	create table magic_scale.chunks (chunk int, tbl text, rows bigint not null, sum text not null, primary key (chunk, tbl));
	create table magic_scale.documents (id bigint primary key, created timestamptz not null, body bytea not null)
		with (autovacuum_enabled = off);
	create table magic_scale.files (id bigint primary key, body bytea not null)
		with (autovacuum_enabled = off, toast.autovacuum_enabled = off);
	alter table magic_scale.files alter body set storage external;
	create table magic_scale.events (id bigint primary key, document bigint not null, amount int not null, code text not null)
		with (autovacuum_enabled = off);
	create index events_code on magic_scale.events (code);
	create table magic_scale.orders (n bigint primary key, account int not null, amount int not null, content text not null);
	create table magic_scale.accounts (id int primary key, total bigint not null, orders bigint not null);
	insert into magic_scale.accounts select id, 0, 0 from generate_series(0, 999) id;`

// Digest describes the rows of one table in one chunk.
type Digest struct {
	Chunk int    `json:"chunk"`
	Table string `json:"table"`
	Rows  int64  `json:"rows"`
	// Sum is the sum of the 64-bit hashes of all rows.
	Sum string `json:"sum"`
}

// Server identifies the database and its setup.
type Server struct {
	Version string `json:"version"`
	// SystemID stays the same in a restored copy.
	SystemID string `json:"system_id"`
	// Timeline goes up with each restore.
	Timeline int               `json:"timeline"`
	Settings map[string]string `json:"settings"`
}

// Manifest describes the source, outside of the database.
type Manifest struct {
	// Run is the name of the run that wrote the data.
	Run    string `json:"run"`
	Layout Layout `json:"layout"`
	Server Server `json:"server"`
	// Data is the size that Postgres measured after the load. The layout has only
	// the expected size.
	Data    Bytes    `json:"data"`
	Digests []Digest `json:"digests"`
}

// WriteManifest saves the manifest.
func WriteManifest(path string, m Manifest) error { return writeJSON(path, m) }

// ReadManifest reads a saved manifest.
func ReadManifest(path string) (m Manifest, _ error) { return m, readJSON(path, &m) }

// Sum identifies the manifest. The report keeps it, so nobody can change the
// manifest between two steps.
func (m Manifest) Sum() string {
	text, _ := json.Marshal(m) // It has only text, numbers, and lists.
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:])
}

// Check compares the manifest with the run and its specification.
func (m Manifest) Check(run string, s Spec) error {
	if m.Run != run {
		return fmt.Errorf("the manifest belongs to the run %q, and not to %q", m.Run, run)
	}
	if want := s.Layout(); m.Layout != want {
		return fmt.Errorf("the manifest has the layout %+v, and the specification gives %+v", m.Layout, want)
	}
	if err := s.CheckSize(m.Data); err != nil {
		return fmt.Errorf("the manifest is wrong: %w", err)
	}
	return m.complete()
}

// complete checks that the manifest has each chunk of each table exactly once.
func (m Manifest) complete() error {
	if m.Server.SystemID == "" || m.Layout.Chunks < 1 {
		return errors.New("the manifest has no server or no chunks")
	}
	if want := m.Layout.Chunks * len(tables); len(m.Digests) != want {
		return fmt.Errorf("the manifest has %d sums, and not %d", len(m.Digests), want)
	}
	seen := map[Digest]bool{}
	for _, d := range m.Digests {
		t, err := tableOf(d.Table)
		if err != nil {
			return err
		}
		key := Digest{Chunk: d.Chunk, Table: d.Table}
		_, number := new(big.Int).SetString(d.Sum, 10)
		if d.Chunk < 0 || d.Chunk >= m.Layout.Chunks || d.Rows != t.rows || !number || seen[key] {
			return fmt.Errorf("the manifest has a wrong or repeated sum: %+v", d)
		}
		seen[key] = true
	}
	return nil
}

// Load writes all chunks that do not exist yet. It refuses a database with
// other data. After each chunk, it calls progress.
func Load(ctx context.Context, dsn string, l Layout, workers int, progress func(done, all int)) (m Manifest, _ error) {
	s := &session{dsn: dsn}
	defer s.close()
	if err := s.do(ctx, func(c *pgx.Conn) error { return prepare(ctx, c, l) }); err != nil {
		return m, err
	}
	digests, err := loaded(ctx, s)
	if err != nil {
		return m, err
	}

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	chunks := make(chan int)
	var group sync.WaitGroup
	var mu sync.Mutex // for progress and vacuum
	done := len(digests) / len(tables)
	for range max(1, workers) {
		group.Go(func() {
			s := &session{dsn: dsn}
			defer s.close()
			for chunk := range chunks {
				err := s.do(ctx, func(c *pgx.Conn) error { return writeChunk(ctx, c, l, chunk) })
				if err == nil {
					mu.Lock()
					err = s.do(ctx, func(c *pgx.Conn) error { return vacuum(ctx, c, "freeze") })
					done++
					if progress != nil {
						progress(done, l.Chunks)
					}
					mu.Unlock()
				}
				if err != nil {
					stop(fmt.Errorf("chunk %d: %w", chunk, err))
					return
				}
			}
		})
	}
	for chunk := range l.Chunks {
		if _, ok := digests[Digest{Chunk: chunk, Table: tables[0].name}]; ok {
			continue
		}
		select {
		case chunks <- chunk:
		case <-ctx.Done():
		}
	}
	close(chunks)
	group.Wait()
	if ctx.Err() != nil {
		return m, context.Cause(ctx)
	}

	if err := s.do(ctx, func(c *pgx.Conn) error { return vacuum(ctx, c, "freeze, analyze") }); err != nil {
		return m, err
	}
	if digests, err = loaded(ctx, s); err != nil {
		return m, err
	}
	m.Layout = l
	for chunk := range l.Chunks {
		for _, t := range tables {
			d, ok := digests[Digest{Chunk: chunk, Table: t.name}]
			if !ok {
				return m, fmt.Errorf("chunk %d of %s is missing after the load", chunk, t.name)
			}
			m.Digests = append(m.Digests, d)
		}
	}
	if err := s.do(ctx, func(c *pgx.Conn) (err error) {
		if m.Server, err = describe(ctx, c); err != nil {
			return err
		}
		u, err := measure(ctx, c)
		m.Data = u.Data
		return err
	}); err != nil {
		return m, err
	}
	return m, m.complete()
}

// prepare creates the tables, or checks that they belong to the same data.
func prepare(ctx context.Context, c *pgx.Conn, l Layout) error {
	want, err := json.Marshal(l)
	if err != nil {
		return err
	}
	var exists bool
	if err := c.QueryRow(ctx, "select to_regclass('magic_scale.layout') is not null").Scan(&exists); err != nil {
		return err
	}
	if exists {
		var same bool
		var got string
		err := c.QueryRow(ctx, "select layout = $1::jsonb, layout::text from magic_scale.layout", string(want)).Scan(&same, &got)
		if err == nil && !same {
			err = fmt.Errorf("the database has different data: %s, and not %s", got, want)
		}
		return err
	}

	// The test tools use the prefix "magic_" in the schema "public".
	rows, err := c.Query(ctx, `
		select format('table %s.%s', nspname, relname) from pg_class c join pg_namespace n on n.oid = relnamespace
		where relkind in ('r', 'p', 'm', 'f') and nspname not in ('pg_catalog', 'information_schema')
			and nspname not like 'pg\_temp%' and not (nspname = 'public' and relname like 'magic\_%')
			and not exists (select from pg_depend d where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')
		union all
		select 'database ' || datname from pg_database
		where not datistemplate and datname not in (current_database(), 'postgres')
		limit 5`)
	if err != nil {
		return err
	}
	foreign, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	if len(foreign) > 0 {
		return fmt.Errorf("the database is in use: it has the %s. Use a new, disposable database", strings.Join(foreign, ", the "))
	}
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, schema); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "insert into magic_scale.layout values ($1::jsonb)", string(want))
		return err
	})
}

// insertChunk adds the rows of one chunk, and their digest. $4 is the chunk, and $5
// the name of the table.
func (t table) insertChunk() string {
	return `
				with new as (insert into magic_scale.` + t.name + ` as t ` + t.insert + ` returning hash_record_extended(t, 0) as hash)
				insert into magic_scale.chunks select $4::int, $5::text, count(*), sum(hash::numeric)::text from new`
}

// writeChunk writes one chunk and its digests in one transaction.
func writeChunk(ctx context.Context, c *pgx.Conn, l Layout, chunk int) error {
	return pgx.BeginFunc(ctx, c, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, "select exists (select from magic_scale.chunks where chunk = $1)", chunk).Scan(&exists); err != nil || exists {
			return err
		}
		for _, t := range tables {
			// The digest comes from the new rows, before they go to the volume.
			// So it is independent of a later read.
			_, err := tx.Exec(ctx, t.insertChunk(),
				[]byte(l.Seed), int64(chunk)*t.rows+1, int64(chunk+1)*t.rows, chunk, t.name)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

// vacuum marks new rows as final while they are still in memory. Without it,
// the first read of the data writes all of it again, and as much WAL. That
// makes each later measurement wrong.
func vacuum(ctx context.Context, c *pgx.Conn, options string) error {
	for _, t := range tables {
		if _, err := c.Exec(ctx, "vacuum ("+options+") magic_scale."+t.name); err != nil {
			return err
		}
	}
	return nil
}

// loaded returns the digests of all chunks in the database. The key has only
// the chunk and the table.
func loaded(ctx context.Context, s *session) (digests map[Digest]Digest, _ error) {
	return digests, s.do(ctx, func(c *pgx.Conn) error {
		digests = map[Digest]Digest{}
		rows, err := c.Query(ctx, "select chunk, tbl, rows, sum from magic_scale.chunks")
		if err != nil {
			return err
		}
		var d Digest
		_, err = pgx.ForEachRow(rows, []any{&d.Chunk, &d.Table, &d.Rows, &d.Sum}, func() error {
			digests[Digest{Chunk: d.Chunk, Table: d.Table}] = d
			return nil
		})
		return err
	})
}

const (
	serverQuery = `select version(), (select system_identifier::text from pg_control_system()),
		('x' || left(pg_walfile_name(pg_current_wal_lsn()), 8))::bit(32)::int`
	settingsQuery = `select name, current_setting(name) from pg_settings where name in ('wal_segment_size', 'max_wal_size',
		'data_checksums', 'shared_buffers', 'archive_mode', 'archive_timeout', 'block_size', 'full_page_writes', 'wal_compression')`
	usageQuery = `select size, size - orders, wal from
		(select pg_database_size(current_database()) as size, pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::bigint as wal,
			coalesce(pg_total_relation_size(to_regclass('magic_scale.orders')), 0)
			+ coalesce(pg_total_relation_size(to_regclass('magic_scale.accounts')), 0) as orders)`
)

func describe(ctx context.Context, c *pgx.Conn) (s Server, _ error) {
	err := c.QueryRow(ctx, serverQuery).Scan(&s.Version, &s.SystemID, &s.Timeline)
	if err != nil {
		return s, err
	}
	rows, err := c.Query(ctx, settingsQuery)
	if err != nil {
		return s, err
	}
	s.Settings = map[string]string{}
	var name, value string
	_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		s.Settings[name] = value
		return nil
	})
	return s, err
}

// Usage is what Postgres measures. It is never the size of a volume.
type Usage struct {
	// Size is the complete database, with empty space inside its files.
	Size Bytes
	// Data is the size without the orders of the writer.
	Data Bytes
	// WAL is how many bytes of changes the database wrote in its life.
	WAL Bytes
}

// Measure asks Postgres for the current sizes.
func Measure(ctx context.Context, dsn string) (u Usage, _ error) {
	s := &session{dsn: dsn}
	defer s.close()
	return u, s.do(ctx, func(c *pgx.Conn) (err error) {
		u, err = measure(ctx, c)
		return err
	})
}

func measure(ctx context.Context, c *pgx.Conn) (u Usage, _ error) {
	err := c.QueryRow(ctx, usageQuery).Scan(&u.Size, &u.Data, &u.WAL)
	return u, err
}
