# tuning

Recommends Postgres settings for a CPU and memory budget. **No other part uses it yet, and it changes nothing.** The values are careful assumptions. Nobody measured them on Magic Containers, so do not call them optimal.

| Part | Responsibility |
|---|---|
| `Detect` | The CPU and memory limits of the cgroup, v1 and v2. A value that it does not understand makes that resource unknown. |
| `Resolve` | The profile for a budget |
| `Render` | The lines for `postgresql.conf` |
| `Assigned`, `AssignedArgs` | The names that the administrator set |
| `Fresh`, `InitArgs` | The limits for the change files of a new database, as options for `initdb` |
| `capture` | A tool for tests: the settings that a running Postgres really uses |
| `cmd/tuning` | Shows a profile, and writes the evidence |

## Budget

| Known | Memory for the profile | CPU |
|---|---|---|
| Explicit budget | All of it | All of it |
| Only a quota | **Half**, because the quota can include the app | All of it |
| Explicit budget above the quota | As with only a quota | The quota |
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

- In the 1GB column, `shared_buffers`, `wal_buffers`, `work_mem`, `maintenance_work_mem`, `autovacuum_work_mem`, `max_connections`, and the parallel workers come from the research in `plans/gvisor-tuning.md`. All other values are derived.
- Parallel workers are also below the number of CPUs, so 1 CPU has none.
- `shared_buffers` stays at 256 MB. A clean stop writes it with 10 MB/s, so it needs up to 27 of the 30 seconds.
- `max_wal_size` is 1/16 of the volume, 1 GB at most. `min_wal_size` is a quarter of it. Without the size of the volume and of the change files, or on a volume below 2 GB, there is no recommendation.
- A test calculates that each profile fits into 75% of its memory. It assumes 5 MB for each connection. A query can use `work_mem` many times, so this is no guarantee.

It never recommends a value for `fsync`, `full_page_writes`, `synchronous_commit`, checksums, the archive, or the size of the change files.

## Change files of a new database

`Fresh` is the only part that can become active without a profile. It needs the size of the volume, and not the memory.

| Volume | `max_wal_size` | `min_wal_size` |
|---|---|---|
| Unknown, or below 4 GB | 64 MB, from `initdb` | 5 MB, from `initdb` |
| 4 GB to below 8 GB | 128 MB | 32 MB |
| 8 GB and more | 256 MB | 64 MB |

- **Only a new database.** The values go into `initdb --set`, which writes them into the file on the volume. A restore and an existing database never run `initdb`, so their file does not change.
- **The administrator wins.** `POSTGRES_CONFIG`, the command, and `ALTER SYSTEM` come later than this file. If one of them already has one of the two names, `Fresh` returns nothing.
- **The reserve stays.** The limit is at most 1/32 of the volume. This is less than half of the free space that the guard for an S3 outage protects. A test compares it with the guard.
- **256 MB is a careful start, and not an optimum.** `FreshMost` changes only after the comparison on Magic Containers. [test/tuning](../../test/tuning/README.md) has the local results and the next steps.

### Integration

`start.CreateDatabase` calls `server.Init`, and only for a new database. Give `Init` more options, and add them to its `initdb` command:

1. Only if a volume is mounted, read its complete size with `statfs`. Without a volume, use 0.
2. Collect the names with `Assigned(POSTGRES_CONFIG)` and `AssignedArgs(command)`. If `Assigned` returns an error, use no options.
3. Pass `InitArgs(Fresh(size, 1 MB, names))` to `Init`.

Test it in the real image: a new database has the values, each source of the administrator wins, and a restore and an existing volume keep their file byte for byte.

## Rules for the integration

1. **Order:** put the text of `Render` before the file on the volume and before `POSTGRES_CONFIG`. The last value wins, so each value of the administrator wins, also from `ALTER SYSTEM` and from the command.
2. **Names:** give `Resolve` the names from the file on the volume, `postgresql.auto.conf`, `POSTGRES_CONFIG`, and the command. Some settings depend on each other, so one name removes its complete group. If `Assigned` returns an error, use no profile.
3. **New database:** `initdb` writes `max_connections`, `shared_buffers`, `max_wal_size`, and `min_wal_size` into the file on the volume. With 1 MB change files, `max_wal_size` is only 64 MB. These lines win too. So remove them directly after `initdb`, and only then. The exception is `Fresh`: it replaces the last two in `initdb` itself.
4. **Existing database:** never remove a line. An app can need its 100 connections.
5. **Restore:** use no profile until the replay is complete. If `max_connections` is lower than in the source, Postgres stops with `insufficient parameter settings`. A test shows this. `hot_standby = off` also prevents it.
6. **Quota:** call `Detect(os.ReadFile)` once at each start. Log its error, and continue with the limits that it returns.
7. **Explicit budget:** it needs new settings, and `internal/settings` does not have them yet.
8. **Check:** `server.Check` must accept the complete configuration before the start. If it fails only with the profile, start without the profile.

Do not activate a profile before the acceptance below.

## Evidence

```sh
go run ./internal/tuning/cmd/tuning render -memory 1GB -cpu 1 -volume 20GB -segment 1MB
TUNING_DSN=... go run ./internal/tuning/cmd/tuning capture -volume 20GB > evidence.json
```

`capture` needs an administrator, and changes nothing. It writes the settings in effect and their source, the limits of the cgroup, the kernel, `/dev/shm`, and the differences to the profile. A fixed list of names keeps secrets out. If a setting that protects the data is not on, it fails: do not measure such a database. `timings` is always `not measured`.

### Local result, 24 December 2026

`postgres:19-trixie` (19.0), `runc`, cgroup v2:

- Postgres accepts all four profiles, and uses each value.
- `capture` finds the memory and CPU limits of the container.
- 17 sessions that sort at the same time in 512 MB, and 37 in 1 GB, run without a kill. This is one small load, and not a proof.
- There are no local timings: other tests used the computer at the same time. They would not be evidence for gVisor anyway.

## Acceptance on Magic Containers

**State: nothing here ran on the platform.** The budget, the names, and the cleanup follow [test/platform](../../test/platform/README.md).

First, find out what the platform shows. Stop if an answer is missing:

| Question | Pass |
|---|---|
| What is in `limits`? | The limits are those of the platform. The [documentation](https://bunny.net/docs/magic-containers/limits.md) says 8 CPUs and 32 GiB for each pod, or 1 CPU and 4 GiB for a trial. If the limits are zero or wrong, only an explicit budget is possible. |
| Is the quota for the container or for the pod? | Compare one container with two. For the container alone, half is too careful. |
| How large is `/dev/shm`? | Parallel queries use it. If it is too small, the parallel workers stay at 0. |
| Where are temporary files? | On the platform, `/tmp` uses memory. The files of Postgres must be on the volume. |

Then compare each profile with the present defaults. Use the same image digest, region, volume, and data. Change one group at a time, and do at least 5 runs for each side in a changing order. Save `evidence.json` before and after each run.

| Case | Measure | Pass |
|---|---|---|
| Writes at a fixed rate, with backups | p95 and p99, archive delay | Not worse than the defaults. The archive queue does not grow. |
| Reads, warm and cold | p95 and p99, throughput | Not worse than the defaults |
| Queries that sort and spill, with all connections | Most memory of the pod | Below 75% of the budget, and no kill |
| Clean stop under full load | Time until the end | Below 30 seconds in each run |
| Kill with the most change files | Time until the first query | Recorded, and accepted by a person |
| S3 away, then back | Free space, queue | The writes continue, and the queue becomes empty |
| Restore into an empty volume | Time, and the standard check | No lost row, and no `insufficient parameter settings` |

Also compare `io_method` (`worker`, `sync`), `checkpoint_timeout` (5, 15 minutes), and for new databases 1, 2, and 4 MB change files. The profile does not recommend them. A profile becomes a default only if all its cases pass.
