# Magic Postgres

> Magic Postgres is not an official bunny.net project at the moment, so nobody commits to support, maintenance, or a response time. It is [tested](docs/what-works.md), and you can use it. If you have a problem or a question, open an [issue](https://github.com/BunnyWay/magic-postgres/issues): both are welcome.

One PostgreSQL 19 database for bunny.net Magic Containers, beside your app or alone. It works without settings, and then makes its own password. With your storage key, it makes backups to Bunny Storage.

On Magic Containers, you deploy an app (a pod): one or more containers that run together. An app can run as many instances. With this image, it must be one instance.

You run it yourself. It is not a managed service and not a cluster, and it has no failover.

[What works](#what-works) · [Limits](#limits) · [Quick start](#quick-start) · [Try it locally](#try-it-locally) · [Guides](#guides) · [Settings](#settings)

## What works

Tested on Magic Containers with test data:

- **Restart.** Data stays after a restart, or a stop and start, on the same volume.
- **Sidecar.** A second container in the same app connects with a password.
- **Backups** go to Bunny Storage, encrypted with your passphrase. Writes continue while the container cannot reach the storage.
- **Restore** of a lost volume, a moment, or a copy. The image refuses an empty volume if a backup exists. It restores only after a [one-time approval](docs/restore.md#a-lost-volume-restore_approval). The largest one had 2 GB of data.
- **Update** from an earlier build and back, without load. With backups, the database was away for 34 seconds.
- **Access from outside over IPv4,** with TLS, your own certificate, a password, and a [list of addresses](docs/outside.md). A chain of certificates passed only from files, and not in `TLS_CERTIFICATE`.
- **Alerts.** 21 of the 23 events arrived at a [webhook](docs/webhook.md). `backups_kept` and `deletion_wrong` passed only local tests.

Tested only in part:

- **Automatic certificate.** The image gets and renews a certificate from [Let's Encrypt](docs/outside.md#certificate), and accepts its terms for you. This needs one Anycast endpoint with the public ports 5432 and 80. The first certificate for the public address passed. A domain passed only with the test directory of Let's Encrypt, and a renewal only with a test authority.
- **Restore of 80 GB.** A test script did it, and not the image.
- **Deletion of old backups** after `BACKUP_DAYS`, 14 by default. On Bunny Storage, the image deleted all old backups of a test. Their age was invented, and no test ran for 14 days. The deletion after a restore passed only local tests. Above 100 GB of backups, the deletion never starts. If it stops or does not start, the storage and its cost grow.

**How it is tested:** automated tests of the code and of the real image, crash and restore tests, and runs on Magic Containers with Bunny Storage. [What works](docs/what-works.md) has the proof and the limits of each part.

## Limits

- **With backups, you can restore a lost volume, and you lose about the last 30 seconds of writes.** Six crash tests lost 0.1 to 27.9 seconds. The target is 1 minute at most while the storage works. If the storage does not answer, the changes wait on the volume, and the loss can be larger. See [What you can lose](docs/restore.md#what-you-can-lose).
- **Backups need the three S3 settings.** Without them, you lose the database with its volume. Then make copies with `pg_dump`.
- **The data needs a volume at `/var/lib/postgresql`.** Without it, the image starts and warns with `MP206`, and a new container loses all data. On Magic Containers, a volume in a different folder can also stop a new database with `MP207`. The quick start below adds the correct volume.
- **Run one instance for each volume and each backup ID.** The image finds a second one only on the same volume. Nothing stops a different one that writes to the same backups.
- **One base OS, and only the last stable major version of PostgreSQL.** The image refuses a volume from a different major version. Move the data with `pg_dump`.

## Quick start

You get a PostgreSQL database on Magic Containers, and run a first query. You need no copy of this repository, and edit no file. The target is five minutes, after you have the items below.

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
        "image": "bunnyway/magic-postgres:19.0-v1",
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

**The image `19.0-v1` needs [your list of addresses](docs/outside.md#restrict-the-access) for this step, and the next release does not.**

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

**Do not delete the volume or the backups.** Read the log first: open your app in the dashboard, then **Logging**, **Logs**, **Application**. The lines of the image start with `[magic]`. The page [Logs](https://bunny.net/docs/magic-containers/logs) has the details.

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
demo=$(docker run --rm -d --platform linux/amd64 -e POSTGRES_PASSWORD=local-only bunnyway/magic-postgres:19.0-v1)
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
- [Messages](docs/messages.md): what does this `MP` code mean?
- [Connect from outside](docs/outside.md): how do TLS and the allowed addresses work?
- [Webhook](docs/webhook.md): how do I get alerts?
- [Extensions](docs/extensions.md): what is there, for example pgvector and PostGIS?
- [Official Postgres image](docs/official-image.md): what is different?
- [Sort order](docs/sort-order.md): how does a new database sort text, and why does the image refuse my old volume?
- [Contributing](CONTRIBUTING.md): how do I build and test it?

## Settings

All settings are optional. Add `_FILE` to a name to read the value from a file.

- **At each start:** `POSTGRES_PASSWORD` and `POSTGRES_CONFIG` apply. Without `POSTGRES_PASSWORD`, the old password stays.
- **Only on an empty volume:** `POSTGRES_USER` and `POSTGRES_DB` create a user and a database.
- **Only for a restore to an empty volume:** `RESTORE_FROM`, `RESTORE_TO`, and `AUTO_RESTORE`. Each restore needs `RESTORE_APPROVAL`. Without backups, `RESTORE_FROM` and `RESTORE_TO` stop the start.
- **Only with an Anycast endpoint:** `TLS_DOMAIN`. The [automatic certificate](docs/outside.md#certificate) does not need it, but it needs the public ports 5432 and 80 on this endpoint.

**All settings, with their defaults: [Settings](docs/docker-hub.md#settings).** The same page is on Docker Hub.
