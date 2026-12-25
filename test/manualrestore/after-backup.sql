-- Step 2 on the source, after a complete backup: the rows that are only in the
-- change files. The output is the manifest. It has no secret.
\set ON_ERROR_STOP on
\set QUIET on
\pset format unaligned
\pset tuples_only on
do $$begin
  if (select count(*) from drill.run) <> 1 or exists (select from drill.rows where phase <> 'seed') then
    raise exception 'this step works only one time, after seed.sql';
  end if;
end$$;
select id, seed_lsn from drill.run \gset
select pg_current_wal_insert_lsn() as wal_lsn \gset
select pg_walfile_name(:'wal_lsn') as wal_file \gset

select drill.add(:'id', 'wal', 500) \g /dev/null
select count(*) as pitr_rows, encode(sha256(convert_to(string_agg(phase || ':' || n || ':' || body, E'\n' order by phase collate "C", n), 'UTF8')), 'hex') as pitr_sum
  from drill.rows \gset
-- The later rows are then in a different change file.
select pg_switch_wal() \g /dev/null

-- The moment is more than a second away from each commit.
select pg_sleep(1.5) \g /dev/null
select to_char(clock_timestamp() at time zone 'UTC', 'YYYY-MM-DD HH24:MI:SS.US') || '+00' as target \gset
select pg_sleep(1.5) \g /dev/null

begin;
select drill.add(:'id', 'late', 250) \g /dev/null
delete from drill.rows where phase = 'seed' and n <= 10;
commit;
select count(*) as latest_rows, encode(sha256(convert_to(string_agg(phase || ':' || n || ':' || body, E'\n' order by phase collate "C", n), 'UTF8')), 'hex') as latest_sum
  from drill.rows \gset
select pg_current_wal_flush_lsn() as end_lsn \gset
select pg_walfile_name(:'end_lsn') as end_file \gset
select pg_switch_wal() \g /dev/null

-- Postgres says that the upload is complete. recover.sh looks in S3 itself.
select set_config('drill.end_file', :'end_file', false) \g /dev/null
do $$begin
  for i in 1..240 loop
    perform pg_stat_clear_snapshot();
    if (select last_archived_wal collate "C" >= current_setting('drill.end_file') from pg_stat_archiver) then return; end if;
    perform pg_sleep(0.5);
  end loop;
  raise exception 'the last change file did not arrive in 2 minutes';
end$$;

select 'format=1';
select 'system_id=' || system_identifier from pg_control_system();
select 'major=' || current_setting('server_version_num')::int / 10000;
select 'run=' || :'id';
select 'seed_lsn=' || :'seed_lsn';
select 'wal_lsn=' || :'wal_lsn';
select 'wal_file=' || :'wal_file';
select 'target=' || :'target';
select 'end_lsn=' || :'end_lsn';
select 'end_file=' || :'end_file';
select 'pitr_rows=' || :'pitr_rows';
select 'pitr_sum=' || :'pitr_sum';
select 'latest_rows=' || :'latest_rows';
select 'latest_sum=' || :'latest_sum';
-- Without this line, the manifest is not complete.
select 'complete=yes';
