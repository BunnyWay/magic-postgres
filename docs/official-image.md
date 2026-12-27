# Official Postgres image

This image starts from `postgres:19-trixie`, but it is not a full replacement. It has its own start program.

## Same

- `POSTGRES_USER`, `POSTGRES_PASSWORD`, and `POSTGRES_DB`, also with `_FILE`.
- The volume at `/var/lib/postgresql`.
- Postgres options in the command, for example `postgres -c work_mem=9MB`.

## Ignored

The image shows warning `MP104` for these, and starts without them:

| Option | Use instead |
|---|---|
| Files in `/docker-entrypoint-initdb.d` | Run your SQL or scripts after `MP201`. |
| `POSTGRES_INITDB_ARGS` | `POSTGRES_CONFIG`, if it has the option. |
| `POSTGRES_INITDB_WALDIR` | Nothing. |
| `POSTGRES_HOST_AUTH_METHOD` | Nothing. A password is always necessary. |
| `config_file` override | Set individual allowed PostgreSQL options in `POSTGRES_CONFIG` or with `-c`. |

## Different

| Subject | This image |
|---|---|
| No password | Generates one. The official image refuses to start. |
| `POSTGRES_PASSWORD` on an existing database | Changes the password at each start. |
| Access from outside | Only with the public port 5432 on Magic Containers, or with your list in `ALLOWED_IPS`. Always with TLS and the password. A published port of Docker needs a list. See [Who can connect](outside.md#who-can-connect). |
| `listen_addresses`, `hba_file`, `ident_file`, `unix_socket_directories` | Fixed. Your values have no effect. |
| `pg_hba.conf` on the volume | Not used. |
| `PGDATA` | Must be a folder inside `/var/lib/postgresql`. |
| Other commands, for example `bash` | Refused with `MP712`. Use `docker exec`. |
| The `--user` option of Docker, or `USER` in an image that builds on this one | Refused with `MP210`. The container starts as root, and Postgres itself does not run as root. |
| Sort order of a new database | Built into Postgres, by character code. |
| Change files (WAL) of a new database | 1 MB, not 16 MB. |
| `max_wal_size` and `min_wal_size` of a new database | From the size of the volume, up to 100 GB. Your values win. |
| `checkpoint_warning` | `0`, so a fast load writes no advice about `max_wal_size`. Your value wins. |

## Use a volume of the official image

**Make a copy with `pg_dump` first.** Stop the old container before you start this image.

- **`postgres:19-trixie`:** works, also after a crash. The database keeps its 16 MB change files, and the log shows `MP217`.
- **Other images of version 19, for example Alpine or an older Debian:** refused with `MP220`, if text has the order of the operating system. Indexes can then be wrong. Move the data with `pg_dump`. See [Sort order of an old volume](sort-order.md).
- **Other major versions:** refused with `MP203`. The volume does not change. Move the data with `pg_dump`.

Set `POSTGRES_USER` to the user of the old database. Otherwise the start fails with `MP602`, or shows `MP603`.
