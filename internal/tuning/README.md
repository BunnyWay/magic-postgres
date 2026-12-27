# tuning

Recommends Postgres settings. The values are careful assumptions. Nobody measured the profiles on Magic Containers, so do not call them optimal. Only the [settings for the change files](#change-files-of-a-new-database) were compared there.

- **Active in the image:** only the [limits for the change files of a new database](#change-files-of-a-new-database).
- **Not active:** the profiles for an amount of CPU and memory. No part of the image uses them.

| Part | Responsibility |
|---|---|
| `Detect` | The CPU and memory limits of the cgroup, v1 and v2. A value that it does not understand makes that resource unknown. |
| `Resolve` | The profile for an amount of CPU and memory |
| `Render` | The lines for `postgresql.conf` |
| `Assigned`, `AssignedArgs` | The names that the administrator set |
| `Fresh`, `InitArgs` | The limits for the change files of a new database, as options for `initdb` |
| `capture` | A tool for tests: the settings that a running Postgres really uses |
| `cmd/tuning` | Shows a profile, and writes the evidence |

## CPU and memory for a profile

| Known | Memory for the profile | CPU |
|---|---|---|
| Explicit amount | All of it | All of it |
| Only a quota | **Half**, because the quota can include the app | All of it |
| Explicit amount above the quota | As with only a quota | The quota |
| Nothing | The smallest profile | 1 |

The number of CPUs of the host never counts. The largest profile that fits applies.

## Profiles

| Setting | 512MB | 1GB | 2GB | 4GB |
|---|---|---|---|---|
| `shared_buffers` | 128MB | 256MB | 256MB | 256MB |
| `effective_cache_size` | 256MB | 512MB | 1GB | 2GB |
| `wal_buffers` | 4MB | 8MB | 8MB | 8MB |
| `work_mem` | 2MB | 2MB | 4MB | 8MB |
| `maintenance_work_mem` | 32MB | 64MB | 128MB | 256MB |
| `autovacuum_work_mem` | 16MB | 32MB | 64MB | 128MB |
| `max_connections` | 20 | 40 | 60 | 100 |
| `autovacuum_max_workers` | 2 | 2 | 3 | 3 |
| Parallel workers, at most | 0 | 0 | 1 | 2 |
| `io_max_workers` | 2 | 2 | 4 | 4 |

- In the 1GB column, `shared_buffers`, `wal_buffers`, `work_mem`, `maintenance_work_mem`, `autovacuum_work_mem`, `max_connections`, and the parallel workers come from research about Postgres in gVisor. All other values are derived.
- Parallel workers are also below the number of CPUs, so 1 CPU has none.
- `shared_buffers` stays at 256 MB. A clean stop writes it with 10 MB/s, so it needs up to 27 of the 30 seconds.
- `max_wal_size` is 1/16 of the volume, 1 GB at most. `min_wal_size` is a quarter of it. Without the size of the volume and of the change files, or on a volume below 2 GB, there is no recommendation.
- A test calculates that each profile fits into 75% of its memory. It assumes 5 MB for each connection. A query can use `work_mem` many times, so this is no guarantee.

It never recommends a value for `fsync`, `full_page_writes`, `synchronous_commit`, checksums, the archive, or the size of the change files.

## Change files of a new database

`Fresh` needs the size of the volume, and not the memory.

| Volume | `max_wal_size` | `min_wal_size` |
|---|---|---|
| Unknown, or below 4 GB | 64 MB, from `initdb` | 5 MB, from `initdb` |
| 4 GB and more | 128 MB | 32 MB |

- **Only a new database.** The values go into `initdb --set`, which writes them into the file on the volume. A restore and an existing database never run `initdb`, so their file does not change.
- **The administrator wins.** `POSTGRES_CONFIG`, the command, and `ALTER SYSTEM` come later than this file. If one of them already has one of the two names, `Fresh` returns nothing.
- **The reserve stays.** The limit is at most 1/32 of the volume. This is less than half of the free space that the guard for an S3 outage protects. A test compares it with the guard.
- **128 MB comes from a comparison on Magic Containers.** With 256 MB, the p95 and p99 of the updates were clearly worse. [test/tuning](../../test/tuning/README.md) has the results.

### Defaults of Postgres that stay

The image does not set `wal_compression` or `checkpoint_timeout`. A [comparison on Magic Containers](../../test/tuning/README.md#wal_compression-and-checkpoint_timeout) looked for shorter write stalls:

- **`wal_compression` stays `off`.** With `zstd`, the change files are 43% smaller in normal operation, but the longest wait is not shorter. Directly after a load, it is longer: up to 17.1 seconds, and 10.8 without `zstd`.
- **`checkpoint_timeout` stays 5 minutes.** 15 minutes had no clear effect on the stalls.

A value in `POSTGRES_CONFIG` wins.

### In the image

**Active.** The supervisor gives `InitArgs(Fresh(...))` to `initdb` when it creates a database:

- The size is the complete size of the mounted volume. Without a volume, the values of `initdb` stay. gVisor hides that a volume is missing, and shows the disk of the host. So a size above 100 GB, the largest volume, counts as no volume.
- The names of the administrator come from `POSTGRES_CONFIG` and the command. If `Assigned` cannot read `POSTGRES_CONFIG`, for example because of an `include`, the values of `initdb` stay.

`checkpoint_warning` is 0, for new and existing databases. Postgres otherwise advises a larger `max_wal_size` during each fast load. This default comes before the file on the volume, so each value of the administrator wins. `pg_stat_checkpointer` still counts the checkpoints.

`TestLimitsOfNewDatabase`, `TestNoAdviceAboutLimits`, and `TestLimitsStay` in [test/image](../../test/image/limits_test.go) test this in the real image.

## Rules for the profiles

1. **Order:** put the text of `Render` before the file on the volume and before `POSTGRES_CONFIG`. The last value wins, so each value of the administrator wins, also from `ALTER SYSTEM` and from the command.
2. **Names:** give `Resolve` the names from the file on the volume, `postgresql.auto.conf`, `POSTGRES_CONFIG`, and the command. Some settings depend on each other, so one name removes its complete group. If `Assigned` returns an error, use no profile.
3. **New database:** `initdb` writes `max_connections`, `shared_buffers`, `max_wal_size`, and `min_wal_size` into the file on the volume. With 1 MB change files, `max_wal_size` is only 64 MB. These lines win too. So remove them directly after `initdb`, and only then. The exception is `Fresh`: it replaces the last two in `initdb` itself.
4. **Existing database:** never remove a line. An app can need its 100 connections.
5. **Restore:** use no profile until the replay is complete. If `max_connections` is lower than in the source, Postgres stops with `insufficient parameter settings`. A test shows this. `hot_standby = off` also prevents it.
6. **Quota:** call `Detect(os.ReadFile)` once at each start. Log its error, and continue with the limits that it returns.
7. **Explicit amount of CPU and memory:** it needs new settings, and `internal/settings` does not have them yet.
8. **Check:** `server.Check` must accept the complete configuration before the start. If it fails only with the profile, start without the profile.

Do not activate a profile before the acceptance below.

## Evidence

```sh
go run ./internal/tuning/cmd/tuning render -memory 1GB -cpu 1 -volume 20GB -segment 1MB
TUNING_DSN=... go run ./internal/tuning/cmd/tuning capture -volume 20GB > evidence.json
```

`capture` needs an administrator, and changes nothing. It writes the settings in effect and their source, the limits of the cgroup, the kernel, `/dev/shm`, and the differences to the profile. A fixed list of names keeps secrets out. If a setting that protects the data is not on, it fails: do not measure such a database. `timings` is always `not measured`.

### Local result

`postgres:19-trixie` (19.0), `runc`, cgroup v2:

- Postgres accepts all four profiles, and uses each value.
- `capture` finds the memory and CPU limits of the container.
- 17 sessions that sort at the same time in 512 MB, and 37 in 1 GB, run without a kill. This is one small load, and not a proof.
- There are no local timings: other tests used the computer at the same time. They would not be evidence for gVisor anyway.

## Acceptance on Magic Containers

**State: the facts of the platform are known. No profile ran there.** The costs, the names, and the cleanup follow [test/platform](../../test/platform/README.md).

### What the platform shows

Measured in region DE, with an earlier version of the image and `bunny apps exec … -- bash -c`. One app had one container, and one had two.

| Question | Command | Result |
|---|---|---|
| What are the limits? | `cat /sys/fs/cgroup/cpu/cpu.cfs_{quota,period}_us /sys/fs/cgroup/memory/memory.limit_in_bytes` | cgroup v1. `800000` / `100000` = 8 CPUs, and `34359738368` = 32 GiB. `nproc` is 8, `MemTotal` is 32 GiB. `Detect` reads a copy of these files correctly. |
| For the container or the instance? | A loop on 8 threads for 8 s, in one container and then in both | **For the instance.** Each container shows the complete limit, but both share it: 4.49 million loops/s alone, and 2.50 + 2.12 million together. `MemTotal` and `MemFree` are the same in both, and 1 GiB in one container lowers `MemFree` of both. So half of the quota is correct for a second container in the app. Nobody tested the kill at the memory limit. |
| How large is `/dev/shm`? | `df -B1 /dev/shm` | `67108864` = 64 MB. **All containers of the instance share it.** So the parallel workers need a test before a profile uses them. |
| Where is `/tmp`? | `df -B1 /tmp`, `cat …/memory.usage_in_bytes` | In memory (`tmpfs`), separate for each container. 1 GiB there raises the memory of the container by 1 GiB. `df` shows 67 or 101 GB, above the limit of the instance. |
| How large is the volume? | `stat -f /var/lib/postgresql` | A volume of 1 GB has 235,607 blocks of 4,096 bytes = `965046272` bytes. So `statfs` gives the size of the volume, and `Fresh` can use it. |
| And without a volume? | The same, and `/proc/self/mountinfo` | **Only the size shows that the volume is missing.** `VOLUME` of the base image makes a temporary volume, and gVisor hides its name: the line is the same as for a real volume. `statfs` shows the disk of the host, 3.9 TB. So a gVisor mount above 1,000 GB counts as no volume. The supervisor gives `Fresh` no size above 100 GB, the largest volume. |
| How long is a clean stop? | See [test/platform/rpo](../../test/platform/rpo/README.md#facts-of-the-platform) | 30.0 s from SIGTERM to SIGKILL |

Then compare each profile with the present defaults. Use the same image digest, region, volume, and data. Change one group at a time, and do at least 5 runs for each side in a changing order. Save `evidence.json` before and after each run.

| Case | Measure | Pass |
|---|---|---|
| Writes at a fixed rate, with backups | p95 and p99, archive delay | Not worse than the defaults. The archive queue does not grow. |
| Reads, warm and cold | p95 and p99, throughput | Not worse than the defaults |
| Queries that sort and spill, with all connections | Most memory of the instance | Below 75% of the memory for the profile, and no kill |
| Clean stop under full load | Time until the end | Below 30 seconds in each run |
| Kill with the most change files | Time until the first query | Recorded, and accepted by a person |
| S3 away, then back | Free space, queue | The writes continue, and the queue becomes empty |
| Restore into an empty volume | Time, and the standard check | No lost row, and no `insufficient parameter settings` |

Also compare `io_method` (`worker`, `sync`), and for new databases 1, 2, and 4 MB change files. The profile does not recommend them. `checkpoint_timeout` of 15 minutes and `wal_compression` had [no clear gain](../../test/tuning/README.md#wal_compression-and-checkpoint_timeout). A profile becomes a default only if all its cases pass.
