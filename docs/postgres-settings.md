# PostgreSQL settings that this image changes

A database setting is an option of PostgreSQL itself, for example `work_mem`. This page lists each one that has a different value than in PostgreSQL 19. All others keep the value of PostgreSQL.

`POSTGRES_USER`, `BACKUP_INTERVAL`, and the other environment variables are not database settings. They configure the image, and are in [Settings](../README.md#settings).

## Change a setting

Write it into the environment variable `POSTGRES_CONFIG`, one setting on each line:

```
work_mem = 9MB
maintenance_work_mem = 128MB
```

Or put it into the command of the container: `postgres -c work_mem=9MB`. Both apply at the next start. On Magic Containers, see [Change something later](magic-containers.md#change-something-later).

If a setting has more than one value, the last one in this list wins:

1. the defaults of this image;
2. `postgresql.conf` on the volume;
3. `POSTGRES_CONFIG`;
4. `ALTER SYSTEM`;
5. the command of the container;
6. the fixed settings of this image. In the table, they have "No" in the last column.

To see a value in effect, run `show work_mem;`.

## The settings

- **Upstream** is the value of the packages for Debian from the PostgreSQL project, after `initdb`.
- **Your value wins** tells if you can change the setting.

| Setting | Upstream | This image | When | Reason | Your value wins |
|---|---|---|---|---|---|
| `listen_addresses` | `localhost` | `*` | With access from outside | Clients outside the app must reach the database. With a wrong or expired certificate of your own, it stays `localhost`. | No |
| `ssl` | `off` | `on` | With access from outside | Connections from outside need TLS. | No |
| `ssl_cert_file` | `server.crt` | `/run/magic-postgres/tls/server.pem` | With access from outside | The image writes your certificate, or its own one, into this file. | No |
| `ssl_key_file` | `server.key` | `/run/magic-postgres/tls/server.pem` | With access from outside | The key is in the same file as the certificate. | No |
| `max_slot_wal_keep_size` | `-1` | `128MB` on a 1 GB volume | With `REPLICA_PASSWORD` | Limits the WAL that replication slots retain at a checkpoint. | No |
| `archive_mode` | `off` | `on` | With backups | Backups need each segment of the write-ahead log (WAL). | No |
| `archive_command` | Empty | `/usr/local/bin/magic-postgres archive /run/magic-postgres/pgbackrest-archive.json %p` | With backups | Uploads the WAL segments to S3. | No |
| `archive_timeout` | `0` | `BACKUP_INTERVAL`, by default `30s` | With backups | After changes, PostgreSQL closes a WAL segment that is not full after this time. The upload follows. Change `BACKUP_INTERVAL` instead. | No |
| `config_file` | `/var/lib/postgresql/19/docker/postgresql.conf` | `/run/magic-postgres/postgresql.conf` | Always | The image writes this file at each start. It includes the file on the volume. | No |
| `hba_file` | `/var/lib/postgresql/19/docker/pg_hba.conf` | `/run/magic-postgres/pg_hba.conf` | Always | The image makes the access rules. With access from outside, they contain the addresses of `ALLOWED_IPS`. | No |
| `ident_file` | `/var/lib/postgresql/19/docker/pg_ident.conf` | `/run/magic-postgres/pg_ident.conf` | Always | It belongs to the access rules of the image. | No |
| `unix_socket_directories` | `/var/run/postgresql` | `/run/postgresql` | Always | The image itself connects there. Both names lead to the same folder. | No |
| `shared_preload_libraries` | Empty | `pg_cron, pg_stat_statements` | Always | These extensions do not work without it. If the database of pg_cron does not exist, the image leaves `pg_cron` out. | Added to yours |
| `checkpoint_warning` | `30s` | `0` | Always | During a fast load, PostgreSQL advises a larger `max_wal_size`. The image selects this limit for the volume, so the advice is off. | Yes |
| `cron.database_name` | `postgres` | `POSTGRES_DB` | Except on a read-only replica | pg_cron keeps its jobs in your database. | Yes |
| `cron.use_background_workers` | `off` | `on` | Always | Jobs run inside PostgreSQL. A connection would need a password. | Yes |
| `cron.launch_active_jobs` | `on` | `off` | In a copy | The jobs of the original must not run two times. See [Jobs of a copy](restore.md#the-jobs-of-a-copy-stay-off). | No |
| `primary_conninfo` | Empty | `primary_conninfo` of the replica | On a read-only replica | The address in `REPLICA_OF` and the login. TLS and channel binding are necessary. The password is in a file that is not on the volume. | No |
| `primary_slot_name` | Empty | `magic_postgres_replica` | On a read-only replica | The primary keeps the WAL that the replica needs, up to its limit. | No |
| `cron.launch_active_jobs` | `on` | `off` | On a read-only replica | Jobs run only on the primary. | No |
| `default_transaction_read_only` | `off` | `on` | On a read-only replica | A second protection after the standby mode. A session can turn it off. | No |
| `data_directory` | `/var/lib/postgresql/19/docker` | `/var/lib/postgresql/19/docker.replica/data` | On a read-only replica | An image without replicas then refuses the volume, and does not open the copy for writes. | No |
| `hosts_file` | `/var/lib/postgresql/19/docker/pg_hosts.conf` | `/var/lib/postgresql/19/docker.replica/data/pg_hosts.conf` | On a read-only replica | PostgreSQL looks for this file in `data_directory`. | Yes |
| `wal_segment_size` | `16MB` | `1MB` | New database | Larger WAL segments block writes during an upload. | No, fixed at the creation |
| `wal_buffers` | `4MB` | `1MB` | New database | PostgreSQL calculates it from `shared_buffers`, up to the size of one WAL segment. Your own value can be larger. | Yes |
| `max_wal_size` | `1GB` | `128MB` | New database, volume of 4 to 100 GB | With 256 MB, the slowest updates needed 2 to 3 times longer on Magic Containers. | Yes |
| `min_wal_size` | `80MB` | `32MB` | New database, volume of 4 to 100 GB | It is a quarter of `max_wal_size`. | Yes |
| `max_wal_size` | `1GB` | `64MB` | New database, other volume | `initdb` selects it for WAL segments of 1 MB. | Yes |
| `min_wal_size` | `80MB` | `5MB` | New database, other volume | `initdb` selects it for WAL segments of 1 MB. | Yes |
| `lc_messages` | `en_US.utf8` | `C.UTF-8` | New database | The image creates each database with the locale `C.UTF-8`, and not with the one of the system. | Yes |
| `lc_monetary` | `en_US.utf8` | `C.UTF-8` | New database | As `lc_messages`. | Yes |
| `lc_numeric` | `en_US.utf8` | `C.UTF-8` | New database | As `lc_messages`. | Yes |
| `lc_time` | `en_US.utf8` | `C.UTF-8` | New database | As `lc_messages`. | Yes |
| `restore_command` | Empty | `pgbackrest --config=/run/magic-postgres/backup.conf --pg1-path=/var/lib/postgresql/19/docker.restoring/data --stanza=main archive-get %f "%p"` | After a restore of its own backup | The backup tool writes it for the restore, and it stays. | Only from `ALTER SYSTEM` or the command |
| `restore_command` | Empty | `pgbackrest --config=/run/magic-postgres/source.conf --pg1-path=/var/lib/postgresql/19/docker.restoring/data --stanza=main archive-get %f "%p"` | In a copy | As the row above. | Only from `ALTER SYSTEM` or the command |
| `recovery_target_timeline` | `latest` | `current` | After a restore on the timeline of the backup | As `restore_command`. | Only from `ALTER SYSTEM` or the command |
| `recovery_target_timeline` | `latest` | The number of the timeline, for example `2` | After a restore on a newer timeline | As `restore_command`. | Only from `ALTER SYSTEM` or the command |
| `recovery_target_time` | Empty | `RESTORE_TO` | After a restore with `RESTORE_TO` | As `restore_command`. | Only from `ALTER SYSTEM` or the command |
| `recovery_target_action` | `pause` | `promote` | After a restore with `RESTORE_TO` | As `restore_command`. | Only from `ALTER SYSTEM` or the command |

On a read-only replica, these settings have the upstream value too, and your value has no effect: `hot_standby`, `archive_mode`, `restore_command`, `archive_cleanup_command`, `recovery_end_command`, `recovery_target` and its variants for the time, name, LSN and transaction, and `recovery_target_timeline`.
A replica that needs a new copy (`MP527`) starts without a primary: `primary_conninfo` and `primary_slot_name` are empty, and `recovery_target_timeline` is `current`.

Three more settings have the upstream value, but your value has no effect:

- `data_directory`: always, except on a read-only replica. The environment variable `PGDATA` selects the folder.
- `archive_library`: with backups.
- `ssl_sni`: with access from outside.

The page leaves out values that PostgreSQL only calculates and nobody can set, for example `shared_memory_size` and `in_hot_standby`.

## When a row applies

- **With access from outside:** the app has an Anycast endpoint with the public port 5432, or your own list in `ALLOWED_IPS`. See [Who can connect](firewall-allowed-ips.md#who-can-connect). If not, your own values for `ssl` and its files apply.
- **With `REPLICA_PASSWORD`:** a replication slot keeps WAL for a client that reads changes.
  The limit applies to all slots, even without external access. PostgreSQL checks the limit at checkpoints.
  The image uses half the free space that it protects on the volume.
  For file systems of 1, 10 and 100 GB, the limits are 128 MB, 512 MB and 2 GB. [A volume has slightly less](#the-size-of-the-volume).
  The image saves the limit with `ALTER SYSTEM` for rollback. With `wal_level=minimal`, the image refuses to start with `MP213`.
- **With backups:** when [backups](backups.md) are on. PostgreSQL then also needs `wal_level` `replica`, which is the default, or `logical`. With `minimal`, the image refuses to start with `MP213`.
- **On a [read-only replica](read-only-replica.md):** `REPLICA_OF` has a value. The replica also has the settings from the files on the volume of the primary, for example those of `ALTER SYSTEM` at the time of the copy. A later change on the primary does not reach these files.
- **Except on a read-only replica:** `REPLICA_OF` has no value. A replica runs no jobs, so `POSTGRES_DB` has no effect there.
- **In a copy:** in a database that came from `RESTORE_FROM`.
- **After a restore:** the backup tool writes these rows into `postgresql.auto.conf`, the file of `ALTER SYSTEM`. PostgreSQL uses them only during a recovery, and not in a running database.
- **On a newer timeline:** each restore starts a new timeline in the WAL. If the next restore uses a backup from before it, `recovery_target_timeline` has the number of the newer timeline.
- **New database:** this image created it. A restore keeps these values of the original. A volume of the official Docker image keeps its values too: see [Use a volume of the official image](magic-containers-optimizations.md#use-a-volume-of-the-official-image).

During a start or a restore, the image runs PostgreSQL for a short time with other values. No client can connect then, and this page does not list them.

## The size of the volume

`max_wal_size` and `min_wal_size` depend on it only at the creation. A larger volume later does not change them.
With `REPLICA_PASSWORD`, `max_slot_wal_keep_size` depends on it at each start.

- The image reads the size of the file system. This is less than the size that you order: a volume of 1 GB on Magic Containers had 0.9 GB. So a volume of exactly 4 GB can be too small for the rows with "volume of 4 to 100 GB".
- Without a volume, or above 100 GB, the rows with "other volume" apply.
- If you set one of the two in `POSTGRES_CONFIG` or in the command before the creation, the other one has its value from "other volume". With an `include` in `POSTGRES_CONFIG`, both have it.

## The official Docker image

The image `postgres:19-trixie` also changes values of PostgreSQL:

- **`listen_addresses` is `*`.** In this image, it is `localhost` without [access from outside](#when-a-row-applies), as upstream.
- **The four `lc_` settings are `en_US.utf8`.** `initdb` takes them from the system, and this image has the same system. On a different one, the upstream value is different.

The source code of PostgreSQL has `/tmp` for `unix_socket_directories`. The packages for Debian change it.

## What is tested

A [Docker test](test-results.md#tests-on-debian-and-docker) compares this guide with Magic Postgres and the official PostgreSQL image.
