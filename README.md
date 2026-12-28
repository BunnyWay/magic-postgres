# Magic Postgres

> Magic Postgres is not an official bunny.net project at the moment, so nobody commits to support, maintenance, or a response time. It is [tested](docs/what-works.md), and you can use it. If you have a problem or a question, open an [issue](https://github.com/BunnyWay/magic-postgres/issues): both are welcome.

Deploy a PostgreSQL 19 database on bunny.net Magic Containers, alone or beside your app. It works without settings. Attach a persistent volume to keep its data. You run it yourself: it is not a managed service and not a cluster, and it has no failover.

## What you get

- Run the database alone, or in one app with your own containers. An app (a pod) is one or more containers that run together.
- Start without a password of your own. The image then generates one, and shows it in the log one time.
- Magic Postgres gets a Let's Encrypt certificate for your public Anycast IPv4 address.
- Set up Bunny Storage to back up your database. By default, you can restore it to a point in the past 14 days.
- Use the included extensions, for example pgvector for vector search, PostGIS for maps, and pg_cron for scheduled jobs.
- Set a webhook to receive alerts.

Begin with the [quick start](#quick-start). Read the [limits](#limits) before you store data that you need. For other tasks, see the [guides](#guides) and the [settings](#settings).

## Quick start

Deploy a database on Magic Containers, and run your first query. You need no copy of this repository, and edit no file. The target is five minutes, and [one run by hand](docs/what-works.md#quick-start) needed less. The time starts after you have these items:

- A bunny.net account with Magic Containers.
- macOS or Linux, with `openssl`. Use one terminal for all steps.
- Bunny CLI 0.25.1. Install it with `npm install -g @bunny.net/cli@0.25.1`, and then log in with `bunny login`.

These steps use the image `bunnyway/magic-postgres:19.0-v2`. If Docker Hub does not have it, use [the page there](https://hub.docker.com/r/bunnyway/magic-postgres), which has the text of the newest release.

### 1. Make the files

Paste this block. It makes the folder `my-db` in your home folder, with a new password in `.env` and the configuration in `bunny.jsonc`:

```sh
mkdir -m 700 ~/my-db && cd ~/my-db && mkdir .bunny && echo '{}' > .bunny/app.json &&
install -m 600 /dev/null .env && password=$(openssl rand -hex 24) &&
echo "SECRET_POSTGRES_PASSWORD=$password" > .env &&
cat > bunny.jsonc <<'END'
{
  "version": "2026-05-11",
  "app": {
    "name": "my-db",
    "regions": ["DE"],
    "scaling": { "min": 1, "max": 1 },
    "containers": {
      "db": {
        "image": "bunnyway/magic-postgres:19.0-v2",
        "env": { "POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD" },
        "endpoints": [
          { "type": "anycast", "ports": [{ "public": 5432, "container": 5432 }, { "public": 80, "container": 80 }] }
        ],
        "volumes": [{ "name": "postgres-data", "mount": "/var/lib/postgresql", "size": 1 }]
      }
    }
  }
}
END
```

If the folder exists already, the block changes nothing. **Then do not continue:** paste it again with a different name instead of `my-db`, in all three places.

The file `.bunny/app.json` gets the ID of your app. It must exist before the deploy: without it, the CLI can use a different app, from a folder above.

The database runs in Germany (`DE`), with a volume of 1 GB. You can make the volume larger later, but not smaller.

### 2. Deploy

**This step costs money:** it creates the app, its volume, and a public address. The image gets a certificate from Let's Encrypt, and accepts its [terms](https://letsencrypt.org/repository/) for you.

```sh
bunny apps deploy
```

### 3. Run your first query

This command starts `psql`, the command-line client of PostgreSQL, in the container:

```sh
bunny apps console -- psql -U postgres -P pager=off -c 'select version()'
```

The query must show PostgreSQL 19. In the first three minutes, the command can fail, because the platform first downloads the image. Examples are `has no containers`, and directly before the success `connection to server on socket "/var/run/postgresql/.s.PGSQL.5432" failed: No such file or directory`. Then run it again.

**This database has no backups yet.** If you lose its volume, you lose all data. [Turn on backups](docs/magic-containers.md#turn-on-backups) before you store data that you need.

### 4. Connect from your computer

Your app has one Anycast endpoint with the public ports 5432 and 80. You connect to port 5432. The image needs port 80 to get the [certificate](docs/outside.md#certificate).

Public connections require TLS and a password. **By default, everybody who has the password can connect.** If you know your own address, [restrict the access](docs/outside.md#restrict-the-access) to it.

You need `psql` on your computer: [install it](https://www.postgresql.org/download/), or continue to use the command of step 3.

```sh
bunny apps endpoints list
cat .env
psql "host=ADDRESS user=postgres dbname=postgres sslmode=require"
```

1. The first command shows the address in the column `Host`, before `:5432`. If it is empty, wait and run the command again.
2. The second command shows the password, after `=`. Copy it into your password manager.
3. In the third command, write your address instead of `ADDRESS`. Then enter the password. `postgres=#` means that you are connected. `\q` ends `psql`. If `psql` shows `No route to host` directly after the address appears, wait and run the command again.

### Next steps

Keep the complete folder, and show `.env` to nobody. **Never deploy a new app without `.env`:** the CLI then sends the name of the secret as the password, and the image refuses the start with [`MP105`](docs/messages.md#settings).

- [Turn on backups](docs/magic-containers.md#turn-on-backups). The storage costs money.
- [Run your app and the database in one app](docs/magic-containers.md#your-app-and-the-database-sidecar), without a public address for the database.
- [Change a setting or the image](docs/magic-containers.md#change-something-later).

### Delete the database

To stop the cost, delete the app. **This also deletes all its data.**

1. Run `bunny apps list` to find the ID of your app.
2. Run `bunny apps delete --id ID` with this ID.
3. Delete the folder too. For a new database, start again with step 1 of the quick start.

## Limits

These limits can cost you data:

- Attach a volume at `/var/lib/postgresql`, as the quick start does. **Without it, a new container loses all data.** The image can start without a volume, and then only warns. See [The volume](docs/magic-containers.md#the-volume).
- Without the three S3 settings, you have no backups. **You then lose the database with its volume.** See [Turn on backups](docs/magic-containers.md#turn-on-backups).
- With backups, a lost volume still loses the newest writes. The target is 1 minute at most while the storage works, and this is no guarantee. See [What you can lose](docs/restore.md#what-you-can-lose).
- Run one instance for each volume and each backup ID. The image finds a second one only on the same volume. Nothing stops a different one that writes to the same backups. See [What the image cannot prove](docs/restore.md#what-the-image-cannot-prove).

Other limits:

- With backups on, an empty volume requires your approval for a restore if its backup ID already has backups. The image does not silently start a new database. Each restore needs a new approval. See [A lost volume](docs/restore.md#a-lost-volume-restore_approval).
- Above 100 GB of backups, the image never deletes old ones, so the storage and its cost grow. See [Old backups](docs/backups.md#when-old-backups-stay-mp318).
- The image refuses a volume from a different major version of PostgreSQL. See [Official Postgres image](docs/official-image.md#use-a-volume-of-the-official-image).
- The image is only for `linux/amd64`.

## What works

[What works](docs/what-works.md) shows what passed on Magic Containers, and what passed only locally. It also lists what does not work, and what nobody tested.

**Some parts are tested only in part, or not at all.** The most important ones are:

- **Certificate:** a renewal with Let's Encrypt, a domain with its production directory, and a chain in `TLS_CERTIFICATE`.
- **Backups:** the deletion after 14 real days, and after a restore on Bunny Storage.
- **Access:** a different public port than 5432, and the use of TLS inside an app.
- **Volume:** one in a wrong folder that has data, and the correction in the dashboard.
- **Dashboard:** its suggestions for the settings of this image.
- **Webhook:** the events `backups_kept` and `deletion_wrong`.

## When something fails

**Do not delete the volume or the backups.** Read the log first: see [The database does not start](docs/messages.md).

| Problem | First action |
|---|---|
| The database does not start | Find the `MP` code in the log, and look it up in [Messages](docs/messages.md). |
| The log has no `[magic]` line | Look at the **System** tab. If the pull failed, check `image` and `registry` in `bunny.jsonc`. See [The values](docs/magic-containers.md#the-values). |
| The volume is empty or lost | Look for the old volume, and attach it. If it is lost, approve a restore. See [A lost volume](docs/restore.md#a-lost-volume-restore_approval). |
| The status shows `AT RISK` | Keep the container running. See [Is my data safe now?](docs/backups.md#is-my-data-safe-now) |
| Your app cannot connect | Make sure that the user `app` exists. See [Connect your app](docs/magic-containers.md#connect-your-app-sidecar). |
| You lost the password | Set a new one. See [The password](docs/messages.md#the-password). |
| You must replace the app | Find the old backup ID first. Without it, the new app creates an empty database. See [A new app](docs/backup-identity.md#a-new-app-for-the-same-database). |

## Try it locally

You need only Docker. This database makes no backups. **It is only for a look: `docker stop` deletes the container and its data.**

```sh
demo=$(docker run --rm -d --platform linux/amd64 -e POSTGRES_PASSWORD=local-only bunnyway/magic-postgres:19.0-v2)
docker exec "$demo" magic-postgres status
docker exec -it "$demo" psql -U postgres
docker stop "$demo"
```

The database needs some seconds to start. Use one terminal for all commands, because `$demo` has the ID of this container. Docker makes a new volume for it, and uses none of yours. A computer with ARM must emulate `linux/amd64`.

## Guides

- [What works](docs/what-works.md): see what is tested, and what does not work.
- [Deploy on Magic Containers](docs/magic-containers.md): deploy, connect your app, and change the database later.
- [Backups](docs/backups.md): check if your data is safe now.
- [Backup ID](docs/backup-identity.md): use an old database in a new app, or make a copy.
- [Restore](docs/restore.md): get a lost volume back, or go back to a moment.
- [Restore on your own PostgreSQL server](docs/own-server.md): use a backup without Magic Containers.
- [Messages](docs/messages.md): find the meaning of an `MP` code.
- [Connect from outside](docs/outside.md): choose who can connect, and use your own certificate.
- [Webhook](docs/webhook.md): receive alerts.
- [PostgreSQL settings](docs/postgres-settings.md): see which ones this image changes, and change one yourself.
- [Extensions](docs/extensions.md): see the complete list, and install one.
- [Official Postgres image](docs/official-image.md): compare it with this image.
- [Sort order](docs/sort-order.md): see how a new database sorts text, and what to do if the image refuses an old volume.
- [Contributing](CONTRIBUTING.md): build and test the image.

## Tags

| Tag | Meaning |
|---|---|
| `<postgres version>-v<number>`, for example `19.0-v2` | One release. It never moves. |
| `19` | The newest release with PostgreSQL 19. It moves. |
| With `.rc` and a number at the end | Only for tests, and not a release. Do not use it. |

The [changelog](CHANGELOG.md) has the differences between the releases, and what to do before an update.

## Settings

All settings of the image are optional environment variables. Add `_FILE` to a name to read the value from a file.

<!-- settings: generated by `make generate` -->

### Settings that you probably change

| Setting | Default | Description |
|---|---|---|
| `POSTGRES_USER` | `postgres` | The administrator of the database. Create a different user for your app. |
| `POSTGRES_PASSWORD` | Generated | The password of the user. A generated password appears in the logs one time. |
| `POSTGRES_DB` | Same as the user | The name of the database. |
| `S3_ENDPOINT` | None | The S3 address of the storage region, for example `de-s3.storage.bunnycdn.com`. |
| `S3_BUCKET` | None | The name of the storage zone. This is also the access key. |
| `S3_SECRET_KEY` | None | The password of the storage zone. |
| `BACKUP_DAYS` | `14` | How many days back you can restore. |
| `BACKUP_PASSPHRASE` | None | Encrypts the backups. If you lose it, nobody can read them. |
| `ALLOWED_IPS` | `0.0.0.0/0` | Who can connect from outside: IPv4 addresses or ranges, separated by commas. The default permits everybody with TLS and the password, if the public port is 5432. |
| `WEBHOOK_URL` | None | Receives the alerts. It must be a public address with `https://`. |

### All other settings

| Setting | Default | Description |
|---|---|---|
| `BACKUPS` | `auto` | `auto` turns backups on when the three S3 settings exist. `on` and `off` force it. |
| `BACKUP_INTERVAL` | `30s` | How often an idle or slow database sends its changes to S3, from `5s` to `1h`. A busy one sends them sooner. |
| `BACKUP_NAME` | From the app | The backup ID: the place of this database in the storage zone. Set it only for a new app with an old database, or for a second database in one app. |
| `AUTO_RESTORE` | `on` | Never restores without `RESTORE_APPROVAL`. With `off`, a request must have both `RESTORE_FROM` and `RESTORE_TO`. |
| `RESTORE_FROM` | Own backup | The backup ID of the database to copy. |
| `RESTORE_TO` | Newest data | The moment to restore, for example `2025-01-31T10:00:00Z`. |
| `RESTORE_APPROVAL` | None | The approval of an operator for one restore to an empty volume, from the message `MP416`. It works one time. |
| `TLS_DOMAIN` | None | A domain name for the automatic certificate, instead of the public address. Its A record must have this address. |
| `TLS_CERTIFICATE` | None | Your own TLS certificate, in PEM format. It replaces the automatic one. |
| `TLS_KEY` | None | The private key of your certificate, in PEM format. |
| `SORT_ORDER` | `builtin` | The default order of text in a new database. Only `builtin` works in this version. The image refuses a language. |
| `POSTGRES_CONFIG` | None | Extra lines for `postgresql.conf`. |

<!-- settings: end -->

### When a setting applies

- At each start, the image uses `POSTGRES_PASSWORD` and `POSTGRES_CONFIG`. Without `POSTGRES_PASSWORD`, the old password stays.
- `POSTGRES_USER` and `POSTGRES_DB` create a user and a database only on an empty volume. The user is the administrator, so [make a different one for your app](docs/extensions.md#a-user-for-your-app).
- `SORT_ORDER` is only for a new database. See [Sort order](docs/sort-order.md#a-new-database).
- `RESTORE_FROM`, `RESTORE_TO`, and `AUTO_RESTORE` are only for a restore to an empty volume. Each restore needs [`RESTORE_APPROVAL`](docs/restore.md#a-lost-volume-restore_approval). Without backups, `RESTORE_FROM` and `RESTORE_TO` stop the start.
- `TLS_DOMAIN` works only with an Anycast endpoint. The [automatic certificate](docs/outside.md#certificate) does not need it, but it needs the public ports 5432 and 80 on this endpoint.

These are settings of the image. For an option of PostgreSQL itself, for example `work_mem`, see [PostgreSQL settings that this image changes](docs/postgres-settings.md).

## License

[The code of Magic Postgres](https://github.com/BunnyWay/magic-postgres) has the [MIT license](LICENSE). The other software in the image has its own licenses.
