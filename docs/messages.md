# The database does not start

**Do not delete anything yet.** Read the log first.

Each line of the image starts with `[magic]`. All other lines come from Postgres.

```sh
docker logs db 2>&1 | grep -F '[magic]'
```

```
[magic] REFUSED MP208: A different container uses the volume.
[magic] Data: The existing data did not change.
[magic] Next: Stop the other container. Run only one instance of this image for each volume.
```

| Level | Meaning |
|---|---|
| `INFO` | Normal. |
| `WARNING` | The database starts, but something needs your attention. |
| `ERROR` | The container stops with exit code 1. |
| `REFUSED` | The database does not start, and the existing data did not change. Exit code 1. |

## Settings

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP101` | REFUSED | Some settings are wrong. The log lists all of them, without the values. | Correct them. |
| `MP102` | WARNING | A name is unknown, probably a typing error. | Correct or remove it. |
| `MP103` | WARNING | This version does not use some settings. | Do not rely on them. |
| `MP104` | WARNING | The image ignores options of the official image. | See [Official Postgres image](official-image.md). |

## Start and stop

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP201` | INFO | The database is ready. The text has `PASSWORD` in place of the password. | Connect. |
| `MP202` | INFO | The volume is empty. The image creates a database. | Wait for `MP201`. |
| `MP203` | REFUSED | The database is from a different major version. | Use an image with the old version again. |
| `MP204` | REFUSED | The database is in a different folder. | Set `PGDATA` to the folder in the log. |
| `MP205` | REFUSED | The folder has files, but no complete database. | Look at the files, or attach the correct volume. |
| `MP206` | WARNING | No volume is attached. You lose the data with the container. | Attach a volume at `/var/lib/postgresql`. |
| `MP207` | REFUSED | The volume is in the wrong folder. | Attach it at `/var/lib/postgresql`. |
| `MP208` | REFUSED | A different container uses the volume. | Stop the other container. |
| `MP209` | REFUSED | `SORT_ORDER` has a language. | Remove it. See [Sort order](../README.md#sort-order). |
| `MP210` | REFUSED | The container does not start as root. | Remove the user option. |
| `MP211` | ERROR | The creation failed. No data is lost. | Correct the problem in the log. The creation starts from zero. |
| `MP212` | ERROR | Postgres stopped on its own. | Read the Postgres lines above. Start the container again. |
| `MP213` | REFUSED | Postgres does not accept its configuration. | Correct `POSTGRES_CONFIG` or the command. |
| `MP214` | ERROR | The database did not start. The data stays on the volume. | Correct the problem in the log. |
| `MP215` | INFO | The database stopped cleanly. | Nothing. |
| `MP216` | REFUSED | The image cannot read the volume. | Make sure that the volume works. |
| `MP217` | INFO | A different image created the database, with larger change files. | Nothing. |
| `MP218` | REFUSED | The database is at the volume root, which cannot be used as `PGDATA` at the current mount. | Mount the volume at `/var/lib/postgresql/data` and set `PGDATA` to that path. |
| `MP219` | WARNING | The configured pg_cron database was not found. Scheduled jobs are disabled, not changed. | Correct the user and database settings, then restart. |

## Backups and restore

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP301` | REFUSED | Backups are on, but this version cannot make them. | Remove the S3 settings. |
| `MP302` | WARNING | Backups are off. | Make copies with `pg_dump`. |
| `MP303` | REFUSED | The volume is empty, and S3 can have a backup. This version cannot look. | Attach the volume with the data. For a new database, remove the S3 settings. |
| `MP401` | REFUSED | A backup exists, but this version cannot restore it. | Not used yet. |
| `MP402` | REFUSED | A backup exists, but the automatic restore is off. | Not used yet. |

This version never reads S3, so `MP401` and `MP402` cannot appear.

## Access

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP601` | INFO | The image generated a password. The log shows it one time. | Copy it. If the creation starts again, use the newest one. |
| `MP602` | ERROR | The image cannot set the password, because the user cannot log in. | Set `POSTGRES_USER` to a user that exists. |
| `MP603` | WARNING | The user in the settings cannot log in. The others can. | Set `POSTGRES_USER` to a user that exists. |
| `MP604` | WARNING | The configured database does not exist or does not accept connections. | Set `POSTGRES_DB` to an existing database that accepts connections, or create it, then restart. |

**The log contains the generated password.** Remove the `MP601` lines before you share a log.

**You lost the password:** set `POSTGRES_PASSWORD`, and start the container again.
