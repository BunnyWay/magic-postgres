# PostgreSQL optimizations for Magic Containers

Magic Postgres builds on `postgres:19-trixie`. Its startup program configures PostgreSQL for a single instance with a persistent volume.

## Write-ahead log and checkpoints

PostgreSQL records changes in its write-ahead log (WAL). With backups on, it archives completed WAL segments to S3.
Magic Postgres creates new databases with 1 MB segments. Smaller segments reduce the amount of data per upload.
An existing cluster keeps its original segment size.

For a new database, the image selects checkpoint settings from the size of the mounted file system.
From 4 GB through 100 GB, it sets `max_wal_size` to 128 MB and `min_wal_size` to 32 MB.
Other sizes use 64 MB and 5 MB respectively. Resizing the volume later keeps the original settings.

In tests on 10 GB Magic Containers volumes, the 128 MB setting reduced median bulk-load time compared with 64 MB.
The 256 MB setting loaded data faster, but increased latency for the slowest updates.
See the [platform measurements](../test/tuning/README.md#result-on-magic-containers) and [PostgreSQL setting overrides](postgres-settings.md#the-size-of-the-volume).

## Compatibility with the official PostgreSQL image

The following settings work with both images.

- `POSTGRES_USER`, `POSTGRES_PASSWORD`, and `POSTGRES_DB`, also with `_FILE`.
- The volume at `/var/lib/postgresql`.
- Postgres options in the command, for example `postgres -c work_mem=9MB`.

## Ignored startup options

The image shows warning `MP104` for these, and starts without them:

| Option | Use instead |
|---|---|
| Files in `/docker-entrypoint-initdb.d` | Run your SQL or scripts after `MP201`. |
| `POSTGRES_INITDB_ARGS` | `POSTGRES_CONFIG`, if it has the option. |
| `POSTGRES_INITDB_WALDIR` | Nothing. |
| `POSTGRES_HOST_AUTH_METHOD` | Nothing. A password is always necessary. |
| `config_file` override | See [Change a setting](postgres-settings.md#change-a-setting). |

## Startup and access differences

| Subject | This image |
|---|---|
| No password | Generates one. The official image refuses to start. |
| `POSTGRES_PASSWORD` on an existing database | Changes the password at each start. |
| Access from outside | A published port of Docker is not sufficient. See [Who can connect](firewall-allowed-ips.md#who-can-connect). |
| `pg_hba.conf` on the volume | Not used. |
| `PGDATA` | Must be a folder inside `/var/lib/postgresql`. |
| Other commands, for example `bash` | Refused with `MP712`. Use `docker exec`. |
| The `--user` option of Docker, or `USER` in an image that builds on this one | Refused with `MP210`. The container starts as root, and Postgres itself does not run as root. |
| Collation (sort order) of a new database | By character code. See [Sort order](sort-order.md#a-new-database). |
| PostgreSQL settings | Some have different values, and some are fixed. See [the table](postgres-settings.md#the-settings). |

## Use a volume of the official image

**Check `pg_wal` before you use the volume.** This directory has the write-ahead log (WAL).
The official image can make it a link to a directory outside the database directory. Magic Postgres never creates this link.

- **Keep the link target on the same volume.** If the target is outside the volume, a new container without it cannot start the database.
  PostgreSQL reports `required WAL directory "pg_wal" does not exist`, and the log shows `MP212`. If the target is lost, you need a restore to an empty volume.
- **A restore makes `pg_wal` a normal directory** in the database directory, and shows `MP421`. It does not create the old link target.
  If the WAL had its own volume, it is on the database volume after the restore. Make sure that this volume has sufficient space.
- **Avoid other links in the database directory.** The backup reports `MP308`, but the image refuses to restore it with `MP408`.
- **`19.0-v2` and `19.0-v3` refuse to restore a backup with a linked `pg_wal`.** This is also true after a rollback to one of them.

These results are from local tests, and not from Magic Containers.

**Export the data with `pg_dump` first.** Stop the old container before you start this image.

- **`postgres:19-trixie`:** works, also after a crash. The database keeps its 16 MB WAL segments, and the log shows `MP217`.
- **Other images of version 19, for example Alpine or an older Debian:** the image can refuse with `MP220`. See [An old volume](sort-order.md#an-old-volume).
- **Other major versions:** refused with `MP203`. The volume does not change. Move the data with `pg_dump`.

Set `POSTGRES_USER` to the user of the old database. Otherwise the start fails with `MP602`, or shows `MP603`.
