# PostgreSQL extensions

Enable each extension in the database that uses it. For example, connect as the database administrator and enable pgvector:

```sql
create extension vector;
```

Message `MP201` shows the versions of pgvector, PostGIS, and pg_cron. For all versions:

```sql
select name, default_version, installed_version from pg_available_extensions order by name;
```

## List

| Group | Extensions |
|---|---|
| Vector search | `vector` (pgvector) |
| Maps | `postgis`, `postgis_raster`, `postgis_sfcgal`, `postgis_topology` |
| Scheduled jobs | `pg_cron` |
| Search and text | `citext`, `dict_int`, `dict_xsyn`, `fuzzystrmatch`, `pg_trgm`, `unaccent` |
| Data types | `cube`, `earthdistance`, `hstore`, `intagg`, `intarray`, `isn`, `lo`, `ltree`, `seg`, `xml2` |
| Indexes | `bloom`, `btree_gin`, `btree_gist` |
| Functions | `pgcrypto`, `plpgsql`, `sslinfo`, `tablefunc`, `tsm_system_rows`, `tsm_system_time`, `uuid-ossp` |
| Triggers | `autoinc`, `insert_username`, `moddatetime`, `refint`, `tcn` |
| Other databases and files | `dblink`, `file_fdw`, `postgres_fdw` |
| Diagnosis and speed | `amcheck`, `pageinspect`, `pg_buffercache`, `pg_freespacemap`, `pg_logicalinspect`, `pg_prewarm`, `pg_stash_advice`, `pg_stat_statements`, `pg_visibility`, `pg_walinspect`, `pgrowlocks`, `pgstattuple` |
| Repair | `pg_surgery` |

[Test results](test-results.md#tested-on-magic-containers) show what is tested.

## A user for your app

`POSTGRES_USER` is the administrator, a PostgreSQL superuser. It can read files and run programs in the container. Give your app its own user and database.

1. Open `psql` as the administrator:
   - on Magic Containers, `bunny apps console --container db`, and then `psql -U postgres -d postgres`;
   - with local Docker, `docker exec -it db psql -U postgres -d postgres`. `db` is the name of your container.

   With your own `POSTGRES_USER`, write its name after `-U`. Keep `-d postgres`: this database always exists in a new installation.
2. Make a password with `openssl rand -hex 24`, and enter it after `\password`:

   ```sql
   create role app login;
   \password app
   create database shop owner app;
   ```

   `\password` is a command of `psql`. It keeps the password out of the logs.
3. Go to the new database with `\c shop`. Then install the extensions there.

For an app in the same Magic Containers app, see [Connect your app](magic-containers.md#connect-your-app-sidecar).

## Safe use

- **`pg_surgery` can destroy data.** Use it only on a copy.
- **`file_fdw`, `dblink`, and `postgres_fdw`** reach files, programs, or other databases. Do not give the app user rights on them without a reason.
- **An extension from a different source** can control the full database. The image has no tool to add one.

## pg_cron

- It works only in the database from `POSTGRES_DB`. In other databases, `create extension pg_cron` fails.
- Keep `POSTGRES_DB` the same. After a change, pg_cron reads its jobs from the new database.
- To run a job in a different database, use `cron.schedule_in_database`.
- Times are in GMT. `cron.timezone` in `POSTGRES_CONFIG` changes this.
- **A copy of the volume has the same jobs.** Both databases then run them, for example to send invoices. Turn them off in the copy: `update cron.job set active = false;`

```sql
select cron.schedule('cleanup', '0 3 * * *', 'delete from sessions where expires < now()');
```

## Preload

The image always preloads `pg_cron` and `pg_stat_statements`. It adds them to your own list, for example in `POSTGRES_CONFIG`:

```
shared_preload_libraries = 'auto_explain'
```

## Updates

A new image can have new extension versions. The image does not update the extensions inside your database. Export the data with `pg_dump` first. Then update them yourself:

```sql
alter extension vector update;
select postgis_extensions_upgrade();  -- for PostGIS
```
