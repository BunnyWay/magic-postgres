# Magic Postgres

> Magic Postgres is not an official bunny.net project at the moment, so nobody commits to support, maintenance, or a response time. It is [tested](docs/what-works.md), and you can use it. If you have a problem or a question, open an [issue](https://github.com/BunnyWay/magic-postgres/issues): both are welcome.

One PostgreSQL 19 database for bunny.net Magic Containers, beside your app or alone. You run it yourself: it is not a managed service and not a cluster, and it has no failover.

## What the image chooses for you

It works without settings. These are its main choices:

- **One database in one instance.** An app (a pod) is one or more containers that run together, and it can run as many instances. With this image, it must be [one instance](docs/magic-containers.md#parts-that-are-off).
- **Only PostgreSQL 19, on one base OS.** The image refuses a volume from a different major version. See [Official Postgres image](docs/official-image.md#use-a-volume-of-the-official-image).
- **A generated password,** if you set none. The log shows it one time. See [The password](docs/messages.md#the-password).
- **TLS and the password for each connection from outside.** With the public port 5432, everybody who has the password can connect by default. Without this port and without your own list, only containers of the same app can. See [Who can connect](docs/outside.md#who-can-connect).
- **An automatic certificate for the Anycast IPv4 address.** It is from Let's Encrypt, and the image accepts the terms for you. This needs the public ports 5432 and 80 in one Anycast endpoint. See [Certificate](docs/outside.md#certificate).
- **Backups to Bunny Storage,** when the three S3 settings exist. An idle or slow database sends its changes about every 30 seconds, and a busy one sooner. By default, the image keeps what a restore of the last 14 days needs. See [Backups](docs/backups.md).
- **A restore only with your approval.** Each restore needs a new one. See [A lost volume](docs/restore.md#a-lost-volume-restore_approval).
- **A refusal, and not a guess.** For example, with backups on, the image creates no empty database if its backup ID already has a backup. See [Messages](docs/messages.md).
- **Extensions are included,** for example pgvector, PostGIS, and pg_cron. See [Extensions](docs/extensions.md#list).
- **Some PostgreSQL settings are different,** for example for the backups and for small volumes. See [PostgreSQL settings](docs/postgres-settings.md).

[What works](#what-works) · [Limits](#limits) · [Quick start](#quick-start) · [When something fails](#when-something-fails) · [Try it locally](#try-it-locally) · [Guides](#guides) · [Tags](#tags) · [Settings](#settings)

## What works

[What works](docs/what-works.md) shows what passed on Magic Containers, what passed only locally, what does not work, and what nobody tested.

**Some parts are tested only in part, or not at all.** Examples are the open access by default, the renewal of the certificate, the deletion of old backups, and a restore of more than 2 GB by the image.

## Limits

These limits can cost data:

- **Without a volume at `/var/lib/postgresql`, a new container loses all data.** The image can start without it, and then only warns. See [The volume](docs/magic-containers.md#the-volume).
- **Without the three S3 settings, there are no backups.** You then lose the database with its volume. See [Turn on backups](docs/magic-containers.md#turn-on-backups).
- **With backups, a lost volume still loses the newest writes.** The target is 1 minute at most while the storage works, and this is no guarantee. See [What you can lose](docs/restore.md#what-you-can-lose).
- **Run one instance for each volume and each backup ID.** The image finds a second one only on the same volume. Nothing stops a different one that writes to the same backups. See [What the image cannot prove](docs/restore.md#what-the-image-cannot-prove).

Above 100 GB of backups, the image never deletes old ones, so the storage and its cost grow. See [Old backups](docs/backups.md#when-old-backups-stay-mp318).

## Quick start

You get a PostgreSQL database on Magic Containers, and run a first query. You need no copy of this repository, and edit no file. The target is five minutes, after you have the items below.

This text is for the image `bunnyway/magic-postgres:19.0-v2`: if Docker Hub does not have it, use [the page there](https://hub.docker.com/r/bunnyway/magic-postgres), which has the text of the newest release.

You need:

- a bunny.net account with Magic Containers;
- macOS or Linux, with `openssl`. Use one terminal for all steps;
- Bunny CLI 0.25.1, with a login: `npm install -g @bunny.net/cli@0.25.1`, and then `bunny login`.

### 1. Make the files

Paste this block. It makes the folder `my-db`, with a new password in `.env` and the configuration in `bunny.jsonc`:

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

```sh
bunny apps console -- psql -U postgres -P pager=off -c 'select version()'
```

The query must show PostgreSQL 19. In the first minute, the command can fail, for example with `has no containers`. Then run it again.

**This database has no backups yet.** If you lose its volume, you lose all data. [Turn on backups](docs/magic-containers.md#turn-on-backups) before you store data that you need.

### 4. Connect from your computer

This needs `psql`, the [client of PostgreSQL](https://www.postgresql.org/download/). Without it, use the command of step 3.

```sh
bunny apps endpoints list
cat .env
psql "host=ADDRESS user=postgres dbname=postgres sslmode=require"
```

1. The first command shows the address in the column `Host`, before `:5432`. If it is empty, wait and run the command again.
2. The second command shows the password, after `=`. Copy it into your password manager.
3. In the third command, write your address instead of `ADDRESS`. Then enter the password. `postgres=#` means that you are connected. `\q` ends `psql`.

By default, everybody who has the password can connect. [Restrict the access](docs/outside.md#restrict-the-access) to your own address if you know it.

### Next steps

- **Keep the complete folder,** and show `.env` to nobody. **Never deploy a new app without `.env`:** the CLI then sends the text `SECRET_POSTGRES_PASSWORD` as the password, and everybody can know it.
- **Turn on backups.** The storage costs money. See [Turn on backups](docs/magic-containers.md#turn-on-backups).
- **Your app and the database in one app,** without a public address: see [Your app and the database](docs/magic-containers.md#your-app-and-the-database-sidecar).
- **Change a setting or the image:** see [Change something later](docs/magic-containers.md#change-something-later).
- **Stop the cost:** `bunny apps list` shows the ID of your app. `bunny apps delete --id ID` deletes this app and all its data. Then delete the folder too. For a new database, start again with step 1.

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

This needs only Docker, and makes no backups. **It is only for a look: `docker stop` deletes the container and its data.**

```sh
demo=$(docker run --rm -d --platform linux/amd64 -e POSTGRES_PASSWORD=local-only bunnyway/magic-postgres:19.0-v2)
docker exec "$demo" magic-postgres status
docker exec -it "$demo" psql -U postgres
docker stop "$demo"
```

The database needs some seconds to start. Use one terminal for all commands, because `$demo` has the ID of this container. Docker makes a new volume for it, and uses none of yours. The image is only for `linux/amd64`, so a computer with ARM must emulate it.

## Guides

- [What works](docs/what-works.md): what is tested, and what does not work?
- [Deploy on Magic Containers](docs/magic-containers.md): how do I deploy, connect, and change it?
- [Backups](docs/backups.md): is my data safe now?
- [Backup ID](docs/backup-identity.md): what do I do with a new app, or a copy?
- [Restore](docs/restore.md): how do I get a lost volume back?
- [Restore on your own PostgreSQL server](docs/own-server.md): how do I use a backup without Magic Containers?
- [Messages](docs/messages.md): what does this `MP` code mean?
- [Connect from outside](docs/outside.md): how do TLS and the allowed addresses work?
- [Webhook](docs/webhook.md): how do I get alerts?
- [PostgreSQL settings](docs/postgres-settings.md): which ones does this image change, and how do I change one?
- [Extensions](docs/extensions.md): what is there, for example pgvector and PostGIS?
- [Official Postgres image](docs/official-image.md): what is different?
- [Sort order](docs/sort-order.md): how does a new database sort text, and why does the image refuse my old volume?
- [Contributing](CONTRIBUTING.md): how do I build and test it?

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

- **At each start:** `POSTGRES_PASSWORD` and `POSTGRES_CONFIG`. Without `POSTGRES_PASSWORD`, the old password stays.
- **Only on an empty volume:** `POSTGRES_USER` and `POSTGRES_DB` create a user and a database. The user is the administrator, so [make a different one for your app](docs/extensions.md#a-user-for-your-app).
- **Only for a new database:** `SORT_ORDER`. See [Sort order](docs/sort-order.md#a-new-database).
- **Only for a restore to an empty volume:** `RESTORE_FROM`, `RESTORE_TO`, and `AUTO_RESTORE`. Each restore needs [`RESTORE_APPROVAL`](docs/restore.md#a-lost-volume-restore_approval). Without backups, `RESTORE_FROM` and `RESTORE_TO` stop the start.
- **Only with an Anycast endpoint:** `TLS_DOMAIN`. The [automatic certificate](docs/outside.md#certificate) does not need it, but it needs the public ports 5432 and 80 on this endpoint.

These are settings of the image. For an option of PostgreSQL itself, for example `work_mem`, see [PostgreSQL settings that this image changes](docs/postgres-settings.md).

## License

[The code of Magic Postgres](https://github.com/BunnyWay/magic-postgres) has the [MIT license](LICENSE). The other software in the image has its own licenses.
