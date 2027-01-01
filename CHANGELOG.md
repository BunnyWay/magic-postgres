# Changelog

Each release has the differences that you can see, and what to do before an update. See [Change something later](docs/magic-containers.md#change-something-later) for the steps of an update.

## 19.0-v4

See [its README](https://github.com/BunnyWay/magic-postgres/blob/a68cec09c6892d8fa0e841ce5183df1b10d02e89/README.md).

### Before you update from 19.0-v3

**If you changed `BACKUP_NAME` after a restore on `19.0-v2`, keep the volume and `BACKUP_NAME`.**
Read the `[magic]` lines of the first start after the update:

- With `MP326`, the image repaired the backup location. No step is necessary.
- With `MP327`, do [the step for the cause](docs/backups.md#new-backup-location-after-a-restore).
  **Keep the volume until a later start shows no `MP327`, and then `MP308`.**
  With `MP325`, do not change only `BACKUP_NAME`: the new backups are then not encrypted.

If you already set another new `BACKUP_NAME` on `19.0-v3`, no step is necessary.

### Update order with a read-only replica

`19.0-v3` has no replicas, so this order is for updates from `19.0-v4` to a later image.
Update the replica first, and then the primary. Both must run the same major version of PostgreSQL.
No test covers this order yet.

### Before you go back to 19.0-v3

If you never set `REPLICA_PASSWORD` or `REPLICA_OF`, also with `_FILE`, no step is necessary for replication.

**Turn replication off before you change the image of the primary.** If not, a role with replication rights stays, and `19.0-v3` can lose the WAL limit.
Without this limit, a replication slot that nobody reads can fill the volume. A value of `-1` for `max_slot_wal_keep_size` removes the limit in these two cases:

- The command of the container has the value, for example `-c max_slot_wal_keep_size=-1`.
- An administrator sets the value with `ALTER SYSTEM` after the last start of `19.0-v4`.

Steps 1 and 2 prevent this, because they remove the slot. Do these steps in this order:

1. **Turn replication off.** Remove `REPLICA_PASSWORD` and `REPLICA_PASSWORD_FILE` from the primary, and keep the `19.0-v4` image.
   The replica then gets no more changes.
2. **Start `19.0-v4` one time on the primary.** Wait for `MP201` in the log, and then run `magic-postgres status`.
   If the output has the line `Replica`, replication is still on. Do step 1 again.
   Without this line, the replication role, its slot and the saved WAL limit are gone from the volume.
3. **Change the image of the primary to `19.0-v3`.**
4. **Do not change the image of the replica.** Move its readers to the primary, and then delete the replica app.

**Without steps 1 and 2, the role, the slot and the saved WAL limit stay on the volume of the primary:**

- **The role `magic_postgres_replica` keeps its `REPLICATION` right.** `19.0-v3` refuses the replication login.
  But the role can open an ordinary database session with the replication password, from each address that can connect.
  It cannot select from your tables without a grant, but it can create, read and drop replication slots, also those of other clients.
  With `wal_level=logical`, it can read each new change of your tables through such a slot.
- **The saved limit applies on `19.0-v3`, but not in the two cases above.** A value in `POSTGRES_CONFIG` does not replace it.
  With the limit, PostgreSQL discards WAL that the replica needs.

**`19.0-v3` refuses the volume of a replica with `MP204`, and does not change it.**
Do not set `PGDATA` to the folder in this message. `19.0-v3` then refuses with `MP205`, or with `MP213` for the folder `data` in it.

Local Docker tests cover the update from `19.0-v3`, steps 1 to 3 and each refusal. No test on Magic Containers covers them.

### Changes

- **Timeline history of the backups.** At each start, the image checks the active backup location for missing timeline history files.
  It copies a missing file from the volume if this is safe and a restore then accepts the location. It then shows `MP326`. It never replaces a history file in S3.
  If a repair is not safe, each start shows `MP327` with the cause and the step. The causes are a conflict, no source, or the upload.
  `magic-postgres status` then shows `AT RISK`. Only local tests cover this change.
- **Replication login on the primary.** `REPLICA_PASSWORD` permits physical replication over TLS from addresses in `ALLOWED_IPS` when external access is open.
  This password gives read access to all data. Use a separate random password of at least 16 characters for each primary.
  The image limits the write-ahead log (WAL) that replication slots retain. Local Docker tests cover the login and the limit.
  Before a rollback, do [these steps](#before-you-go-back-to-190-v3).
- **Replica status on the primary.** With `REPLICA_PASSWORD`, `magic-postgres status` shows `Replica`, `Replica lag`, `Last confirmation`, `Retained WAL` and `WAL limit`.
  Lag counts bytes since the last replay that the replica confirms. A connected replica with zero lag shows `current`.
  The command shows `not known` for a missing value.
  After 45 seconds without a new confirmation, the primary shows `not connected`.
  PostgreSQL checks the slot limit at a checkpoint. The command shows the slot limit plus `max_wal_size`.
  The primary drops the slot if it loses WAL at the limit (`MP506`) or uses too much space (`MP507`).
  The primary sends a webhook event for each warning. The replica needs [a new copy](docs/read-only-replica.md#make-a-new-copy) on an empty volume.
  Local Docker tests cover these changes with a replication client.
- **Read-only replica from an empty volume.** With `REPLICA_OF` and `REPLICA_PASSWORD`, an app copies the database of a primary and follows it.
  See [Add a read-only replica](docs/read-only-replica.md) for the steps and limits. No test covers a primary with tablespaces.
  `REPLICA_OF` is the address of the primary, with an optional port. The connection needs TLS and proves the primary with the password.
  A replica accepts reads. Writes fail while PostgreSQL is in standby mode. A replica runs no `pg_cron` job and makes no backup.
  **Give readers a user without administrator rights.** An administrator can end standby mode with `pg_promote()`.
  The image stops PostgreSQL on the replica when it detects promotion. It reports `MP522` and sends the webhook event `replica_stopped`.
  A client can write a few rows before the stop. You lose these rows. Promotion does not affect the primary.
  Each later start refuses the volume with `MP511`. Create [a new replica app](docs/read-only-replica.md#make-a-new-copy) with an empty volume.
  Users, passwords and databases come from the primary. If the primary has its own `POSTGRES_USER`, set the same value on the replica.
  `POSTGRES_PASSWORD` and `POSTGRES_DB` have no effect on a replica (`MP512`).
  The image refuses `REPLICA_OF` with backups, a restore setting, or a volume with a different database. See `MP508` to `MP531` in the [log codes](docs/log-codes.md).
  If [the container stops during the copy](docs/read-only-replica.md#the-copy-stops-or-does-not-start), no database starts from the incomplete files. The next start deletes only these files and copies again.
  It refuses the volume if a database is in a different folder (`MP204`), or a second volume is in the folder of the copy (`MP207`).
  With `REPLICA_OF`, the image also refuses a symbolic link in the path from `/var/lib/postgresql` to the replica (`MP531`).
  Use an empty volume at `/var/lib/postgresql` without the link.
  `19.0-v3` refuses a volume with an incomplete copy. If the volume is too small, `MP530` shows its size.
  The log gives the reason when the copy cannot start (`MP513`). After a correction, the replica tries again.
  [A new copy](docs/read-only-replica.md#make-a-new-copy) cannot replace a connected replica (`MP514`). It can replace a disconnected one.
  If another replica uses its slot, the old replica warns (`MP523`) and stays in standby mode.
  At startup, a replica refuses a different database (`MP525`), even with the same password.
  If the primary does not answer, the replica starts with its existing copy (`MP524`). Its data can be old.
  Failover is not a part of this release. [Tests on Magic Containers](docs/test-results.md#tested-on-magic-containers) cover the copy, the address rule, short disconnections, restarts and the WAL limit.
- **Status and recovery of a replica.** On a replica, `magic-postgres status` shows `Primary`, `Replica lag` and `Last replayed change`.
  `Replica lag` counts bytes to the last position that the primary reported. It is `not known` while the primary does not answer.
  `Last replayed change` is no lag: on an idle primary it gets old, and the replica stays `current`.
  After a network cut or a restart, the replica connects again and continues without a new copy.
  If the replica has no connection for more than 1 minute, it shows `MP526` with the reason.
  If the primary has no WAL for the replica, or came back from a backup, the replica shows `MP527`.
  It then stays readable with old data, and never applies changes again. For [a new copy](docs/read-only-replica.md#make-a-new-copy), start a new replica app with an empty volume.
  If the primary has a larger value of a setting such as `max_connections`, the replica names the setting (`MP528` or `MP529`).
  `MP524` and `MP526` to `MP529` are also webhook events. Only local Docker tests cover these events.
- **Restore with a linked `pg_wal`.** The image restores a backup of a database whose `pg_wal` is a link. The official image can create this link.
  After the restore, `pg_wal` is a normal directory in the database directory, and the log shows `MP421`.
  If the write-ahead log had its own volume, it is then on the database volume. Local tests confirm this.
- **`19.0-v2` and `19.0-v3` refuse such a restore**, also after a rollback. For the restore, use `19.0-v4`.
- **Other links in the database directory:** the image still refuses to restore the backup with `MP408`. The log now names the links.

## 19.0-v3

See [its README](https://github.com/BunnyWay/magic-postgres/blob/67ba0a7b76c91f44af98f30e6071f6010b98498e/README.md).

### Before you update from 19.0-v2

**Look at the value of `BACKUP_PASSPHRASE`.** If it is the name of a secret, for example `SECRET_BACKUP_PASSPHRASE`, `19.0-v2` encrypted the backups with this name.

- **Do not change it before the update.** With a different value, the image refuses with `MP304`. The new image continues these backups, and shows `MP325`.
- After the update, do [these steps](docs/backups.md#encrypt-the-backups-of-an-existing-database) to get a real passphrase.

**If you changed `BACKUP_NAME` after a restore on `19.0-v2`, keep the volume.**
The new location lacks the timeline history file. The image gives no warning and refuses to restore from it.
After the update, [set another new `BACKUP_NAME`](docs/backups.md#new-backup-location-after-a-restore) and wait for `MP308`.

**Check [TLS inside the app](docs/firewall-allowed-ips.md#clients-without-tls).** With the default `ALLOWED_IPS`, public port 5432 requires TLS.
Without that port, PostgreSQL disables TLS. Tests confirm both configurations on each version.
Without the port, the client used no TLS before the update, after the update or after rollback.

Automatic certificates stay on by default. To turn them off, [check your clients first](docs/lets-encrypt-certificates.md#turn-off-automatic-certificates).
Clients with `sslmode=verify-full` need a trusted certificate for the public address or domain.

### Changes

- **Port 80 for your web app.** Set `TLS_AUTO_CERTIFICATE=off` to stop automatic certificate requests and renewals.
  PostgreSQL uses your certificate or a self-signed one. The automatic certificate stays on the volume.
  External connections still require TLS. NGINX kept port 80 through restarts on Magic Containers.
- **Standard PostgreSQL terms** in the guides and the `MP` messages, for example "WAL segment" and "collation".
  Some detail lines in the log still say `change file` and `sort order`.
  The `message` field of webhook events has the new texts. The codes, event names and facts stay the same.
- **Backup encryption:** the image never encrypts new backups with the name of a secret. Without a real passphrase, they are not encrypted, and each start shows `MP324`. See [Encryption](docs/backups.md#encryption).
- **`19.0-v2` cannot read such new backups while the setting has the name.** Before you go back to it, remove `BACKUP_PASSPHRASE`.
- **Status:** `magic-postgres status` has the line `Encryption`.
- **New `BACKUP_NAME` after a restore.** The image copies timeline history files to the new backup location.

## 19.0-v2

See [its README](https://github.com/BunnyWay/magic-postgres/blob/f166a9fb0cebf3ea51814597f38dde7fbf6c2f47/README.md).

### Before you update from 19.0-v1

Do these steps in this order. A change of the volume, of a setting, or of the image starts a new container.

1. **Check the volume before you change anything.** With `MP206` in the log, the database is only in the container, and each new container deletes it. You need a complete copy first: read [the rules](docs/magic-containers.md#copy-a-database-without-a-volume-mp206). The path of [the volume](docs/magic-containers.md#the-volume) must be `/var/lib/postgresql`. With a volume in a different folder, `19.0-v1` can start without it, and `MP206` does not name the folder.
2. **An app with the public port 5432 and without `ALLOWED_IPS` opens.** In `19.0-v1`, it was closed. After the update, everybody with the password can connect. Before the update, do one of these:
   - **Set [your list](docs/firewall-allowed-ips.md#restrict-the-access).** The containers of the app then need TLS: add `sslmode=require` to their connection string. Only the new image shows the instructions for the list with `MP605`, so read them after the update.
   - **Remove the port.** The database then has no TLS after the next new container. Change [each client that requires it](docs/firewall-allowed-ips.md#clients-without-tls). The log of `19.0-v1` can show `sslmode=require` also for a closed app.

   If you want the open app, its containers need `sslmode=require` too.
3. **An app with `ALLOWED_IPS=0.0.0.0/0` and without the public port 5432 closes.** In `19.0-v1`, everybody with TLS and the password could connect, for example at a different public port. To keep this, set `0.0.0.0/1, 128.0.0.0/1` before the update. If the app can close, its database has no TLS after the update. Then change [each client that requires it](docs/firewall-allowed-ips.md#clients-without-tls).
4. **A password such as `SECRET_POSTGRES_PASSWORD` stops the start,** with [`MP105`](docs/log-codes.md#settings). It is the name of a secret, and not its value. `19.0-v1` uses this name as the password, so everybody can know it. Send a real one.

### Changes

- **Access:** `ALLOWED_IPS` has the default `0.0.0.0/0`. With the public port 5432, everybody can connect with TLS and the password. Your list still restricts it. See [Who can connect](docs/firewall-allowed-ips.md#who-can-connect).
- **`0.0.0.0/0` without the public port 5432 opens nothing,** also if you write it. Before, it permitted everybody. See [Limits](docs/firewall-allowed-ips.md#limits).
- **Your own certificate** works without `ALLOWED_IPS` if the app has the public port 5432. Before, it had no effect without `ALLOWED_IPS`, with `MP609`.
- **Volume in a wrong folder:** on Magic Containers, the image refuses a new database with `MP207`, and names the folder. If it is not sure, it starts with `MP206`, and names the folder too.
- **Password:** the image refuses the name of a secret as `POSTGRES_PASSWORD`.
- **Log and webhook:** `MP605` now says if everybody can connect, or only your list. The event `outside_closed` also comes without `ALLOWED_IPS`, if the app has the public port 5432.

## 19.0-v1

The first release, with PostgreSQL 19.0. See [its README](https://github.com/BunnyWay/magic-postgres/blob/428cc99363f4b3a62cda588bc2052958f7fa480b/README.md).

The quick start of this README copies the newest files, so use `git clone https://github.com/BunnyWay/magic-postgres && git -C magic-postgres checkout 428cc99363f4b3a62cda588bc2052958f7fa480b` for the files of this release.
