# Sort order

PostgreSQL calls the sort order of text a collation. A collation comes from PostgreSQL itself, the operating system, or the ICU library.

## A new database

New databases sort text by character code: `B a b z ä`. A new Linux distribution cannot change this order.

The order of a language can change, and indexes on text are then wrong. So the image refuses a language in `SORT_ORDER` with `MP209`. You can select its collation for a query. An index with this collation has the same risk:

```sql
select name from customers order by name collate "sv-x-icu";
```

## An old volume

Postgres can use a collation of the operating system. Alpine and Debian sort differently, and so do two versions of Debian. An index from one system is then wrong on the other: **a query misses rows, and Postgres reports no error.**

The image checks the collations at each start with existing data, before clients can connect. Without a proof, it refuses with `MP220`.

For this, it starts Postgres without access from outside. So a refusal can change the owner of files and write a checkpoint, but not your data. The old image can still use the volume.

| Volume | Result |
|---|---|
| New database of this image | Opens. The collation is a part of Postgres. |
| `postgres:19-trixie` | Opens |
| Any image, with the `builtin` provider or `--locale=C` | Opens, sometimes with `MP221` |
| `postgres:19-alpine`, with its defaults | Refused, also without an index on text |
| An older Debian, with its defaults | Refused |

## Move the data (MP220)

**Use `pg_dump`, and import into a new volume.** The import builds all indexes and generated columns again.

1. Stop your app. Keep the old volume.
2. Start the old volume with its old image, and export the data:

   ```sh
   docker run -d --name old -v db:/var/lib/postgresql postgres:19-alpine
   docker exec old pg_dump -U postgres --load-via-partition-root shop > shop.sql
   docker stop old
   ```

3. Start this image with a **new** volume. Wait for `MP201`, then import:

   ```sh
   docker run -d --name new -v db-new:/var/lib/postgresql -e POSTGRES_DB=shop magic-postgres
   docker exec -i -u postgres new psql -X -v ON_ERROR_STOP=1 -U postgres -d shop < shop.sql
   ```

4. Compare the data. Delete the old volume only after that.

- `--load-via-partition-root` puts each row into the correct partition of a partitioned table. Without it, the import can fail.
- **Text then sorts by character code:** `B a b`. A query with `order by` can give a different order than before.
- `pg_dump` copies one database, and no users. Repeat it for each database. Create the users before the import.
- The import does not correct a value that your app or a trigger computed. Compute it again.

## Why REINDEX and REFRESH are not sufficient

`REINDEX` builds only indexes. `REFRESH VERSION` changes no data: it only records that the data is correct. These stay wrong:

| Object | Why |
|---|---|
| Stored generated column, for example `lower(name)` | Postgres computes it only when it writes the row. |
| Materialized view | It keeps the old result until `REFRESH MATERIALIZED VIEW`. |
| Table with partitions by text | A row stays in the wrong partition. |
| Check constraint | Postgres does not check old rows again. |

**After `REFRESH VERSION`, the image opens the database, and cannot see this damage.** For an Alpine volume, `REFRESH VERSION` fails, because Alpine records no version.

So the image never runs these commands, and there is no setting to skip the check.

## Unused collations (MP221)

The database has a collation from a different system, but no index and no partitioned table uses it. The database opens.

If a new index uses this collation, the next start refuses with `MP220`. Before you use it:

1. Make sure that no generated column, materialized view, or check constraint uses it. The image does not check them.
2. Run `ALTER COLLATION "sv-x-icu" REFRESH VERSION`, with the name from the log, in each database.

## What the check does not see

- **It trusts the recorded version.** If a volume from Debian 13 ran on Alpine for some time, its indexes can be wrong, and the image opens it. Move such data with `pg_dump` too.
- For a collation that is not the default of the database, it checks only indexes and partitioned tables.
