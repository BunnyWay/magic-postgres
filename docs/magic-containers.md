# Deploy on Magic Containers

The folder [`templates`](../templates) has three files for the `bunny` CLI.

**Nobody deployed these exact files yet.** The CLI accepts their format in a dry run. The image itself passed tests on the platform, with generated files: see [What is not proven](#what-is-not-proven). Use no customer data.

| Template | Use it for | Public endpoint |
|---|---|---|
| `sidecar/app.template.jsonc` | Your app and Postgres in one pod | None |
| `standalone/app.template.jsonc` | Postgres alone. Only the console can connect. | None |
| `standalone/external.template.jsonc` | Postgres alone, for clients on a list | Port 5432, with your certificate |

All of them have one region, one instance, and a volume at `/var/lib/postgresql`. **Do not change these.** Each other instance gets its own empty volume.

## Before you start

You need:

- **A verified image.** The [test evidence](release-gates.md#evidence-ledger) has the digest and the run of the private test image. For a newer one, use the digest from the summary of "Verify". See [Private release](private-release.md).
- **Pull access,** see the next section.
- **An empty storage zone** with S3, only for this database. The key can read and delete all files in the zone.
- **Bunny CLI 0.22.0.** The `apps` commands are a preview, and a different version can behave differently.
- **Approval for the cost** of the app, the volume, and the storage.

### Pull access

The token stays in your bunny.net account, and never in a file.

1. On GitHub, give a user the role "Read" on the package.
2. With this user, make a classic token with only `read:packages` and `read:org`. If the organization has single sign-on, authorize the token.
3. Add the registry. The CLI asks for the token. Do not use `--password`, because the shell keeps it in its history.

   ```sh
   bunny apps registries add --name ghcr-magic-postgres --server ghcr.io --username YOUR_USER
   bunny apps registries list
   ```

4. Write the ID from the list into `REPLACE_GHCR_REGISTRY_ID`. For the sidecar, do the same for the registry of your app.

Never make the package public to correct a failed pull.

## Deploy

1. Make a folder outside Git, and copy the two files of one template:

   ```sh
   mkdir -m 700 ~/my-db
   cp templates/standalone/app.template.jsonc ~/my-db/bunny.jsonc
   install -m 600 templates/standalone/env.template ~/my-db/.env
   ```

   | Template | Settings | Secrets |
   |---|---|---|
   | Sidecar | `sidecar/app.template.jsonc` | `sidecar/env.template` |
   | Standalone | `standalone/app.template.jsonc` | `standalone/env.template` |
   | Standalone, open | `standalone/external.template.jsonc` | `standalone/external.env.template` |

2. Replace each `REPLACE_…`. For the size, also remove the quotes. Make each password with `openssl rand -hex 24`.
3. Keep a copy of the secrets in your password manager. **Without `BACKUP_PASSPHRASE`, nobody can read the backups.**
4. Check the files. Both commands create nothing:

   ```sh
   sh templates/check.sh ~/my-db
   cd ~/my-db && bunny apps deploy --dry-run
   ```

   The dry run needs a login, but it does not contact bunny.net. It shows the names of the secrets, and not their values. "An unexpected error" usually means that the size is not a number.

5. **This step creates the app, and it costs money:**

   ```sh
   bunny apps deploy --container db
   ```

   Always use `--container db`. If a file has two containers, the CLI otherwise ignores your registry IDs. It then selects a registry by its host name.

6. Wait for `MP201` in the [log](https://bunny.net/docs/magic-containers/logs), and for `MP308` after the first backup. Then look at the status:

   ```sh
   bunny apps exec --container db -- magic-postgres status
   ```

7. Delete `.env`. An update of the image does not need it. Keep `bunny.jsonc` and the folder `.bunny`, which has the ID of the app.

**Do not skip `check.sh`.** If a secret is not in `.env`, the CLI does not stop. It sends the name, for example `SECRET_POSTGRES_PASSWORD`, as the password.

## Connect your app (sidecar)

The app gets `DATABASE_URL`, and no other secret. It connects to `localhost` with the user `app`, which is not the administrator. This user does not exist yet, so your app must try again until you create it:

```sh
bunny apps exec --container db
psql -U postgres
```

```sql
create role app login;
\password app
create database app owner app;
```

Enter the password from `SECRET_DATABASE_URL`. `\password` keeps it out of the log. Your app must also not write `DATABASE_URL` to its log.

Your app has no public endpoint. To add one, use the port of your app, and **never 5432**:

```sh
bunny apps endpoints add --container app --type cdn --no-ssl --public-port 443 --container-port 8080
```

`--no-ssl` is for an app with plain HTTP. Without it, the CLI expects TLS in your app.

## Open the database (standalone)

Use `external.template.jsonc`. Read [Connect from outside](outside.md) first.

1. Get a certificate for a domain name, for example `db.example.com`. The image cannot get one: see [the gates](#parts-that-are-off).
2. Write the certificate and the key into `.env`, between the quotes.
3. Set `ALLOWED_IPS` to the addresses of your clients. The CLI makes an IPv4 address, so use IPv4. `check.sh` refuses `/0`.
4. Deploy. Then find the address, and create an A record for it:

   ```sh
   bunny apps endpoints list
   ```

5. Connect with a full check of the certificate. `system` needs `psql` 16 or later. For your own authority, use the path of its certificate.

   ```sh
   psql "host=db.example.com user=postgres dbname=postgres sslmode=verify-full sslrootcert=system"
   ```

6. Prove that the door is closed for all others. Both must fail:
   - the same command from an address that is not on the list;
   - `sslmode=disable` from an address on the list.

**If step 6 fails, remove the endpoint immediately** with `bunny apps endpoints remove ENDPOINT_ID`. If an address on the list cannot connect, the platform possibly hides it. Do not make the list wider.

`sslmode=require` encrypts, but does not check the server. For daily work, create [a user for your app](extensions.md#a-user-for-your-app).

**Renew the certificate yourself.** Change both values as below. An expired certificate closes the access with `MP606`.

## Change something later

**A deploy of an existing app changes only the image.** It ignores other changes in the file, for example in `env`.

- **Image:** change the tag and the digest, run the dry run, and deploy again with `--container db`. The database is not available during the change. Keep the old digest to go back.
- **Settings:** write only the changed settings into a file with mode 600, with their real names, for example `POSTGRES_PASSWORD=…`:

  ```sh
  bunny apps env push changed.env --container db --dry-run
  bunny apps env push changed.env --container db
  bunny apps restart
  ```

  Delete the file after this. Do not send the `.env` of the template: its names start with `SECRET_`.

These commands are dangerous here:

| Command | Problem |
|---|---|
| `bunny apps pull` | Writes all secrets into `bunny.jsonc`, and removes the digest |
| `bunny apps env list` | Shows all secrets |
| `bunny apps env set` | The secret stays in the history of the shell |
| `--allow-split-volumes` | Gives you more than one database, each with different data |

Each person with access to the app in bunny.net can read its settings, and so its secrets.

## Backups

The templates have `BACKUPS=on`, so the database does not start without S3. To start without backups, set `BACKUPS` to `off`, and remove the three `S3_…` lines, `BACKUP_NAME`, and `BACKUP_PASSPHRASE`. You then lose all data with the volume.

- **`BACKUP_NAME` must be unique.** Keep it for the life of this database, also in a new app.
- **A volume is on one computer.** If its disk fails, the platform gives you an empty volume. The image then finds the backup, and refuses to start with `MP401`. It does not create an empty database.
- **Do not delete the volume.** This version cannot restore it. See [What you can do today](restore.md#what-you-can-do-today).

More: [Backups](backups.md).

## Parts that are off

| Part | Today | Gate |
|---|---|---|
| Restore | Refuses. `RESTORE_FROM` and `RESTORE_TO` stop the start with an empty volume. `AUTO_RESTORE` has no effect. The current source only checks `RESTORE_APPROVAL`, and the private test image does not have it. | The proof of a single instance. Each restore then still needs an approval. See [Restore](restore.md#limits). |
| Proof of a single instance | A lock finds a second container only on the same computer. Run only one app for each `BACKUP_NAME`. | The code exists, but the image does not use it. |
| Deletion of old backups | `BACKUP_DAYS` has no effect. **The storage and its cost grow without a limit.** | A test with real Bunny Storage. See [When the deletion comes](backups.md#when-the-deletion-comes). |
| Certificate from Let's Encrypt (ACME) | Off without the `ACME_` settings. | No test has a real authority, or port 80 of a public address. See [Connect from outside](outside.md#certificate-from-an-authority). |

The templates do not contain these settings.

## What is not proven

These parts passed on Magic Containers with the private test image: the private pull, a restart on the same volume, the login from a second container, and backups. See the [test evidence](release-gates.md#evidence-ledger).

Each point below still needs a test there with your approval:

- These templates and commands work exactly as written.
- The lock of the volume stops a second container. The test had two starts in one container.
- Data stays after an update to a different image, and after a rollback.
- Postgres stops cleanly in the 30 seconds that the platform gives. The file has no field for this time.
- A certificate with many lines arrives unchanged.
- The image sees the real address of a client, so `ALLOWED_IPS` works.

`MP206` in the log means that the image sees no volume: stop, and write no data.

**The templates have no health check.** Postgres listens only on `localhost`, so a check from the platform can fail. A check can also stop a database that repairs itself or waits for S3.
