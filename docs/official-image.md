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
| `config_file` override | See [Change a setting](postgres-settings.md#change-a-setting). |

## Different

| Subject | This image |
|---|---|
| No password | Generates one. The official image refuses to start. |
| `POSTGRES_PASSWORD` on an existing database | Changes the password at each start. |
| Access from outside | A published port of Docker is not sufficient. See [Who can connect](outside.md#who-can-connect). |
| `pg_hba.conf` on the volume | Not used. |
| `PGDATA` | Must be a folder inside `/var/lib/postgresql`. |
| Other commands, for example `bash` | Refused with `MP712`. Use `docker exec`. |
| The `--user` option of Docker, or `USER` in an image that builds on this one | Refused with `MP210`. The container starts as root, and Postgres itself does not run as root. |
| Sort order of a new database | By character code. See [Sort order](sort-order.md#a-new-database). |
| PostgreSQL settings | Some have different values, and some are fixed. See [the table](postgres-settings.md#the-settings). |

## Use a volume of the official image

**Make a copy with `pg_dump` first.** Stop the old container before you start this image.

- **`postgres:19-trixie`:** works, also after a crash. The database keeps its 16 MB change files, and the log shows `MP217`.
- **Other images of version 19, for example Alpine or an older Debian:** the image can refuse with `MP220`. See [An old volume](sort-order.md#an-old-volume).
- **Other major versions:** refused with `MP203`. The volume does not change. Move the data with `pg_dump`.

Set `POSTGRES_USER` to the user of the old database. Otherwise the start fails with `MP602`, or shows `MP603`.
