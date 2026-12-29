# WAL limits for new databases

The image selects limits for the write-ahead log (WAL) from the volume size.
The supervisor passes `InitArgs(Fresh(...))` to `initdb` only when it creates a database.
Existing databases and restores keep their configuration files.

| Volume | `max_wal_size` | `min_wal_size` |
|---|---|---|
| Unknown, below 4 GB, or above 100 GB | 64 MB, from `initdb` | 5 MB, from `initdb` |
| 4 GB to 100 GB | 128 MB | 32 MB |

The supervisor ignores sizes above 100 GB because gVisor can report the host disk when the volume is missing.
The limit uses at most 1/32 of the volume. A test checks that it leaves the reserve for an S3 outage.

`Assigned` reads setting names from `POSTGRES_CONFIG`. `AssignedArgs` reads them from the command.
If the administrator sets one WAL limit, `Fresh` leaves both defaults to `initdb`.
The supervisor also keeps these defaults if `Assigned` cannot read the configuration, for example with an `include` directive.
Administrator settings in `POSTGRES_CONFIG`, `ALTER SYSTEM`, and the command take precedence.

The [comparison on Magic Containers](../../test/tuning/README.md#result-on-magic-containers) shows higher p95 and p99 update latency with 256 MB than with 128 MB.

## Checkpoints and compression

The image sets `checkpoint_warning` to 0 for new and existing databases.
This suppresses advice to increase `max_wal_size` during a fast load. The administrator can override this setting.
`pg_stat_checkpointer` still counts checkpoints.

PostgreSQL keeps its defaults of `off` for `wal_compression` and 5 minutes for `checkpoint_timeout` unless the administrator changes them.
A [comparison on Magic Containers](../../test/tuning/README.md#wal_compression-and-checkpoint_timeout) shows no clear reduction in write stalls with `zstd` or a 15-minute timeout.

[Image tests](../../test/image/limits_test.go) check the WAL limits, administrator overrides, checkpoint warnings, and configuration after a restore.

## Benchmark measurements

The [comparison tool](../../test/tuning/README.md) uses `capture` to read PostgreSQL settings and check that data protection stays on.
`Detect` reads CPU and memory limits from Linux control groups (cgroup v1 and v2).
If it cannot read a limit, it reports that resource as unknown.

### What the platform shows

Measured in region DE, with an earlier version of the image and `bunny apps exec … -- bash -c`. One app had one container, and one had two.

| Question | Command | Result |
|---|---|---|
| What are the limits? | `cat /sys/fs/cgroup/cpu/cpu.cfs_{quota,period}_us /sys/fs/cgroup/memory/memory.limit_in_bytes` | cgroup v1. `800000` / `100000` = 8 CPUs, and `34359738368` = 32 GiB. `nproc` is 8, `MemTotal` is 32 GiB. `Detect` reads a copy of these files correctly. |
| For the container or the instance? | A loop on 8 threads for 8 s, in one container and then in both | **For the instance.** Each container shows the complete limit, but both share it: 4.49 million loops/s alone, and 2.50 + 2.12 million together. `MemTotal` and `MemFree` are the same in both, and 1 GiB in one container lowers `MemFree` of both. Nobody tested the kill at the memory limit. |
| How large is `/dev/shm`? | `df -B1 /dev/shm` | `67108864` = 64 MB. **All containers of the instance share it.** |
| Where is `/tmp`? | `df -B1 /tmp`, `cat …/memory.usage_in_bytes` | In memory (`tmpfs`), separate for each container. 1 GiB there raises the memory of the container by 1 GiB. `df` shows 67 or 101 GB, above the limit of the instance. |
| How large is the volume? | `stat -f /var/lib/postgresql` | A volume of 1 GB has 235,607 blocks of 4,096 bytes = `965046272` bytes. So `statfs` gives the size of the volume, and `Fresh` can use it. |
| And without a volume? | The same, and `/proc/self/mountinfo` | **Only the size shows that the volume is missing.** `VOLUME` of the base image makes a temporary volume, and gVisor hides its name: the line is the same as for a real volume. `statfs` shows the disk of the host, 3.9 TB. So a gVisor mount above 1,000 GB counts as no volume. The supervisor gives `Fresh` no size above 100 GB, the largest volume. |
| How long is a clean stop? | See [test/platform/rpo](../../test/platform/rpo/README.md#facts-of-the-platform) | 30.0 s from SIGTERM to SIGKILL |
