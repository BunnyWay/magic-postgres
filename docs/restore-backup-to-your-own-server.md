# Restore an S3 backup to your own PostgreSQL server

Use pgBackRest to recover a Magic Postgres backup on a separate Debian server.
You need access to the storage zone. Recovery works without the original app or container image.

The procedure keeps PostgreSQL in recovery while you check the last archived write-ahead log (WAL) segment.
Open the database only after you verify that it has replayed the expected changes.

For recovery on Magic Containers, see [Restore a database from S3](restore.md).

## What is not in the result

**The result has only the changes that S3 has.** Changes that never arrived in S3 are not in it, and no check finds them. See [What you can lose](restore.md#what-you-can-lose).

This is also true if the old app still runs, or stopped cleanly. `MP215` says that the data is on the volume. It does not say that S3 has it. If the old app still runs, changes that arrive in S3 after step 3 can be missing too.

**This guide has no procedure to move a database that still runs.** For this, stop the writes and export with `pg_dump`. [Test results](test-results.md#tested-on-magic-containers) list this export as tested, with a small database.

## What you need

| What | Value |
|---|---|
| Server | Debian 13 on `amd64`, with `sudo`. Use a server without other databases. |
| Free space | The `database size` from step 3, and space for the WAL segments after the backup |
| PostgreSQL | 19, the major version of the backup. The minor version is the one of the image, or newer. |
| pgBackRest | 2.60.2 or newer |
| Extensions | The packages of `pg_cron`, `pgvector`, and PostGIS 3. PostgreSQL has [all others](extensions.md#list). |
| S3 | The endpoint, for example `de-s3.storage.bunnycdn.com`, and the name of the storage zone. The region is the first part of the endpoint, for example `de`. |
| Backup ID | The line `Backup ID` in your notes. If you do not have it, see step 1 of [A new app for the same database](backup-identity.md#a-new-app-for-the-same-database): it shows where to find the ID. |
| **Read-only password** of the storage zone | The command below shows it as `Secret Access Key`. Do not use the normal password: it can change and delete the backups. |
| `BACKUP_PASSPHRASE` | The passphrase of the old app, if it had one. **Without it, nobody can read an encrypted backup.** With [`MP324`](backups.md#encryption) in the log, the backups have none. |

```sh
bunny storage zones credentials STORAGE_ZONE --connection s3 --read-only --show-secret
```

## 1. Install the programs

The second line adds the package source of the PostgreSQL project. The third line prevents an empty database with the name `main`.

```sh
sudo apt-get update && sudo apt-get install -y ca-certificates postgresql-common
sudo /usr/share/postgresql-common/pgdg/apt.postgresql.org.sh -y
echo "create_main_cluster = false" | sudo install -D -m 644 /dev/stdin /etc/postgresql-common/createcluster.d/restored.conf
sudo apt-get install -y postgresql-19 pgbackrest postgresql-19-cron postgresql-19-pgvector postgresql-19-postgis-3
```

## 2. Write the settings of the backup

Create a file that only `root` and `postgres` can read, and open it:

```sh
sudo install -D -o root -g postgres -m 640 /dev/null /etc/pgbackrest/restored.conf
sudo nano /etc/pgbackrest/restored.conf
```

Paste this text, and replace each value in capital letters. Without a passphrase, remove the two lines with `cipher`.

```ini
[global]
repo1-type=s3
repo1-path=/magic-postgres/BACKUP_ID/repo
repo1-s3-endpoint=S3_ENDPOINT
repo1-s3-region=S3_REGION
repo1-s3-bucket=STORAGE_ZONE
repo1-s3-key=STORAGE_ZONE
repo1-s3-key-secret=READ_ONLY_PASSWORD
repo1-s3-uri-style=path
repo1-cipher-type=aes-256-cbc
repo1-cipher-pass=BACKUP_PASSPHRASE
process-max=4

[main]
pg1-path=/var/lib/postgresql/19/restored
```

`main` is the name of the database in each backup of the image. Do not change it.

## 3. Select the backup

```sh
sudo -u postgres pgbackrest --config=/etc/pgbackrest/restored.conf --stanza=main info
```

The answer must have `status: ok`. Write down two values:

- **`BACKUP`:** the name of the last backup in the list, for example the text after `full backup:` or `incr backup:`. Do not use a backup with an error.
- **`LAST_FILE`:** the second value of `wal archive min/max`. It has 24 characters, and is the name of the last WAL segment in S3.

To recover to an earlier time, continue with [Restore to a specific time](#restore-to-a-specific-time).

## 4. Copy the backup

```sh
sudo install -d -o postgres -g postgres -m 700 /var/lib/postgresql/19/restored
sudo -u postgres pgbackrest --config=/etc/pgbackrest/restored.conf --stanza=main --set=BACKUP --type=standby --archive-mode=off restore
```

- **pgBackRest refuses a folder that has files.** Do not add `--delta` or `--force`: they replace the files in it.
- `--type=standby` makes the server wait for missing WAL segments. **Do not leave it out.** Without it, PostgreSQL opens the database at the first missing segment, and reports success.
- `--archive-mode=off` turns off WAL archiving, so the new server does not write to the backup location.

## 5. Start the server

```sh
sudo -u postgres sed -i.old '0,/^# Recovery settings generated by pgBackRest/d' /var/lib/postgresql/19/restored/postgresql.auto.conf
sudo pg_createcluster 19 restored -d /var/lib/postgresql/19/restored --start-conf=manual
printf '%s\n' "listen_addresses = 'localhost'" "cron.launch_active_jobs = off" "max_logical_replication_workers = 0" | sudo tee -a /etc/postgresql/19/restored/postgresql.conf
sudo pg_ctlcluster 19 restored start
pg_lsclusters
```

The first line removes the old values of `ALTER SYSTEM`, and keeps them in `postgresql.auto.conf.old`. **Do not leave it out:** they override the settings below.

`pg_createcluster` finds the database in the folder, and does not change its data. `pg_lsclusters` shows the port. The new settings keep the network closed. They also stop scheduled jobs and logical subscriptions, because the original can still run them.

The server now replays the WAL. It permits only read-only queries, and only the Linux user `postgres` of this server can connect.

If the administrator of the old database is not `postgres`, the start takes longer. The log then has `role "postgres" does not exist`, which is no problem. Permit the login first. Replace `ADMIN` with the value of `POSTGRES_USER`, and add `-U ADMIN` to each `psql` command below. Add `-d postgres` if the command has no `-d` option.

```sh
echo "restored postgres ADMIN" | sudo tee -a /etc/postgresql/19/restored/pg_ident.conf
sudo sed -i -E 's/^(local\s+all\s+all\s+peer)$/\1 map=restored/' /etc/postgresql/19/restored/pg_hba.conf
sudo pg_ctlcluster 19 restored reload
```

## 6. Look for missing changes

Replace `LAST_FILE` with the value from step 3:

```sh
sudo -u postgres psql --cluster 19/restored -x -c "
  select pg_is_in_recovery() as closed,
         waits_at >= file_end as complete,
         file_end - pg_last_wal_replay_lsn() as rest,
         pg_last_wal_replay_lsn() as position,
         pg_last_xact_replay_timestamp() as last_transaction
  from (select '0/0'::pg_lsn + (segment_number + 1) * pg_size_bytes(current_setting('wal_segment_size')) as file_end
          from pg_split_walfile_name('LAST_FILE')) as s3,
       (select substring(pg_read_file('/var/log/postgresql/postgresql-19-restored.log')
          from '.*waiting for WAL to become available at ([0-9A-F/]+)')::pg_lsn as waits_at) as log"
```

`complete` tells if PostgreSQL now waits for a WAL segment after `LAST_FILE`. `rest` is the number of bytes of `LAST_FILE` that it did not replay.

Repeat the command until `position` stays the same for one minute. Then find the last WAL segment in the log. This command must show a line:

```sh
sudo grep -h "restored log file \"LAST_FILE\"" /var/log/postgresql/postgresql-19-restored.log
```

| `closed` | `complete` | `rest` | Meaning |
|---|---|---|---|
| `t` | `t` | 0 or less | If the log has the line, PostgreSQL replayed all WAL up to the end of `LAST_FILE`. `last_transaction` is the time of the last commit or rollback. Continue with step 7. |
| `t` | `t` | More than 0 | **The last WAL record in S3 is not complete.** Its other part did not arrive in S3, or the segment is damaged. No check here tells which. Do not open the database. To accept the loss, [start again](#start-again) at a time before `last_transaction`. |
| `t` | `f`, or empty | Any | **A WAL segment is missing or damaged, or S3 does not answer.** Do not open the database. See [A WAL segment is missing](#a-wal-segment-is-missing). |
| `f` | Any | Any | The database is open already. Somebody did step 8, or step 4 had no `--type=standby`. Do not trust it. Start again with a new folder. |

If the log does not have the line, the server follows a different timeline of the database. Do not open it.

**No check finds changes that never arrived in S3.** So compare `last_transaction` with the last activity of your app. See [What you can lose](restore.md#what-you-can-lose).

## 7. Check your data

The database is still read-only. Find rows that you know, and for the newest ones. This is an example with the database `shop` and the table `orders`:

```sh
sudo -u postgres psql --cluster 19/restored -d shop -c "select * from orders order by created_at desc limit 5"
```

## 8. Open the database

**This step is final.** It promotes the server: recovery ends, and the database accepts writes. After it, the server cannot replay more WAL.

```sh
sudo -u postgres psql --cluster 19/restored -c "select pg_promote()"
sudo -u postgres psql --cluster 19/restored -c "select pg_is_in_recovery()"
```

The first answer must be `t`, and the second one `f`. Now your app can write.

## 9. Finish

1. Remove the connection to the old backup, and then the file with the secrets:

   ```sh
   sudo -u postgres psql --cluster 19/restored -c "alter system reset restore_command"
   sudo pg_ctlcluster 19 restored reload
   sudo rm /etc/pgbackrest/restored.conf
   ```

2. **Set up new backups, in a different place.** The restored server makes none. Do not use the folder of the old app.
3. Permit your clients in `pg_hba.conf` and `listen_addresses`, with TLS. The users and their passwords are the ones of the old database.
4. Copy your lines from `POSTGRES_CONFIG` into `/etc/postgresql/19/restored/postgresql.conf`. They are not in the backup. Read `postgresql.auto.conf.old` in the data folder too, and copy only the lines that you need.
5. To start the database when the server boots, write `auto` into `/etc/postgresql/19/restored/start.conf`.
6. If you use logical subscriptions, remove the line `max_logical_replication_workers` only after the original stopped.

### Scheduled jobs

`pg_cron` does not run until you load it. Do this only if the original stopped, or if the jobs can run two times. Replace `POSTGRES_DB` with the database of the jobs:

```sh
printf '%s\n' "shared_preload_libraries = 'pg_cron,pg_stat_statements'" "cron.database_name = 'POSTGRES_DB'" "cron.use_background_workers = on" | sudo tee -a /etc/postgresql/19/restored/postgresql.conf
sudo pg_ctlcluster 19 restored restart
sudo -u postgres psql --cluster 19/restored -d POSTGRES_DB -c "select jobid, schedule, command, active from cron.job"
```

No job starts yet. Turn off the jobs that you do not want with `update cron.job set active = false where jobid = ID`. Then remove the line `cron.launch_active_jobs = off`, and restart.

## A WAL segment is missing

PostgreSQL requests the same segment repeatedly. Read the end of this list:

```sh
sudo grep -h "restored log file" /var/log/postgresql/postgresql-19-restored.log | tail -n 3
```

- **The list repeats the same segment:** this segment is damaged. PostgreSQL cannot read a record in it.
- **The list does not change:** the last line is the last good segment. The next one is missing, or pgBackRest cannot read it.

What to do:

1. Make sure that S3 answers: repeat step 3. If the problem was temporary, the server continues by itself.
2. Do not delete anything in S3.
3. If a segment is missing and you have the old volume, you can start the old app with it. No test shows that it uploads the segment. When the segment arrives in S3, the server continues by itself. Then stop the old app, and repeat step 3 and step 6.
4. **To accept the loss,** [restore to a time](#restore-to-a-specific-time) before this segment. All later changes are lost.

## Restore to a specific time

This is point-in-time recovery (PITR). Use it also to stop before a mistake, for example a deleted table. `TIME` is the recovery target, with its time zone, for example `2025-01-31 10:00:00+00`. It must be after the end of a backup, and S3 must have a change after it.

Do the steps 1 to 3. Then use these commands for step 4. pgBackRest selects the backup:

```sh
sudo install -d -o postgres -g postgres -m 700 /var/lib/postgresql/19/restored
sudo -u postgres pgbackrest --config=/etc/pgbackrest/restored.conf --stanza=main --type=time --target="TIME" --target-action=pause --archive-mode=off restore
```

Do step 5. Use this command for step 6, and repeat it until the state is `paused`:

```sh
sudo -u postgres psql --cluster 19/restored -c "select pg_get_wal_replay_pause_state() as state, pg_last_xact_replay_timestamp() as last_transaction"
sudo grep -h "recovery stopping" /var/log/postgresql/postgresql-19-restored.log
```

- **`paused`, and a line with `recovery stopping before commit` or `recovery stopping before abort`:** PostgreSQL replayed all changes up to the recovery target. The line has the first transaction after it, and `abort` is one that the old database rolled back. Continue with step 7.
- **The server stopped, and its log has `recovery ended before configured recovery target was reached`:** a WAL segment is missing before the recovery target, or no change is after it. The database did not open. Set an earlier target.

## Start again

Use a new folder for each attempt. Keep the first cluster and its files.
If the first cluster still runs, stop it before you change the backup configuration.

```sh
sudo pg_ctlcluster 19 restored stop
```

Set the restore destination to a new folder.

```sh
sudo sed -i 's|^pg1-path=/var/lib/postgresql/19/restored$|pg1-path=/var/lib/postgresql/19/restored2|' /etc/pgbackrest/restored.conf
```

Check that `pg1-path` now ends in `/restored2`.
Repeat from step 4 with the cluster name `restored2`, including in paths and log names.
Keep the name `/etc/pgbackrest/restored.conf`.
For an earlier time, use the step 4 commands in [Restore to a specific time](#restore-to-a-specific-time).

## Problems

| Text | What to do |
|---|---|
| `unable to load info file` or `CryptoError` in step 3 | Correct the passphrase, or the lines with `cipher`. |
| `HTTP request failed with 403` | Correct the password, the name of the storage zone, or the region. |
| `missing stanza path` | Correct `BACKUP_ID`. |
| `insufficient parameter settings` | The old database had a larger value, for example for `max_connections`. The log has the setting and its value. Write it into `/etc/postgresql/19/restored/postgresql.conf`, and start again. |
| `could not access file` with the name of a library | Install its package. If you do not need it, remove it from `shared_preload_libraries`. |

For example, if the log shows `max_connections` of 150 on the original server, use these commands.

```sh
echo "max_connections = 150" | sudo tee -a /etc/postgresql/19/restored/postgresql.conf
sudo pg_ctlcluster 19 restored start
```

## What is tested

The test runs these commands on Debian 13 without the Magic Postgres image.
It restores backups with and without a passphrase from a local S3 service.
It checks a different administrator, a higher connection limit and a scheduled job.
It also checks that PostgreSQL refuses writes when S3 has only part of the last WAL record.
The test then restores to an earlier time in a new folder and checks the first cluster for changes.
The test does not cover Bunny Storage, a large database, or a sudden stop of the original app.
See [restore results and limits](test-results.md#own-postgresql-server).
