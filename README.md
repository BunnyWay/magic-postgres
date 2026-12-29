# Magic Postgres

PostgreSQL 19 for bunny.net Magic Containers, with IP certificates, S3 backups, and point-in-time recovery.
This is not an official bunny.net project at the moment, so nobody commits to support, maintenance, or a response time.
The image is [tested](docs/test-results.md), and you can use it. Open an [issue](https://github.com/BunnyWay/magic-postgres/issues) for questions or problems.

[![Docker pulls](https://img.shields.io/docker/pulls/bunnyway/magic-postgres)](https://hub.docker.com/r/bunnyway/magic-postgres) [![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

## Features

- **[Optimized for Magic Containers](docs/magic-containers-optimizations.md).** New databases use small write-ahead log segments and checkpoint settings based on volume size.
- **[Automatic IP certificates](docs/lets-encrypt-certificates.md).** Get a Let's Encrypt certificate for your public Anycast IPv4 address without a domain name.
- **[Database firewall](docs/firewall-allowed-ips.md).** Restrict external PostgreSQL connections to specific IPv4 addresses or networks with `ALLOWED_IPS`.
- **[Automatic S3 backups](docs/backups.md).** Archive database changes to Bunny Storage. The default recovery window is 14 days.
- **[Point-in-time recovery](docs/restore.md).** Approve a restore to an empty volume. Recover the latest archived changes or select a recovery time.
- **[Restore to your own server](docs/restore-backup-to-your-own-server.md).** Recover an S3 backup on a Linux server outside Magic Containers.
- **[PostgreSQL extensions](docs/extensions.md).** Use pgvector for vector search, PostGIS for spatial queries, and pg_cron for scheduled jobs.
- **[Standalone or sidecar deployment](docs/standalone-or-sidecar.md).** Run a dedicated database or connect through `localhost` from another container in the same app.
- **[Webhook alerts](docs/webhook.md).** Send backup, recovery, and certificate events to an HTTPS endpoint.

Jump to the [quick start](#quick-start), [settings](#settings), or [guides](#guides).

## Non-goals and limits

- **No replicas or automatic failover.** Magic Postgres runs one instance per volume. If PostgreSQL crashes, the container exits. Magic Containers [restarts it automatically](https://bunny.net/docs/magic-containers/restart-policy), even without [health checks](docs/magic-containers.md#parts-that-are-off). [Configure your app to reconnect](docs/test-results.md#updates-and-availability).
- **Node outages.** The [volume stays on its node](https://bunny.net/docs/magic-containers/persistent-volumes#node-unavailability). If the node goes offline, Magic Containers restarts the app when the node returns.
- **Persistent storage.** Mount a [volume](docs/magic-containers.md#the-volume) at `/var/lib/postgresql`. Without it, a new container loses the database.
- **Recovery.** Without backups, you lose the database if you lose the volume. [Approve each restore](docs/restore.md#a-lost-volume-restore_approval) and check [which writes you can lose](docs/restore.md#what-you-can-lose).
- **Backup retention.** [Automatic deletion stops](docs/backups.md#when-old-backups-stay-mp318) above 100 GB of backups. Storage costs can increase.
- **Major upgrades.** [Export and import your data](docs/magic-containers-optimizations.md#use-a-volume-of-the-official-image) to change PostgreSQL major versions.

See the full [design choices](docs/test-results.md#design-choices) and [operating limits](docs/test-results.md#operating-limits).

## Quick start

Deploy one database in Italy with a 1 GB volume and a public Anycast address. Backups are off.
The app, volume, and address incur charges.

Use Bunny CLI 0.25.1 (`npm install -g @bunny.net/cli@0.25.1`), `openssl`, and [psql](https://www.postgresql.org/download/).
Sign in with `bunny login`. Use the same terminal for setup and deployment.

These instructions use `bunnyway/magic-postgres:19.0-v2`. Until that tag appears, follow the [published release instructions on Docker Hub](https://hub.docker.com/r/bunnyway/magic-postgres).

### Configure the database

**Create the app folder and password.** Paste these commands into a macOS or Linux terminal.
They create a new folder at `~/my-db` and save the database password in `.env`.
If setup reports an error, stop before deployment.

```sh
mkdir -m 700 ~/my-db && cd ~/my-db &&
mkdir .bunny && echo '{}' > .bunny/app.json &&
password=$(openssl rand -hex 24) &&
(umask 077 && echo "SECRET_POSTGRES_PASSWORD=$password" > .env)
```

**Save the app configuration.** Copy this block into a new file named `bunny.jsonc` in the app folder.

```jsonc
{
  "version": "2026-05-11",
  "app": {
    "name": "my-db",
    "regions": ["IT"],
    "scaling": { "min": 1, "max": 1 },
    "containers": {
      "db": {
        "image": "bunnyway/magic-postgres:19.0-v2",
        "env": { "POSTGRES_PASSWORD": "SECRET_POSTGRES_PASSWORD" },
        "endpoints": [
          {
            "type": "anycast",
            "ports": [
              { "public": 5432, "container": 5432 },
              { "public": 80, "container": 80 }
            ]
          }
        ],
        "volumes": [{ "name": "postgres-data", "mount": "/var/lib/postgresql", "size": 1 }]
      }
    }
  }
}
```

### Deploy

```sh
bunny apps deploy
```

### Connect

```sh
bunny apps endpoints list
psql "host=ADDRESS user=postgres dbname=postgres sslmode=require"
```

Replace `ADDRESS` with the IPv4 address before `:5432` in the `Host` column.
If the address is empty, wait for the app to start and list the endpoints again.
If `psql` shows `No route to host`, wait a few seconds and run it again.
At the password prompt, open `.env` in your app folder and enter the value after `=`.
At the `postgres=#` prompt, try `SELECT version();`.

By default, any IPv4 client with valid credentials can connect.
[Restrict client addresses](docs/firewall-allowed-ips.md) and [verify the server certificate](docs/lets-encrypt-certificates.md#verify-the-server).
[Enable backups](docs/magic-containers.md#turn-on-backups) before you store data you need.

## Settings

All settings of the image are optional environment variables. Add `_FILE` to a name to read the value from a file.

See [when settings take effect](docs/magic-containers.md#when-settings-take-effect) before you change an existing database.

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

## Guides

- [Deploy on Magic Containers](docs/magic-containers.md) covers templates, persistent volumes, and configuration updates.
- [Backup identity](docs/backup-identity.md) explains how to select the correct backup when you replace or copy a database.
- [PostgreSQL settings](docs/postgres-settings.md) lists the image defaults and the settings you can change.
- [Sort order](docs/sort-order.md) covers new databases and compatibility checks for existing volumes.
- [Log codes](docs/log-codes.md) explains each `MP` code and what to do when it appears.
- [Test results](docs/test-results.md) show the configurations that passed local and platform tests.
- [Contributing](CONTRIBUTING.md) explains how to build and test the image.

## Try it locally

You need only Docker. This database makes no backups. **It is only for a look: `docker stop` deletes the container and its data.**

```sh
demo=$(docker run --rm -d --platform linux/amd64 -e POSTGRES_PASSWORD=local-only bunnyway/magic-postgres:19.0-v2)
docker exec "$demo" magic-postgres status
docker exec -it "$demo" psql -U postgres
docker stop "$demo"
```

The database needs some seconds to start. Use one terminal for all commands, because `$demo` has the ID of this container. Docker makes a new volume for it, and uses none of yours. A computer with ARM must emulate `linux/amd64`.

## Tags

| Tag | Meaning |
|---|---|
| `<postgres version>-v<number>`, for example `19.0-v2` | One release. It never moves. |
| `19` | The newest release with PostgreSQL 19. It moves. |
| With `.rc` and a number at the end | Only for tests, and not a release. Do not use it. |

The [changelog](CHANGELOG.md) has the differences between the releases, and what to do before an update.

## License

[The code of Magic Postgres](https://github.com/BunnyWay/magic-postgres) has the [MIT license](LICENSE). The other software in the image has its own licenses.
