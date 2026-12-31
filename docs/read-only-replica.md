# Add a read-only replica

Run read-only queries on a second app that receives the changes of your database.
The primary is the app with your database. It stays the only database that accepts writes.
The replica has its own volume. PostgreSQL sends the changes over TLS, and the primary does not wait for the replica.

**Only local Docker tests cover replicas of this image. It has no result on Magic Containers.** See the [test results](test-results.md#updates-and-availability).

## Before you start

This guide uses the folder `~/my-db` for the primary and `~/my-db-replica` for the replica.
**Do the volume check first.** Do not change a setting or the image of the primary before it.

### Check the volume of the primary

**Setup step 2 starts the primary again in a new container. Without a volume, this deletes the database.**
Each later change of a setting also starts a new container.

1. Show the volumes of the primary. The list must have one at `/var/lib/postgresql`:

   ```sh
   cd ~/my-db && bunny apps volumes list
   ```

2. Look at the [log](log-codes.md#read-the-log) of the last start of the primary. **With `MP206`, stop:** the database is only in the container.
   First read [Copy a database without a volume (MP206)](magic-containers.md#copy-a-database-without-a-volume-mp206).

**Continue only if the list has this volume, and the log of the last start has `MP201` and no `MP206`.**

### Requirements

- **Image.** Both apps need `19.0-v4` or a later image, with the same major version of PostgreSQL.
- **Primary.** Its Anycast endpoint has the public port 5432, as in the [quick start](../README.md#quick-start). Without [external access](firewall-allowed-ips.md#who-can-connect), it permits no replication login (`MP503`).
  Do not use `wal_level=minimal`. With this value and `REPLICA_PASSWORD`, the primary does not start (`MP213`).
- **One replica.** Does the primary already have a replica? Then do not use the setup, because step 2 changes its password.
- **Other replication slots.** `REPLICA_PASSWORD` sets a [WAL limit](postgres-settings.md#when-a-row-applies) for all replication slots of the primary. A different client that is too far behind can then lose its changes.
- **Volume.** Give the replica a volume of the same size as the primary, or larger.
- **Costs.** The second app, its volume and its address cost money.

| Setting | On the primary | On the replica |
|---|---|---|
| `REPLICA_PASSWORD` | Permits the replication login of one replica | The same value, for the login to the primary |
| `REPLICA_OF` | Do not set it | The address of the primary, with an optional port, for example `203.0.113.7:5432` |

**`REPLICA_PASSWORD` gives read access to all data of the primary.** Use at least 16 characters, and a different random value for each primary.
Both settings take effect at the next start of the container.

### Settings from files

**If an app reads a setting from a file, for example with `REPLICA_PASSWORD_FILE`, do not use the commands of this guide for that setting.**
The image refuses a value together with its `_FILE` form. The log then shows `MP101`, and PostgreSQL does not start.
This guide has no tested steps for such a setting.

### Not tested

This guide gives steps for one way only. Settings are values, and each app has an endpoint with the public port 5432.
Each app uses the certificate that the image makes. This guide has no tested steps for these variants:

- Settings from files
- Your own certificate on a replica
- An automatic certificate on a replica
- Readers through `localhost`, without an endpoint
- A later change of the replication password
- A later change of the address, or a second app that shares the address
- The steps after an approved restore of the primary
- An update between two image versions with a replica
- A primary with tablespaces. No test covers it with a replica. Avoid them, as for [restores](restore.md#limits).
- Two of these variants together

**With such a variant, check the result of each step before you do the next one.**

### Copy time

The first start copies the complete database.
We measured the time on Magic Containers with the plain PostgreSQL 19 image, and not with Magic Postgres:

| Database | Copy |
|---|---|
| 1 GB | About 2 minutes |
| 10 GB | About 16 minutes |

Only a small database can have a replica within five minutes.

## Set up the replica

**After step 1, you can do steps 2 and 3 in each order.** Without the primary, the replica waits and tries again (`MP513`).

### 1. Prepare the password and the folder

These commands make the folder of the replica and one new password. If the folder exists, they stop.
They write the password into two files, so it does not appear in the shell history. They change nothing on the primary.
**`changed.env` is only for the primary, and `.env` is only for the replica. Never send the file of one app to the other app.**

```sh
mkdir -m 700 ~/my-db-replica && cd ~/my-db-replica &&
mkdir .bunny && echo '{}' > .bunny/app.json &&
(umask 077 && p=$(openssl rand -hex 24) &&
echo "SECRET_REPLICA_PASSWORD=$p" > .env &&
echo "REPLICA_PASSWORD=$p" > changed.env)
```

Put the password from `.env` into your password manager now. You need it again for a new copy.

Find the address of the primary. It is the IPv4 address before `:5432` in the `Host` column.

```sh
cd ~/my-db && bunny apps endpoints list
```

### 2. Set the password on the primary

This step starts the primary again. Its clients must reconnect.
Do it only after the [volume check](#check-the-volume-of-the-primary).

```sh
cd ~/my-db && bunny apps env push ~/my-db-replica/changed.env --container db
```

Wait for a new `MP201` in the log of the primary.

### 3. Deploy the replica

Save this block as `bunny.jsonc` in the folder of the replica:

```jsonc
{
  "version": "2026-05-11",
  "app": {
    "name": "my-db-replica",
    "regions": ["IT"],
    "scaling": { "min": 1, "max": 1 },
    "containers": {
      "db": {
        "image": "bunnyway/magic-postgres:19.0-v4",
        "env": {
          "REPLICA_OF": "PRIMARY_ADDRESS",
          "REPLICA_PASSWORD": "SECRET_REPLICA_PASSWORD"
        },
        "endpoints": [
          { "type": "anycast", "ports": [{ "public": 5432, "container": 5432 }] }
        ],
        "volumes": [{ "name": "postgres-data", "mount": "/var/lib/postgresql", "size": 1 }]
      }
    }
  }
}
```

Change these values before you deploy:

- **`PRIMARY_ADDRESS`:** the address from step 1.
- **`regions` and `size`:** your region, and at least the volume size of the primary.
- **`POSTGRES_USER`:** if the primary has its own value, add the same value to `env`. Without it, the replica does not start (`MP521`).
- **`POSTGRES_CONFIG`:** if the primary has a value, add the same value to `env`. With a smaller value, for example of `max_connections`, the replica does not start (`MP529`).
- **`ALLOWED_IPS`:** the replica has its own list. **By default, any IPv4 client with valid credentials can connect.** Add a list to [restrict the clients](firewall-allowed-ips.md#restrict-the-access).

Do not add a public port 80 or a certificate. The replica then makes its own self-signed certificate.
Keep `scaling` at 1. Set no S3 settings, no restore setting and no approval. The image refuses a replica with backups on (`MP508`), or with a restore setting or an approval (`MP509`).
`POSTGRES_PASSWORD` and `POSTGRES_DB` have no effect (`MP512`). Users, passwords and databases come from the primary.

**`.env` needs a value for each `SECRET_` name in `bunny.jsonc`.** If one is missing, the CLI sends the name as the value.
Run this check. It must show nothing. **Do not deploy after a line with `WRONG`:**

```sh
cd ~/my-db-replica &&
for n in $(grep -oE '"SECRET_[A-Z0-9_]+' bunny.jsonc | tr -d '"'); do grep -qE "^$n=[A-Za-z0-9:/@._+=-]+$" .env || echo "WRONG: $n"; done
```

**This command creates the app, and it costs money:**

```sh
cd ~/my-db-replica && bunny apps deploy --container db
```

If the primary has its own `ALLOWED_IPS`, [permit the address of the replica](#permit-the-address-of-the-replica) now.

### 4. Wait for the copy

Read the [log](log-codes.md#read-the-log) of the replica. Do not stop the container during the copy.

| Code | Meaning |
|---|---|
| `MP513` | The replica waits for the primary. The log gives the [reason](log-codes.md#connection-to-the-primary). |
| `MP515`, `MP516`, `MP517` | The copy starts, continues, and is complete. |
| `MP520` | The replica is ready. |

For a different code, do the step in its row of the [log codes](log-codes.md#replication).

Then run this command in the folder of each app:

```sh
bunny apps console --container db -- magic-postgres status
```

The primary must show `Replica  connected`. The replica must show `Role  read-only replica` and `Primary  connected`.

Delete `.env` and `changed.env` in the folder of the replica. The password stays in your password manager.

### 5. Create a role for the readers

**Give readers a role without administrator rights.** An administrator can [end the standby mode](#limits) of the replica.

Make one password for this role with `openssl rand -hex 24`, and put it into your password manager. All readers use this password.

Create a new role on the primary. Replace `DATABASE` with the database that the readers use, for example `postgres`.
With your own `POSTGRES_USER`, use this name after `-U`.

```sh
cd ~/my-db && bunny apps console --container db
psql -U postgres -d DATABASE
```

**Use a role name that does not exist yet.** This example uses `reader`. Enter one line at a time:

```sql
begin;
create role reader login;
grant select on all tables in schema public to reader;
\password reader
commit;
```

`\password` asks for the password two times. Enter the one from your password manager.

**If `create role` shows an error, enter `rollback;` and start again with a different name.** The transaction then changes no role.
The last line must show `COMMIT`. The answer `ROLLBACK` means that nothing changed.

The replica receives the role and its password. The `grant` command permits reads of the tables that exist now. Repeat it for new tables.

### 6. Connect the readers

Connect through the endpoint of the replica. Check its certificate from the first login on:

1. Find `MP605` in the [log](log-codes.md#read-the-log) of this replica app. The certificate is below it.
2. Save it as `server.crt` on the client, from `-----BEGIN CERTIFICATE-----` to `-----END CERTIFICATE-----`. Remove `[magic] - ` from the start of each line.
3. Find the address of the same app. Run `cd ~/my-db-replica && bunny apps endpoints list`.
4. Connect to the same `DATABASE` as in step 5:

   ```sh
   psql "host=REPLICA_ADDRESS user=reader dbname=DATABASE sslmode=verify-ca sslrootcert=server.crt"
   ```

**Do not use `sslmode=require` instead.** It encrypts the connection, but does not check the server.

Read one of your tables, for example with `select count(*) from TABLE;`.
A write on the replica fails with `cannot execute … in a read-only transaction`.

## Permit the address of the replica

Do this only if the primary has its own `ALLOWED_IPS`. The list also restricts the replication login. First do [setup step 2](#2-set-the-password-on-the-primary).

1. Find `MP513` in the log of the new replica, with the reason `The primary permits no replication login from this address.`
   For a different reason, see [Connection to the primary](log-codes.md#connection-to-the-primary).
   If the copy starts instead (`MP515`), the list already permits the address. Then change nothing.
2. In the folder of the new replica, ask the primary for the address that it sees.
   Replace `PRIMARY_ADDRESS`. If `REPLICA_OF` has a port, add `port=PORT` after the address.

   ```sh
   bunny apps console --container db -- bash -c 'psql -Xw "host=PRIMARY_ADDRESS user=magic_postgres_replica replication=true sslmode=require connect_timeout=10" -c IDENTIFY_SYSTEM 2>&1 || test $? = 2'
   ```

   PostgreSQL refuses the login. The address is after `from host` in the error:

   ```
   no pg_hba.conf entry for replication connection from host "203.0.113.20", user "magic_postgres_replica", SSL encryption
   ```

3. Add this address to the list of the primary. **The command replaces the complete list, so keep all other entries.** It starts the primary again:

   ```sh
   cd ~/my-db && bunny apps env set ALLOWED_IPS '203.0.113.7,203.0.113.20' --container db
   ```

   Write the same list into `bunny.jsonc` of the primary.
4. Wait for `MP515` in the log of the replica. The copy starts without a restart of the replica.

**The address is a second barrier, and not an identity.** A different app can have the same address, and a new replica app can have a different one.
TLS and the password stay necessary for each connection.

## Read the status

`magic-postgres status` shows `not known` for a value without proof.

**On the primary:**

| Line | Meaning |
|---|---|
| `Replica` | `connected` or `not connected`. After 45 seconds without a confirmation, it shows `not connected`. |
| `Replica lag` | The bytes that the replica did not confirm yet, or `current` |
| `Last confirmation` | When the replica last answered |
| `Retained WAL` | The bytes of the write-ahead log (WAL) that the primary keeps for the replica |
| `WAL limit` | The upper limit for `Retained WAL`. It is the slot limit plus `max_wal_size`. |

**On the replica:**

| Line | Meaning |
|---|---|
| `Role` | `read-only replica` |
| `Primary` | `connected`, `not connected`, or a request for a new copy |
| `Replica lag` | The bytes up to the last position that the primary reported, or `current` |
| `Last replayed change` | When the primary made the last change that the replica has |
| `Protection` | A replica makes no backups. See the status of the primary. |

**`Last replayed change` is not the lag.** If nobody writes to the primary, this time gets old, and the replica stays `current`.

**The lag is no promise.** The primary confirms a write before the replica has it. If you lose the primary, the replica can miss confirmed writes.
Also, a query on the replica can give older data than the primary.

With `WEBHOOK_URL`, an app sends alerts. The [events](webhook.md#events) about replication start with `replica_`. Other events can come too, for example `start_refused`.

## Recovery

After a short cut or a restart, no step is necessary. The replica connects again and continues with its copy, if the primary still has the WAL.
After more than 1 minute without a connection, the replica shows `MP526` with the reason.
If the primary does not answer at the start of the replica, the replica starts with old data (`MP524`).

**A replica volume never becomes a standalone database,** also if you remove `REPLICA_OF`. For a writable copy, [restore from the backups](restore.md#a-copy-restore_from).

## Update and roll back

**Update the replica first, and then the primary.** Both must run the same major version of PostgreSQL. No test covers an update between two image versions with a replica.

**Before you change an image to `19.0-v3`, do the steps of [Before you go back to 19.0-v3](../CHANGELOG.md#before-you-go-back-to-190-v3).**

## Turn replication off

1. If the readers still need the database, move them to the address of the primary, with the [certificate of the primary](lets-encrypt-certificates.md#verify-the-server). Prove a read there.
   If the primary has its own `ALLOWED_IPS`, first add the addresses of the readers. Keep all other entries.
2. Remove `REPLICA_PASSWORD` from the primary. **This starts the primary again,** and its clients must reconnect:

   ```sh
   cd ~/my-db && bunny apps env remove REPLICA_PASSWORD --container db
   ```

3. Wait for a new `MP201` in the log of the primary. Then check its status:

   ```sh
   cd ~/my-db && bunny apps console --container db -- magic-postgres status
   ```

   The line `Replica` must be absent. The primary then permits no replication login, and keeps no WAL for a replica.
4. [Delete the replica app](#delete-a-replica-app).
   If you added its address to the list of the primary, remove it only if no other client uses it.

### Delete a replica app

**Always give the ID of the replica app.** Without `--id`, the CLI uses the app of the current folder. This can be the primary.

1. Find the ID of the replica app in the list:

   ```sh
   bunny apps list
   ```

2. Replace `REPLICA_APP_ID` with this ID. The command must show the name of the replica, and not of the primary:

   ```sh
   bunny apps show --id REPLICA_APP_ID
   ```

3. **This command deletes the app and all its containers.** Use the same ID. The CLI asks before it does this:

   ```sh
   bunny apps delete --id REPLICA_APP_ID
   ```

## Limits

- **This guide has steps for one way only.** See [Not tested](#not-tested).
- **An administrator can end the standby mode with `pg_promote()`.** PostgreSQL 19 cannot prevent this. The image then stops PostgreSQL (`MP522`) and refuses the volume at each later start (`MP511`).
  A client can write a few rows before the stop. **These rows are lost.** The primary is not affected.
- **The WAL limit is short on a small volume.** For volumes of 1, 10 and 100 GB, the slot limit is about 128 MB, 512 MB and 2 GB.
  At the full write speed of 10 MB/s, 128 MB last about 13 seconds. We calculated this time and did not measure it. A longer cut can then need a new copy.
- **No setting changes the WAL limit.** The image replaces your own value of `max_slot_wal_keep_size`.
- **PostgreSQL can cancel a long query on the replica** if it conflicts with a change from the primary. Run the query again.
- **Some types of your own certificate on the primary permit no replication login.** The primary then shows `MP504`. Use an RSA or ECDSA certificate.
- **A replica makes no backups and runs no `pg_cron` jobs.** `magic-postgres backup now` fails there. Keep the [backups](backups.md) of the primary on.
- **Each primary has one replica at most.** A replica cannot have its own replica. Scaling an app does not create one.
- **Not available:** promotion, switchover, manual or automatic failover, and synchronous replication.

All messages are in the [log codes](log-codes.md#replication), from `MP501` to `MP531`.
