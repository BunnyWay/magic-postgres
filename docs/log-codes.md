# Log codes

Look up the `MP` code in the application log to find its severity, meaning, and next action.
If the database fails to start, read the log before deleting any files.

If the log contains no `[magic]` entry, open the **System** tab. If the image pull fails, check `image` and `registry` in [the app configuration](magic-containers.md#the-values).

## Read the log

Each line of the image starts with `[magic]`. All other lines come from Postgres.

**On Magic Containers:** open your app in the dashboard, then **Logging**, **Logs**, **Application**. See [Logs](https://bunny.net/docs/magic-containers/logs). With local Docker, `db` is the name of your container:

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

**To change a setting on Magic Containers,** use `bunny apps env set` or `bunny apps env push`. This also starts the container again. `bunny apps deploy` ignores a changed setting. See [Change something later](magic-containers.md#change-something-later).

## Settings

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP101` | REFUSED | Some settings are wrong. The log lists all of them, without the values. | Correct them. |
| `MP102` | WARNING | A name is unknown, probably a typing error. | Correct or remove it. |
| `MP103` | WARNING | `TLS_DOMAIN` or `ACME_DIRECTORY` has no effect, because the app has no Anycast address for Postgres. | Add the [endpoint](lets-encrypt-certificates.md#endpoint-and-volume), or remove the setting. |
| `MP104` | WARNING | The image ignores options of the official image. | See [Official Postgres image](magic-containers-optimizations.md). |
| `MP105` | REFUSED | `POSTGRES_PASSWORD` is the name of a secret, for example `SECRET_POSTGRES_PASSWORD`, and not its value. The file `.env` did not have this secret at the deploy. If other settings are wrong too, the log lists them. | Send the real password [with a file](magic-containers.md#a-secret). A correction of `.env` alone has no effect. If an existing database really has such a password, remove `POSTGRES_PASSWORD` or `POSTGRES_PASSWORD_FILE`. The database keeps its password. |

## Start and stop

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP201` | INFO | The database is ready. The text has `PASSWORD` in place of the password. | Connect. |
| `MP202` | INFO | The volume is empty. The image creates a database. | Wait for `MP201`. |
| `MP203` | REFUSED | The database is from a different major version. | Use an image with the old version again. |
| `MP204` | REFUSED | The database is in a different folder. | Set `PGDATA` to the folder in the log. |
| `MP205` | REFUSED | The folder has files, but no complete database. | Examine the files, or attach the correct volume. |
| `MP206` | WARNING | The database has no volume. You lose the data with the container. If the log names a folder, the database does not use it. | Attach a volume at `/var/lib/postgresql`. |
| `MP207` | REFUSED | The volume is in the wrong folder, so the image creates no database. With Docker, a folder outside `/var/lib/postgresql` gives only `MP206`. | If the volume is for the database, set its path to `/var/lib/postgresql`. If it is for a different purpose, keep it, and add a volume at `/var/lib/postgresql`. A deploy does not do this. See [The volume](magic-containers.md#the-volume). |
| `MP208` | REFUSED | A different container uses the volume. | Stop the other container. |
| `MP209` | REFUSED | `SORT_ORDER` has a language. | Remove it. See [Sort order](sort-order.md#a-new-database). |
| `MP210` | REFUSED | The container does not start as root. | Remove the user option. |
| `MP211` | ERROR | The creation failed. No data is lost. | Correct the problem in the log. The creation starts from zero. |
| `MP212` | ERROR | Postgres stopped unexpectedly. | Read the Postgres lines above. Start the container again. |
| `MP213` | REFUSED | Postgres does not accept its configuration. | Correct `POSTGRES_CONFIG` or the command. |
| `MP214` | ERROR | The database did not start. The data stays on the volume. | Correct the problem in the log. |
| `MP215` | INFO | The database stopped cleanly. | Nothing. |
| `MP216` | REFUSED | The image cannot read the volume. | Make sure that the volume works. |
| `MP217` | INFO | A different image created the database, with WAL segments larger than 1 MB. | Nothing. |
| `MP218` | REFUSED | The database is at the volume root, which cannot be used as `PGDATA` at the current mount. | Mount the volume at `/var/lib/postgresql/data` and set `PGDATA` to that path. |
| `MP219` | WARNING | The configured pg_cron database was not found. Scheduled jobs are disabled, not changed. | Correct the user and database settings, then restart. |
| `MP220` | REFUSED | Nothing proves that text indexes match the collations (sort orders) of this system, for example with a volume from Alpine. | Move the data with `pg_dump`. See [Move the data](sort-order.md#move-the-data-mp220). |
| `MP221` | WARNING | The database has collations from a different system. No index uses them. | See [Unused collations](sort-order.md#unused-collations-mp221). |
| `MP222` | REFUSED | The lock file `postmaster.pid` is empty. | See [The lock file is empty](#the-lock-file-is-empty-mp222). |
| `MP223` | WARNING | The size of the volume is not clear, so the image cannot tell if one is attached. The log can also name other folders. | See [The volume](magic-containers.md#the-volume). |

### The lock file is empty (MP222)

Postgres creates `postmaster.pid` at each start, and then writes into it. A kill between these two steps leaves an empty file. Each later start is then refused.

**The image never deletes this file.** An empty file can also be from a server that starts now, and two servers on one volume destroy the data.

1. Stop **all** containers that use the volume, also on other computers.
2. Delete the file only if it is empty. `db` is the name of the volume, and the path is in the log:

   ```sh
   docker run --rm -v db:/var/lib/postgresql --entrypoint find magic-postgres \
     /var/lib/postgresql/19/docker/postmaster.pid -maxdepth 0 -type f -empty -delete
   ```

3. Start the container again. Postgres runs crash recovery.

**Do not delete other files.** This procedure is not tested on Magic Containers.

If the log names an empty `/run/postgresql/.s.PGSQL.5432.lock`, the volume is not the problem. Remove the container, and create a new one with the same volume.

## Backups and restore

PostgreSQL records changes in its write-ahead log (WAL). A WAL segment is one file of this log. Some detail lines in the log call it a `change file`, and call a collation a `sort order`.

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP302` | WARNING | Backups are off. | Set the three S3 settings, or export your data with `pg_dump`. |
| `MP303` | REFUSED | The volume is empty, and S3 can have a backup. With `BACKUPS=off`, the image does not check S3. | Attach the volume with the data. For a new database, remove the S3 settings. |
| `MP304` | REFUSED | The image cannot read the backups in S3. The log has the reason. | Correct the key, the zone, the address, or the passphrase. |
| `MP305` | WARNING | S3 does not answer. The start continues when S3 answers. | Wait. Make sure that `S3_ENDPOINT` is correct. |
| `MP306` | REFUSED | The backup location in S3 has the backups of a different database. | Attach the volume of that database, or set `BACKUP_NAME` to a [random ID](backup-identity.md#make-a-random-backup-id). |
| `MP307` | REFUSED | The backup location in S3 is in use, but has no complete backup. | See [The backup location is not clear](backups.md#the-backup-location-is-not-clear-mp307). |
| `MP308` | INFO | A backup is complete. The image found its files in S3. This does not close a gap. | Nothing. After `MP314`, wait for `MP315`. |
| `MP309` | WARNING | The image could not make a backup, read S3, or confirm a new backup after a gap. The log has the reason and the next try. | Correct the problem in the log. Wait for `MP308`, and after a gap for `MP315`. |
| `MP310` | ERROR | The image could not prepare the backups. | Correct the problem in the log. |
| `MP311` | WARNING | A WAL segment waits for its upload to S3 for more than 1 minute. | Make sure that S3 works, and that the volume has free space. |
| `MP312` | INFO | WAL segments reach S3 again. | Nothing. |
| `MP313` | WARNING | The image cannot prove that S3 has all WAL segments. It makes a new full backup. | Wait for `MP308`. |
| `MP314` | WARNING | S3 did not accept the WAL segments, and the volume was almost full. The image dropped segments without an upload. This is a gap in the WAL archive. | Make sure that S3 works. Do not delete the volume. Wait for `MP315`. |
| `MP315` | INFO | A checked full backup protects the database again after a gap. | Nothing. |
| `MP316` | WARNING | The volume is almost full. This check also runs with `BACKUPS=off`. | Make it larger, or delete data. |
| `MP317` | INFO | The image deleted backups that are older than `BACKUP_DAYS`. | Nothing. |
| `MP318` | WARNING | Old backups stay, and the storage grows. The log has the reason. | See [When old backups stay](backups.md#when-old-backups-stay-mp318). |
| `MP319` | WARNING | After a deletion, S3 is not as expected. The image deletes nothing more until its next start. | Do not delete the volume. Export your data with `pg_dump`. |
| `MP321` | WARNING | The image creates an empty database, but the storage zone has other backups. The log has up to 10 backup IDs. | A new database: nothing. A lost app: set `BACKUP_NAME` to its backup ID. A copy: set `RESTORE_FROM`. Both need a new, empty volume. |
| `MP322` | WARNING | The image could not check the storage zone for other backups. It creates the empty database. | If the app replaces a lost one, find its backup ID in `/magic-postgres` in the storage zone. |
| `MP323` | WARNING | The storage zone does not exist. The image tries again for up to one minute, and then refuses with `MP304`. | A new zone: wait. If not, correct `S3_BUCKET`. |
| `MP324` | WARNING | The backups are not encrypted, because there is no passphrase, or only the name of a secret. The log then says so. | To encrypt them, set a passphrase [together with a new backup ID](backups.md#encrypt-the-backups-of-an-existing-database). |
| `MP325` | WARNING | An older image encrypted the backups with the name of a secret. They continue, but everybody can know this name. | Keep `BACKUP_PASSPHRASE` for these backups. For a real one, do [the same steps](backups.md#encrypt-the-backups-of-an-existing-database). |
| `MP326` | INFO | The backup location had no timeline history of an earlier restore. The image copied it from the volume and checked the copy. | Nothing. Keep `BACKUP_NAME`. |
| `MP327` | WARNING | The timeline history in the backup location is missing or wrong. The database runs, but no restore from this location is possible. The log names the cause: conflict, no source, or upload. | Keep the volume. Do [the step for the cause](backups.md#new-backup-location-after-a-restore). With `MP325`, do not change only `BACKUP_NAME`. |
| `MP402` | REFUSED | A backup exists, but the automatic restore is off. | Attach the volume with the data. If it is lost, follow `MP416`. |
| `MP404` | REFUSED | The settings ask for a restore, but backups are off. | Set `BACKUPS` to `auto` or `on`. |
| `MP405` | REFUSED | An earlier restore on this volume did not end, and its backup is not in S3. | Correct the S3 settings, `BACKUP_NAME`, and `RESTORE_FROM`. |
| `MP406` | INFO | The volume is empty. The restore begins. | Wait for `MP407`. Do not stop the container. |
| `MP407` | INFO | The restore is complete, up to the last WAL segment in the log. **This does not prove that no change is lost.** | Wait for `MP201`, and remove `RESTORE_APPROVAL`. See [What you can lose](restore.md#what-you-can-lose). |
| `MP408` | ERROR | The restore failed. The volume has no database, and the backups did not change. | Read the reason in the log, and remove `RESTORE_APPROVAL`. See [Restore](restore.md#messages). |
| `MP409` | ERROR | The database is on the volume, but the record of its restore is not clear. Nobody can connect. | Do not delete anything. Correct the problem in the log, and start again. |
| `MP410` | INFO | The restore continues. The log has the progress. | Wait for `MP407`. |
| `MP411` | WARNING | This database is a copy, so its scheduled jobs are off. This version cannot turn them on. | Run the commands of a job yourself. See [Jobs of a copy](restore.md#the-jobs-of-a-copy-stay-off). |
| `MP412` | INFO | The container stopped during the restore. The volume has no database. | Start the container again. The restore starts from zero. |
| `MP413` | REFUSED | S3 has no backup, but it has the record of a restore. | Attach the volume with the data, or set `BACKUP_NAME` to a [random ID](backup-identity.md#make-a-random-backup-id). |
| `MP414` | WARNING | A WAL segment is missing in S3, but there are later changes. The image checks S3 every 10 seconds for 2 minutes. | Wait. |
| `MP415` | REFUSED | The WAL segment did not arrive. The image does not open a database without it. | Do not delete the backups. See [A WAL segment is missing](restore.md#a-wal-segment-is-missing-mp414-mp415). |
| `MP416` | WARNING | The volume is empty, and S3 has a backup. The log has the approval for this volume. If an earlier recovery did not end, the approval replaces it. | Look for the old volume first. See [A lost volume](restore.md#a-lost-volume-restore_approval). |
| `MP417` | REFUSED | The approval is wrong, too old, used, or for a different app, backup ID, or volume. | Remove `RESTORE_APPROVAL`, and start again. |
| `MP419` | REFUSED | The settings have an approval, but the backup location in S3 has no backup. | Correct `BACKUP_NAME` and the S3 settings. For a new database, remove `RESTORE_APPROVAL`. |
| `MP420` | REFUSED | The volume is empty, and a restore needs the approval of an operator. | Attach the volume with the data. If it is lost, follow `MP416`. |
| `MP421` | INFO | In the old database, `pg_wal` was a link. After the restore, it is a normal directory in the database directory. | If the WAL had its own volume, check the space on the database volume. See [Use a volume of the official image](magic-containers-optimizations.md#use-a-volume-of-the-official-image). |

`MP301`, `MP320`, `MP401`, `MP403`, and `MP418` are from older versions, and do not appear now.

## Replication

See [Add a read-only replica](read-only-replica.md) for the setup, the status, the recovery and the limits.

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP501` | REFUSED | `REPLICA_PASSWORD` has fewer than 16 characters. | Use a separate random password of at least 16 characters for each primary. |
| `MP502` | REFUSED | `REPLICA_PASSWORD` contains a secret name. | Check the name in `.env` and send the value. |
| `MP503` | WARNING | The primary has no external access. The replication login stays closed. The WAL limit still applies. | Check [who can connect](firewall-allowed-ips.md#who-can-connect) or remove `REPLICA_PASSWORD`. |
| `MP504` | WARNING | The image blocks the replication login for the certificate type in the warning. | Use an RSA or ECDSA certificate. |
| `MP505` | WARNING | The name `magic_postgres_replica` is in use. The image permits no replication login. | Check the existing role and slot. The image leaves them unchanged. |
| `MP506` | WARNING | The replication slot reaches its WAL limit. PostgreSQL discards WAL that the replica needs. The primary drops the slot. | Make [a new copy](read-only-replica.md#make-a-new-copy) on an empty volume. |
| `MP507` | WARNING | The primary has too little free space. It stops the sender and drops the replication slot to release WAL. | Check the free space on the primary. Make [a new copy](read-only-replica.md#make-a-new-copy) on an empty volume. |
| `MP508` | REFUSED | `REPLICA_OF` has a value, and backups are on. Only the primary makes backups. | Remove the S3 settings and `BACKUPS` from the replica. |
| `MP509` | REFUSED | `REPLICA_OF` has a value together with a restore setting. The log names it. | For a replica, remove the restore setting. For a restore, remove `REPLICA_OF` and use a different volume. |
| `MP510` | REFUSED | `REPLICA_OF` has a value, but `REPLICA_PASSWORD` has none. | Set the same `REPLICA_PASSWORD` as on the primary. |
| `MP511` | REFUSED | The volume and `REPLICA_OF` do not match. The log gives the reason. The image also refuses a replica that ran as a primary. | Check `REPLICA_OF` and [the cause](read-only-replica.md#the-copy-stops-or-does-not-start). After promotion, create [a new replica app](read-only-replica.md#make-a-new-copy) with an empty volume. |
| `MP512` | WARNING | `POSTGRES_PASSWORD` or `POSTGRES_DB` has no effect on a replica. | Remove them. Use the passwords of the primary. |
| `MP513` | WARNING | The copy waits. The volume has no database yet. The log names the cause. | See [Connection to the primary](#connection-to-the-primary). The image tries again without a restart. |
| `MP514` | REFUSED | Another replica uses the slot on the primary. The volume of this replica does not change. | Keep the other replica, or stop it before you start [the new copy](read-only-replica.md#make-a-new-copy). |
| `MP515` | INFO | The image copies the database of the primary to the volume. If an earlier copy did not end, the image first deletes its files, and no other files. | Wait for `MP520`. |
| `MP516` | INFO | The copy continues. The size is an estimate. | Wait for `MP520`. |
| `MP517` | INFO | The copy is complete. | Wait for `MP520`. |
| `MP518` | ERROR | The copy failed. The primary did not lose data. | Correct the problem in the log, and start the container again. See [The copy stops or does not start](read-only-replica.md#the-copy-stops-or-does-not-start). |
| `MP519` | INFO | The container stopped during the copy. | Start it again. [The copy](read-only-replica.md#the-copy-stops-or-does-not-start) starts from zero. |
| `MP520` | INFO | The read-only replica is ready. It can be behind the primary. | Connect with a user, a password, and a database of the primary. Give clients a user without administrator rights: an administrator can end the standby mode with `pg_promote()`. |
| `MP521` | ERROR | `POSTGRES_USER` is not an administrator of the primary who can log in. The complete copy stays on the volume. | Set the same `POSTGRES_USER` as on the primary. The next start does not copy again. |
| `MP522` | ERROR | The image cannot confirm standby mode and stops PostgreSQL on the replica. A client can write a few rows after promotion. You lose these rows. The primary keeps its data. | Create [a new replica app](read-only-replica.md#make-a-new-copy) with an empty volume. Give readers a user without administrator rights. |
| `MP523` | WARNING | PostgreSQL reports that another replica uses the slot. This replica stays in standby mode with old data. | Use the connected replica for reads. Keep only one replica for each primary. |
| `MP524` | WARNING | At startup, the replica cannot confirm the identity of the primary. It starts with its existing copy. | The data can be old. Check [the connection](#connection-to-the-primary). PostgreSQL tries again. |
| `MP525` | REFUSED | The primary has a different database system identifier from the copy on the volume. | Correct `REPLICA_OF`. For a different primary, use a new app with an empty volume. |
| `MP526` | WARNING | The read-only replica has no connection to the primary. It gives old data and tries again. | Check [the connection](#connection-to-the-primary). A restart is not necessary. |
| `MP527` | WARNING | The replica can never continue from the primary. The primary has no WAL for it, or came back from a backup. The replica gives old data. | Start [a new replica app](read-only-replica.md#make-a-new-copy) with an empty volume. Move the clients to it, then delete the old app. The image deletes nothing. |
| `MP528` | WARNING | A PostgreSQL setting is smaller than on the primary, so the replica applies no more changes. The log names the setting. | Set at least the value of the primary in `POSTGRES_CONFIG` of the replica. |
| `MP529` | ERROR | A PostgreSQL setting is smaller than on the primary, so the replica does not start. The log names the setting. | Set at least the value of the primary in `POSTGRES_CONFIG` of the replica. The next start does not copy again. |
| `MP530` | ERROR | The volume is too small for the copy. The log has the size of the volume. The primary did not lose data. | Use a volume of the same size as on the primary, or a larger one. Then start the container again. On Magic Containers, make [a new copy](read-only-replica.md#make-a-new-copy). |
| `MP531` | REFUSED | With `REPLICA_OF`, the path to the replica has a symbolic link or a file. The log names it. The path starts at `/var/lib/postgresql` and includes `PGDATA`. The image changed nothing on the volume or behind the link. | Use [an empty volume](read-only-replica.md#the-copy-stops-or-does-not-start) at `/var/lib/postgresql` without the link or file. Keep the files behind the link. |

### Connection to the primary

With `MP513`, `MP524` or `MP526`, read the reason in the log.

| Reason | What to check |
|---|---|
| The primary does not answer. | Check `REPLICA_OF` and the public port on the primary. |
| The primary permits no replication login from this address. | Check `ALLOWED_IPS` and `REPLICA_PASSWORD` on the primary. |
| The primary refuses the password. | Set the same `REPLICA_PASSWORD` in both apps. |
| The primary has no TLS. | Check the public port and the certificate on the primary. |
| The server does not prove that it is the primary. | Check `REPLICA_OF`. Channel binding connects the password check to the TLS certificate. Check the primary log for `MP504`. |
| The primary in `REPLICA_OF` is a different database. | Check `REPLICA_OF`. |
| The primary answers with a PostgreSQL error code. | Find it in the [list of error codes](https://www.postgresql.org/docs/19/errcodes-appendix.html). |
| The primary answers, but sends no changes. | Another replica can use the slot. See `MP523`. |
| The primary still has the connection of a replica. | Wait. If the connection stays for more than 90 seconds, the image refuses the start with `MP514`. |

## Access

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP601` | INFO | The image generated a password. The log shows it one time. | Copy it. If the creation starts again, use the newest one. |
| `MP602` | ERROR | The image cannot set the password, because the user cannot log in. | Set `POSTGRES_USER` to a user that exists. |
| `MP603` | WARNING | The user in the settings cannot log in. The others can. | Set `POSTGRES_USER` to a user that exists. |
| `MP604` | WARNING | The configured database does not exist or does not accept connections. | Set `POSTGRES_DB` to an existing database that accepts connections, or create it, then restart. |
| `MP605` | INFO | Clients outside the app can connect. The log says if this is everybody, or only your list. | Follow the steps in the log. For a self-signed certificate, [save it with the console](lets-encrypt-certificates.md#save-the-self-signed-certificate), and not from the log. |
| `MP606` | WARNING | No usable certificate. New connections from outside are not possible. | Correct the problem in the log. Start the container again. |
| `MP607` | WARNING | The new certificate is wrong. The old one stays in use. | Correct the files before the old one expires. |
| `MP608` | INFO | Postgres uses a new certificate. | Replace copies of the old one. |
| `MP609` | WARNING | Your own certificate has no effect, because [nobody outside can connect](firewall-allowed-ips.md#who-can-connect). | Add the public port 5432, or set a list in `ALLOWED_IPS`. If not, remove the certificate. |
| `MP610` | WARNING | The self-signed certificate on the volume has a problem. | Correct it. Compare the fingerprint after the next start. |
| `MP611` | INFO | The image requests a certificate from the certificate authority. Until then, Postgres uses a self-signed one. | Wait for `MP608` before you use `sslmode=verify-full`. |
| `MP612` | WARNING | Renewal or issuance fails. PostgreSQL keeps its certificate, even after expiry. | Correct the problem in the log. The image tries again. If your web app needs port 80, [set `TLS_AUTO_CERTIFICATE=off`](lets-encrypt-certificates.md#turn-off-automatic-certificates). |
| `MP613` | WARNING | The image cannot store the certificate of the certificate authority on the volume. After a restart, Postgres can use a self-signed one until the authority issues a new one. | Correct the volume before the next start. |
| `MP614` | WARNING | The image cannot get a certificate from a certificate authority, and does not request one. The access stays the same. | Read the reason in the log: port 80, the domain, the volume, or a folder on it. Correct it, then start the container again. |
| `MP615` | INFO | Automatic certificates are off. The image leaves port 80 free and ignores `TLS_DOMAIN` and `ACME_DIRECTORY`. | Check `MP605` for the active certificate and [configure your clients](lets-encrypt-certificates.md#turn-off-automatic-certificates). |

## Console and webhook

The first three are in the log. The others are answers of a command in the console. `MP712` is also in the log if the container starts with a wrong command.

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP702` | WARNING | The commands in the console do not work. The database does. | Correct the problem in the log. Start the container again. |
| `MP703` | WARNING | The webhook did not get an event. | See [Webhook](webhook.md). Run `magic-postgres test webhook`. |
| `MP704` | WARNING | The image could not answer a command. | Run it again. |
| `MP705` | WARNING | The command has no result. | Read the reason. Make sure that the container runs, and that you are root. |
| `MP706` | INFO | The image accepted the request for a backup. **There is no backup yet.** | Run `magic-postgres status`. |
| `MP707` | INFO | A backup already waits or runs. | Run `magic-postgres status`. |
| `MP708` | WARNING | No backup now: backups are off, the [pause](backups.md#make-a-backup-now) of 10 minutes after a backup or 1 minute after a failure is not over, or the database does not run. | Read the reason. |
| `MP709` | INFO | The webhook accepted the test call. | Look for `webhook_test` there. |
| `MP710` | WARNING | There is no webhook. | Set `WEBHOOK_URL`. |
| `MP711` | WARNING | The test call failed. | Read the reason. See [Webhook](webhook.md#set-it-up). |
| `MP712` | WARNING | The image does not have this command, and started nothing. | Use a command from the list. If the container does not start, remove your own command from its settings. |

`magic-postgres help` lists the commands. `MP701` is the code of the test call. It is never in the log.

## The password

**The log contains the generated password.** Remove the `MP601` lines before you share a log.

**With the public port 5432, everybody who has the password can connect,** if you set no list. See [Who can connect](firewall-allowed-ips.md#who-can-connect).

**You lost the password:** set `POSTGRES_PASSWORD`, and start the container again.
