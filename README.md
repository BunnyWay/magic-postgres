# Magic Postgres

PostgreSQL 19 for bunny.net Magic Containers, with IP certificates, S3 backups, and point-in-time recovery.
We maintain Magic Postgres. It is tested and ready to use.
It is currently an unofficial bunny.net project, without official bunny.net support.

[![Docker pulls](https://img.shields.io/docker/pulls/bunnyway/magic-postgres)](https://hub.docker.com/r/bunnyway/magic-postgres) [![License: MIT](https://img.shields.io/badge/license-MIT-blue)](LICENSE)

[Quick start](#quick-start) · [Settings](#settings) · [Guides](docs/guides.md) · [Report a vulnerability](SECURITY.md)

## Features

- **Optimized for Magic Containers.** New databases use small write-ahead log segments and checkpoint settings based on volume size.
- **Automatic IP certificates.** Get a Let's Encrypt certificate for your public Anycast IPv4 address without a domain name.
- **Database firewall.** Restrict external PostgreSQL connections to specific IPv4 addresses or networks with `ALLOWED_IPS`.
- **Automatic S3 backups.** Archive database changes to Bunny Storage. The default recovery window is 14 days.
- **Point-in-time recovery.** Approve a restore to an empty volume. Recover the latest archived changes or select a recovery time.
- **Restore to your own server.** Recover an S3 backup on a Linux server outside Magic Containers.
- **PostgreSQL extensions.** Use pgvector for vector search, PostGIS for spatial queries, and pg_cron for scheduled jobs.
- **Standalone or sidecar deployment.** Run a dedicated database or connect through `localhost` from another container in the same app.
- **Webhook alerts.** Send backup, recovery, and certificate events to an HTTPS endpoint.

## Non-goals and limits

- **No sharding or multi-master replication.** All writes go to one PostgreSQL primary.
- **Crash recovery.** If PostgreSQL crashes, Magic Containers restarts the container even without health checks. Configure your app to reconnect.
- **Node outages.** The volume stays on its node. If the node goes offline, Magic Containers restarts the app when the node returns.
- **Database size.** Data, indexes, and write-ahead logs must fit on one volume. Magic Containers allows up to 100 GB per volume on standard accounts and 30 GB on trial accounts.
- **Storage performance.** Magic Containers limits each volume to 10 MB/s for reads and 10 MB/s for writes.
- **Backup retention.** Automatic deletion stops above 100 GB of backups. Storage costs can increase.

See [test results and deployment limits](docs/test-results.md).

## Roadmap

We plan to add these features in this order.

- **Read replicas.** Run read-only queries on a copy that receives changes from the primary.
  The image has a replica mode with [tests on Magic Containers](docs/test-results.md#tested-on-magic-containers). See [how to add a read-only replica](docs/read-only-replica.md).
- **Manual failover.** Promote a replica after you confirm that the old primary has stopped and cannot resume writes.
- **Automatic failover.** The system promotes a replica only after it blocks writes on the old primary.

## Quick start

Deploy one database in Italy with a 1 GB volume and a public Anycast address. Backups are off.
The app, volume, and address incur charges.

Use Bunny CLI 0.25.1 (`npm install -g @bunny.net/cli@0.25.1`), `openssl`, and [psql](https://www.postgresql.org/download/).
Sign in with `bunny login`. Use the same terminal for setup and deployment.

These instructions use `bunnyway/magic-postgres:19.0-v4`. Until that tag appears, follow the [published release instructions on Docker Hub](https://hub.docker.com/r/bunnyway/magic-postgres).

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
        "image": "bunnyway/magic-postgres:19.0-v4",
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
Restrict client addresses with `ALLOWED_IPS` and verify the server certificate.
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
| `BACKUP_DAYS` | `14` | The recovery window in days: how far back you can restore. |
| `BACKUP_PASSPHRASE` | None | Encrypts the backups. Without it, or with only the name of a secret, new backups are not encrypted. If you lose it, nobody can read them. |
| `ALLOWED_IPS` | `0.0.0.0/0` | Who can connect from outside: IPv4 addresses or ranges, separated by commas. The default permits everybody with TLS and the password, if the public port is 5432. |
| `WEBHOOK_URL` | None | Receives the alerts. It must be a public address with `https://`. |

### All other settings

| Setting | Default | Description |
|---|---|---|
| `BACKUPS` | `auto` | `auto` turns backups on when the three S3 settings exist. `on` and `off` force it. |
| `BACKUP_INTERVAL` | `30s` | After changes, PostgreSQL closes a write-ahead log (WAL) segment that is not full after this time, from `5s` to `1h`. The upload to S3 follows. |
| `BACKUP_NAME` | From the app | The backup ID. It selects the backup location of this database in the storage zone. Set it only for a new app with an old database, or for a second database in one app. |
| `AUTO_RESTORE` | `on` | Never restores without `RESTORE_APPROVAL`. With `off`, a request must have both `RESTORE_FROM` and `RESTORE_TO`. |
| `RESTORE_FROM` | Own backup | The backup ID of the database to copy. |
| `RESTORE_TO` | Latest data | The recovery target time for point-in-time recovery, for example `2025-01-31T10:00:00Z`. |
| `RESTORE_APPROVAL` | None | The approval of an operator for one restore to an empty volume, from the message `MP416`. It works one time. |
| `REPLICA_OF` | None | Makes this app a read-only replica. The value is the address of the primary, with an optional port. The first start needs an empty volume. Set `REPLICA_PASSWORD`, and no S3 settings. |
| `REPLICA_PASSWORD` | None | On the primary, permits physical replication over TLS when external access is open. On a replica, it is the same password. Use a separate random password of at least 16 characters. |
| `TLS_AUTO_CERTIFICATE` | `on` | Set `off` to leave port 80 to your web app. PostgreSQL uses your certificate or a self-signed one for TLS. |
| `TLS_DOMAIN` | None | A domain name for the automatic certificate, instead of the public address. Its A record must have this address. |
| `TLS_CERTIFICATE` | None | Your own TLS certificate, in PEM format. It replaces the automatic one. |
| `TLS_KEY` | None | The private key of your certificate, in PEM format. |
| `SORT_ORDER` | `builtin` | The default collation (sort order of text) in a new database. Only `builtin` works in this version. The image refuses a language. |
| `POSTGRES_CONFIG` | None | Extra lines for `postgresql.conf`. |

<!-- settings: end -->

## Try it locally

You need only Docker. This database makes no backups. **Use it only for evaluation: `docker stop` deletes the container and its data.**

```sh
demo=$(docker run --rm -d --platform linux/amd64 -e POSTGRES_PASSWORD=local-only bunnyway/magic-postgres:19.0-v4)
docker exec "$demo" magic-postgres status
docker exec -it "$demo" psql -U postgres
docker stop "$demo"
```

The database takes several seconds to start. Use one terminal for all commands, because `$demo` has the ID of this container. Docker makes a new volume for it, and uses none of yours. A computer with ARM must emulate `linux/amd64`.

## License

[The code of Magic Postgres](https://github.com/BunnyWay/magic-postgres) has the [MIT license](LICENSE). The other software in the image has its own licenses.
