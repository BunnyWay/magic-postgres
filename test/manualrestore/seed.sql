-- Step 1 on the source: the rows that the backup must have.
-- It fails if an earlier run exists.
\set ON_ERROR_STOP on
\set QUIET on
begin;
create schema drill;
create table drill.run (id uuid not null, seed_lsn pg_lsn not null);
create table drill.rows (phase text not null, n int not null, body text not null, primary key (phase, n));
create function drill.add(id uuid, phase text, rows int) returns void language sql as
  $$insert into drill.rows select phase, n, repeat(md5(id || ':' || phase || ':' || n), 4) from generate_series(1, rows) n$$;
select gen_random_uuid() as id \gset
select drill.add(:'id', 'seed', 1000) \g /dev/null
commit;
-- This position is after the commit. So a backup that begins later has the rows.
insert into drill.run values (:'id', pg_current_wal_flush_lsn());
\echo 'seed=done'
