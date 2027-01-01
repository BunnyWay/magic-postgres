# Add a read-only replica

Run read-only queries on a second app that receives the changes of your database.
The primary is the app with your database. It stays the only database that accepts writes.
The replica has its own volume. PostgreSQL sends the changes over TLS, and the primary does not wait for the replica.

[Tests on Magic Containers](test-results.md#tested-on-magic-containers) cover the setup, the address rule, short disconnections, restarts and a new copy.
Only local tests cover the other cases. See the [test results](test-results.md#updates-and-availability).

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
- **One replica.** Does the primary already have a replica? Then do not use the setup, because step 2 changes its password. Make [a new copy](#make-a-new-copy).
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

Put the password from `.env` into your password manager now. You need it again for [a new copy](#make-a-new-copy).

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

For a different code, see [The copy stops or does not start](#the-copy-stops-or-does-not-start) and the [log codes](log-codes.md#replication).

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

1. After `MP520`, save the certificate of this replica app. Run this command on the computer with the Bunny CLI:

   ```sh
   cd ~/my-db-replica && bunny apps console --container db -- openssl x509 -in /run/magic-postgres/tls/server.pem > ~/server.crt
   ```

   **Do not copy the certificate from the log.** The dashboard can show its lines in a wrong order.
   If the file is empty, wait until the app runs, and then repeat the command.
2. Copy `~/server.crt` to the home folder of each client. The file has no private key.
3. Find the address of the same app. Run `cd ~/my-db-replica && bunny apps endpoints list`.
4. Connect to the same `DATABASE` as in step 5:

   ```sh
   psql "host=REPLICA_ADDRESS user=reader dbname=DATABASE sslmode=verify-ca sslrootcert=$HOME/server.crt"
   ```

**Do not use `sslmode=require` instead.** It encrypts the connection, but does not check the server.

Read one of your tables, for example with `select count(*) from TABLE;`.
A write on the replica fails with `cannot execute … in a read-only transaction`.

## Permit the address of the replica

Do this only if the primary has its own `ALLOWED_IPS`. The list also restricts the replication login.

**The primary must already have the replication password.** In the first setup, do [step 2](#2-set-the-password-on-the-primary) before this section.
For [a new copy](#make-a-new-copy), do not do step 2: the primary keeps its password.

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

3. Add this address to the list of the primary. **The command replaces the complete list, so keep all other entries,** also the address of an old replica.
   **It starts the primary again,** and its clients must reconnect. Do it only after the [volume check](#check-the-volume-of-the-primary):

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
| `Primary` | `connected`, `not connected`, or a request for [a new copy](#make-a-new-copy) |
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

After an approved [restore](restore.md) of the primary, the replica follows only a history that it can prove. If it cannot, it asks for a new copy (`MP527`).
The steps after such a restore are [not tested](#not-tested).

**A replica volume never becomes a standalone database,** also if you remove `REPLICA_OF`. For a writable copy, [restore from the backups](restore.md#a-copy-restore_from).

### The copy stops or does not start

**A stop during the copy** (`MP519`) needs no step on the volume. No database starts from the incomplete files.
The next start waits for the primary. Then it copies again from zero (`MP515`). It deletes only the rest of its own copy, and no other files.
After a crash, the primary can keep the old connection for some time. The replica waits up to 90 seconds, and then refuses with `MP514`.
Start it again when the status of the primary shows `Replica  not connected`.

**If the volume is too small,** the replica shows `MP530` with the size of the volume. The primary does not lose data.
This app has no database and no readers. Make [a new copy](#make-a-new-copy) on a volume of the same size as on the primary, or a larger one.

**If the copy fails for a different reason,** the replica shows `MP518` with the reason. The primary does not lose data.
Correct the problem, and start the container again. The copy starts from zero.

**If the image cannot prove what is on the volume, it refuses to start.** It changes nothing on the volume:

| Code | Reason | What to do |
|---|---|---|
| `MP511` with `REPLICA_OF` | The volume has a database that is not this replica, or the rest of a restore. A replica after `pg_promote()` has this code too. | Keep the volume. To use its own database, do the steps below this table. For a replica, make [a new copy](#make-a-new-copy). |
| `MP204` with `REPLICA_OF` | The volume has a database in a different folder. | The same as in the row above. For a replica, do not change `PGDATA`. |
| `MP511` without `REPLICA_OF` | The volume has a replica. **The removal of `REPLICA_OF` is not a promotion.** | Set `REPLICA_OF` again. |
| `MP525` | The primary in `REPLICA_OF` is a different database. | Correct `REPLICA_OF`. |
| `MP531` | A symbolic link or a file is in the path from `/var/lib/postgresql` to the replica. The log names it. The image does not follow the link. | Keep the volume and the files behind the link. Make [a new copy](#make-a-new-copy) on a volume without a link. |

**With `MP204`, `MP511` or `MP531`, the volume can have the only copy of other data.** Do not delete the app or its volume before you are sure that you do not need this data.

**Must an app with `MP511` or `MP204` keep its own database?** Then remove both replica settings, and `REPLICA_PASSWORD` first.
**Never remove only `REPLICA_OF`.** The app then starts as a primary, and the password that you set for a different primary gives read access to all its data.

1. Find the ID of this app with `bunny apps list`. Replace `APP_ID` with it, and remove the password:

   ```sh
   bunny apps env remove REPLICA_PASSWORD --id APP_ID --container db
   ```

2. Wait for `MP510` in the log of this app. The database does not start yet, and the volume does not change.
3. Remove the address of the primary:

   ```sh
   bunny apps env remove REPLICA_OF --id APP_ID --container db
   ```

Remove both settings from `bunny.jsonc` of this app too. With `MP204`, then do the step for this code in the [log codes](log-codes.md#start-and-stop).

### Make a new copy

Use this procedure if a replica asks for a new copy (`MP527`), or if a first setup failed and its app cannot continue, for example with `MP530`.
After an approved restore of the primary, these steps are [not tested](#not-tested).

The primary keeps WAL for a disconnected replica only up to a limit, so that its volume does not fill.
After that, the primary shows `MP506` or `MP507`. The old replica stays readable with old data, but never receives changes again.

The new copy goes to a new app with an empty volume. The primary keeps its password.
**Do not do setup steps 1 and 2 again,** and send no password to the primary.
This procedure uses `~/my-db-replica` for the folder of the old app, and `~/my-db-replica-2` for the new one.
**Use the new folder in each command for the new app. In the old folder, a command changes the old app.**

1. **Did the last start of the old app end with `MP530`?** Then [delete this app](#delete-a-replica-app) now. It has no database, and its next copy can take the connection of the new app.
   Keep its folder. Do not delete an app that still has readers.
2. Check the status of the primary:

   ```sh
   cd ~/my-db && bunny apps console --container db -- magic-postgres status
   ```

   - **`Replica  not connected`:** continue. After the deletion of an app, this can take a minute.
   - **`Replica  connected`:** stop. A new copy cannot replace a connected replica (`MP514`).
   - **No line `Replica`:** stop. The primary has no replication password, so this procedure cannot work.
     If your first setup did not reach [step 2](#2-set-the-password-on-the-primary), go back to the setup and finish that step first.
3. Make the new folder. The commands wait for the password and do not show it.
   Paste the replication password of the old replica from your password manager, and press Enter. Paste only the password, without a name before it:

   ```sh
   mkdir -m 700 ~/my-db-replica-2 && cd ~/my-db-replica-2 &&
   mkdir .bunny && echo '{}' > .bunny/app.json &&
   (umask 077 && IFS= read -rs p && printf 'SECRET_REPLICA_PASSWORD=%s\n' "$p" > .env)
   ```

   If the folder exists, the commands stop. Then use a different name for the new folder in all steps.
   If you do not have the password, stop. A later change of it is [not tested](#not-tested).
4. Copy only `bunny.jsonc` of the old app. **Never copy the folder `.bunny`,** because it has the ID of the old app:

   ```sh
   cp ~/my-db-replica/bunny.jsonc ~/my-db-replica-2/
   ```

5. Do [setup step 3](#3-deploy-the-replica) with this file, and not with the block of that step:
   - Change `name` to a new name, for example `my-db-replica-2`.
   - Check each value in the list of that step. `size` must be at least the volume size of the primary.
     Include the settings that you changed after the first deploy, for example `ALLOWED_IPS`.
   - **Write a value into the new `.env` for each `SECRET_` name in `bunny.jsonc`.** Then run the check. It must show nothing:

     ```sh
     cd ~/my-db-replica-2 &&
     for n in $(grep -oE '"SECRET_[A-Z0-9_]+' bunny.jsonc | tr -d '"'); do grep -qE "^$n=[A-Za-z0-9:/@._+=-]+$" .env || echo "WRONG: $n"; done
     ```

   - Deploy. **This command creates the new app, and it costs money:**

     ```sh
     cd ~/my-db-replica-2 && bunny apps deploy --container db
     ```

   - If the primary has its own `ALLOWED_IPS`, [permit the address of the new app](#permit-the-address-of-the-replica).
     **This starts the primary again.** Keep the old address in the list. Change only `ALLOWED_IPS`.
6. Do [setup step 4](#4-wait-for-the-copy). Run the status command in `~/my-db-replica-2` and in `~/my-db`.
   After a successful check, delete `.env` in the new folder. Also delete `.env` and `changed.env` in the old folder, if they exist.
7. Does the role of the readers exist? After a complete setup, it does: keep it and its password. The new app receives both from the primary.
   If the first setup failed before [setup step 5](#5-create-a-role-for-the-readers), do that step now on the primary.
8. Do [setup step 6](#6-connect-the-readers) for the new app. It has a new address and a new certificate:
   - Save the certificate of the **new** app as `~/my-db-replica-2.crt`, and copy this file to each client.
     Do not replace `~/server.crt`, because the old readers can still use it.

     ```sh
     cd ~/my-db-replica-2 && bunny apps console --container db -- openssl x509 -in /run/magic-postgres/tls/server.pem > ~/my-db-replica-2.crt
     ```

   - Find the new address:

     ```sh
     cd ~/my-db-replica-2 && bunny apps endpoints list
     ```

   - On the client, prove one read of a table through the new endpoint. Use the name of your role, database and table:

     ```sh
     psql "host=NEW_REPLICA_ADDRESS user=reader dbname=DATABASE sslmode=verify-ca sslrootcert=$HOME/my-db-replica-2.crt" -c 'select count(*) from TABLE'
     ```

9. Move all readers to the new address with the new certificate.
10. **Only after the read in step 8 and the move of all readers, [delete the old app](#delete-a-replica-app),** if it still exists.
    The list then has two replica apps. Use the ID of the old one, for example with the name `my-db-replica`.
    With `MP204`, `MP511` or `MP531` in its log, first read the [warning about other data](#the-copy-stops-or-does-not-start).

## Update and roll back

**Update the replica first, and then the primary.** Both must run the same major version of PostgreSQL. No test covers an update between two image versions with a replica.

### Roll back to 19.0-v3

**First do the [volume check](#check-the-volume-of-the-primary).** Each step on the primary starts it again in a new container.
With `MP206`, the database is only in the container, and this deletes it.

**Turn replication off before you change the image of a primary with `REPLICA_PASSWORD` or `REPLICA_PASSWORD_FILE` to `19.0-v3`.**
Do the steps of [Before you go back to 19.0-v3](../CHANGELOG.md#before-you-go-back-to-190-v3) in their order. The change of the image is step 3 there.

Without the first two steps, WAL can fill the volume of the primary. Your own value of `-1` for `max_slot_wal_keep_size` then removes the WAL limit on `19.0-v3`.
This applies to a value in the command of the container, or from a later `ALTER SYSTEM`. Do not set `max_slot_wal_keep_size` yourself.

**Never change the image of a replica app to `19.0-v3`.** It refuses the volume of a replica with `MP204`, and does not change it.
Move the readers to the primary, and then [delete the replica app](#delete-a-replica-app). This is step 4 of the changelog.

The [rollback steps of the deployment guide](magic-containers.md#the-image) are only for a primary and for a database without a replica.

## Turn replication off

**First do the [volume check](#check-the-volume-of-the-primary).** Steps 1 and 2 can start the primary again in a new container. Without a volume, this deletes the database.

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

2. Replace `REPLICA_APP_ID` with this ID. The command must show the name of the replica app that you want to delete, and not of the primary or of a different replica:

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
  A client can write a few rows before the stop. **These rows are lost.** The primary is not affected. Make [a new copy](#make-a-new-copy).
- **The WAL limit is short on a small volume.** For volumes of 1, 10 and 100 GB, the slot limit is about 128 MB, 512 MB and 2 GB.
  At the full write speed of 10 MB/s, 128 MB last about 13 seconds. We calculated this time and did not measure it. A longer cut can then need [a new copy](#make-a-new-copy).
- **No setting changes the WAL limit.** The image replaces your own value of `max_slot_wal_keep_size`.
- **PostgreSQL can cancel a long query on the replica** if it conflicts with a change from the primary. Run the query again.
- **Some types of your own certificate on the primary permit no replication login.** The primary then shows `MP504`. Use an RSA or ECDSA certificate.
- **A replica makes no backups and runs no `pg_cron` jobs.** `magic-postgres backup now` fails there. Keep the [backups](backups.md) of the primary on.
- **Each primary has one replica at most.** A replica cannot have its own replica. Scaling an app does not create one.
- **Not available:** promotion, switchover, manual or automatic failover, and synchronous replication.

All messages are in the [log codes](log-codes.md#replication), from `MP501` to `MP531`.
