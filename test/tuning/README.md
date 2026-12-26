# Comparison of `max_wal_size`

Gives the same load to disposable databases that differ only in the limit for the change files: 64 MB (the value of `initdb`), 256 MB, and 1 GB. It measures, and it changes no product part. The [result on Magic Containers](#result-on-magic-containers-25-december-2026) selected 128 MB. A later run compared [`wal_compression` and `checkpoint_timeout`](#wal_compression-and-checkpoint_timeout).

| Command | What it does |
|---|---|
| `compare local` | Makes, measures, and removes containers on this computer |
| `compare summary` | Writes the table again from a saved report |
| `compare workload` | Gives the load once to the new, empty server in `TUNING_DSN`. With `-part 1` or more, only updates of other rows. |
| `compare drain` | Waits until the archive of this server has all change files |
| `compare logs` | Counts the hints in an answer of the platform, and prints only numbers |

```sh
go run ./test/tuning/cmd/compare local -image postgres:19-trixie -device /dev/nvme0n1 -out report.json
```

`-device` is the disk of Docker. With it, each container reads and writes at most 10 MB/s, as a volume of Magic Containers does. Without it, there is no limit, and the times say little.

## One run

1. `initdb` with the options of the product and the limit. The run stops if a setting that protects the data is off, or if the limit is not in effect.
2. Load: 900,000 rows, about 570 MB of change files. This is above 539 MB, where a limit of 1 GB starts its first checkpoint.
3. 2,000 updates at 50 each second. The latency counts from the planned start.
4. Kill, and start with a cold cache. Each confirmed row and update must exist.
5. 2,000 updates of other rows while the archive fails, then the archive works again.
6. 2,000 more updates, and a clean stop.

Each round starts with a different limit. Only one database runs at a time.

## What the settings predict

Postgres starts a checkpoint at `max_wal_size / 1.9`. It writes the hint if two of these checkpoints are less than 30 seconds apart.

| `max_wal_size` | Checkpoint after | Hint above |
|---|---|---|
| 64 MB | 33 MB | 1.1 MB/s |
| 256 MB | 134 MB | 4.5 MB/s |
| 1 GB | 539 MB | 18 MB/s, more than a volume can write |

So 256 MB does not prevent the hint: a fast load still writes it. The image has `checkpoint_warning = 0`, so its log has no hint. This tool uses the official image, with 30 seconds.

## Local result, 25 December 2026

`postgres:19-trixie` (19.0, `sha256:a3b48114862b…`), `runc`, 1 CPU, 1 GB of memory, 10 MB/s for reads and writes, 3 rounds, 9 databases. No run lost a confirmed row or update. The raw numbers are in [testdata](testdata/local-2026-12-25.json).

| Median (smallest to largest) | 64MB | 256MB | 1GB |
|---|---|---|---|
| Load: seconds | 399 (396 to 403) | 263 (259 to 264) | 210 (206 to 216) |
| Load: change files, MB | 1621 (1619 to 1630) | 1048 (1026 to 1049) | 591 (586 to 622) |
| Load: complete pages in them | 175858 (175449 to 177198) | 71503 (46042 to 71625) | 4143 (4103 to 4170) |
| Load: requested checkpoints | 45 | 7 | 1 |
| Load: most in `pg_wal`, MB | 76 (75 to 78) | 260 (260 to 263) | 586 (580 to 616) |
| Updates: change files, MB | 87.7 (87.5 to 108) | 17.0 (16.9 to 50.5) | 59.9 (22.0 to 69.0) |
| Updates: requested checkpoints | 2 (2 to 3) | 0 | 0 |
| Updates: p50, ms | 2.6 (2.6 to 2.8) | 2.4 (2.3 to 2.4) | 2.6 (2.5 to 2.9) |
| Updates: p95, ms | 353 (323 to 353) | 3.1 (3.1 to 1888) | 3804 (98.4 to 7065) |
| Updates: p99, ms | 469 (404 to 555) | 1059 (961 to 2549) | 4619 (688 to 7569) |
| Updates: longest, ms | 609 (605 to 734) | 1453 (1337 to 2947) | 5098 (928 to 7887) |
| Timed checkpoints, load and updates | 0 | 0 | 0 |
| Hints in the log | 47 (47 to 48) | 1 | 0 |
| Kill: replayed, MB | 32.3 (30.5 to 64.2) | 126 (125 to 130) | 657 (651 to 660) |
| Kill: replay, seconds | 5.5 (5.3 to 9.9) | 18.2 (17.9 to 18.4) | 107 (106 to 107) |
| Kill: until the first query, seconds | 8.0 (8.0 to 15.1) | 30.1 (30.0 to 30.2) | 126 (125 to 126) |
| Outage: change files, MB | 33.2 (33.1 to 33.4) | 26.3 (26.0 to 26.3) | 28.4 (28.4 to 28.5) |
| Outage: most files that wait | 33 | 26 (26 to 27) | 29 |
| Outage: most in `pg_wal`, MB | 64 | 256 | 658 (652 to 661) |
| Outage: `pg_wal` after it, MB | 64 | 256 | 658 (652 to 661) |
| Clean stop, seconds | 3.3 (3.2 to 3.4) | 5.3 (5.0 to 5.4) | 5.3 (5.3 to 5.5) |

What this shows:

- **64 MB costs the most writes.** The load wrote 1,621 MB of change files, and 1,048 MB with 256 MB. The difference is complete pages, which Postgres writes after each checkpoint. The load was a third faster with 256 MB.
- **256 MB is not better everywhere.** The start after a kill took 30 seconds, and 8 with 64 MB. The p99 of the updates was higher: 1,059 ms, and 469 ms.
- **1 GB is too much for a default now.** The start after a kill took 126 seconds. The replay read about 6 MB/s. The p99 was the highest, 4.6 seconds.
- **`pg_wal` keeps its size.** After the load, it stays near the limit. So the limit is space that the volume always needs.

What this does not show:

- It is `runc` on a fast local disk with a limit, and not gVisor on a volume of the platform.
- The latency depends on where the 40 seconds of updates fall between two checkpoints. With 256 MB, no new checkpoint started in them. So do not use p95 and p99 to select a limit.
- The outage was short: at most 33 files waited, and the guard of the image was not a part of it.
- The archive command accepts each file at once. There was no backup, and no S3.
- Each phase is shorter than `checkpoint_timeout`, so there was no timed checkpoint.
- In round 3, the computer was busier during the end of 64 MB and all of 256 MB. `busy` in the report has the load.

## Evidence from the logs of an app

A log can contain passwords. So the answer goes only through a pipe, and never into a file or a terminal. Do not use `-v`: the CLI then writes more about the request.

```sh
set -eu -o pipefail
APP=...   # the exact ID from the record of the run
NAME=...  # the exact name from the same record
[[ "$APP" =~ ^[A-Za-z0-9]+$ ]]

# Prints only "true". Stop if the app is not yours.
bunny api GET "/mc/apps/$APP" --profile default --output json 2>/dev/null |
  jq -e --arg id "$APP" --arg name "$NAME" '.id == $id and .name == $name'

bunny api GET "/mc/apps/$APP/logs?search=max_wal_size&limit=20" --profile default --output json 2>/dev/null |
  go run ./test/tuning/cmd/compare logs -limit 20 > hints.json
```

`hints.json` has only `matches`, `hints`, `limit`, `capped`, `seconds`, and `per_minute`.

- **`capped: true` means "at least".** 20 matches with a limit of 20 are not a total. Use `per_minute`, which comes from the times in the log lines.
- If the answer is not JSON, the command fails. It never reports this as zero hints, and never shows the text.
- If `matches` is above zero and `seconds` is zero, the lines have no time that the command knows. Then there is no rate.
- Nobody ran this command against the platform. Its tests use invented answers.

For the totals, use the database and not the log:

```sql
select num_timed, num_requested, stats_reset from pg_stat_checkpointer;
```

The database `y6wZtnUnXhlOpT3` had 326 requested and 0 timed checkpoints in one sample, and 20 hints in the newest 20 matches over about 3 minutes. That is about 6 or 7 each minute. This comes from the person who read it, and not from this tool.

## Result on Magic Containers, 25 December 2026

**Decision: `max_wal_size` is 128 MB for a new database on a volume of 4 GB or more.** 256 MB failed for the p95 and p99 of the updates.

Image `e8159a0` (`sha256:21dd4f0cb9e0…`, Postgres 19.0), gVisor, region SE, a storage zone in SE with the HDD tier, and a new 10 GB volume for each of the 12 databases. The SSD tier exists only in DE. The container saw 8 CPUs and 32 GB of memory, and used 128 MB of `shared_buffers`. No run lost a confirmed row or update. The raw numbers are in [testdata](testdata/platform-2026-12-25.json).

Rounds 1 to 3 compared 64 MB and 256 MB. After 256 MB failed, rounds 4 to 6 compared 64 MB and 128 MB. The two apps of a round ran at about the same time.

| Median (smallest to largest) | 64MB | 128MB | 256MB |
|---|---|---|---|
| Load: seconds | 335 (307 to 365) | 252 (239 to 267) | 222 (209 to 223) |
| Load: change files, MB | 1097 (991 to 1166) | 976 (955 to 988) | 874 (835 to 878) |
| Load: complete pages in them | 68938 (59726 to 86938) | 62340 (49448 to 66719) | 47990 (41845 to 48526) |
| Load: requested checkpoints | 18 (16 to 23) | 11 (11 to 13) | 6 (5 to 6) |
| Load: most in `pg_wal`, MB | 137 (119 to 145) | 173 (147 to 184) | 267 (264 to 290) |
| Updates: change files, MB | 461 (308 to 488) | 481 (311 to 510) | 444 (424 to 451) |
| Updates: requested checkpoints | 12 (9 to 13) | 7 (5 to 7) | 3 |
| Updates: p50, ms | 1.7 (1.3 to 1.8) | 1.7 (1.4 to 1.8) | 1.4 (1.4 to 1.8) |
| Updates: p95, ms | 4869 (2055 to 6910) | 5557 (3295 to 6412) | 12890 (12820 to 16178) |
| Updates: p99, ms | 7994 (3766 to 10160) | 8276 (7193 to 9109) | 18258 (17595 to 23423) |
| Updates: longest, ms | 10003 (4967 to 12348) | 9357 (9147 to 10830) | 20554 (19033 to 25344) |
| Timed checkpoints, load and updates | 0 | 0 | 0 |
| Hints in the log | 27.5 (26 to 34) | 16 (13 to 18) | 0 |
| Kill: replayed, MB | 64.5 (52.4 to 77.7) | 127 (104 to 135) | 206 (206 to 206) |
| Kill: replay, seconds | 0.2 (0.2 to 0.3) | 0.5 (0.4 to 0.5) | 0.8 (0.8 to 0.9) |
| Kill: until the first query, seconds | 7.3 (1.6 to 8.9) | 2.0 (1.8 to 2.2) | 2.5 (2.5 to 2.7) |
| Outage: change files, MB | 210 (208 to 219) | 195 (187 to 197) | 167 (166 to 168) |
| Outage: most files that wait | 210 (208 to 219) | 195 (187 to 197) | 167 (165 to 180) |
| Outage: most in `pg_wal`, MB | 211 (209 to 220) | 196 (188 to 198) | 258 |
| Outage: `pg_wal` after it, MB | 64.0 (64.0 to 64.0) | 128 | 256 |
| Clean stop, seconds | 5.0 (4.9 to 5.5) | 5.5 (5.3 to 6.1) | 5.5 (5.5 to 6.0) |
| Load: longest wait for the archive, seconds | 12.2 (10.9 to 18.6) | 14.7 (14.0 to 16.3) | 21.7 (21.0 to 32.5) |
| Updates: longest wait for the archive, seconds | 9.4 (8.7 to 10.7) | 11.3 (11.2 to 13.5) | 21.3 (20.0 to 23.4) |
| Outage: until the archive has all files, seconds | 61.5 (53.9 to 62.3) | 60.4 (59.1 to 62.4) | 57.1 (54.5 to 61.2) |
| Outage: smallest free space, MB | 8100 (8091 to 8102) | 8114 (8113 to 8122) | 8051 (8050 to 8051) |
| Kill: with the wait for the platform, seconds | 33.6 (21.1 to 60.5) | 43.4 (39.8 to 63.5) | 50.5 (42.0 to 55.6) |
| Almost full volume: waiting files at the gap, MB | 806 (806 to 807) | 807 | 829 (826 to 830) |
| Almost full volume: free space at the gap, MB | 930 (930 to 931) | 930 (929 to 930) | 906 (905 to 908) |

The rows "Almost full volume" are a separate step: the test filled the volume and closed S3, until the image gave up changes. In the outage before it, no app gave up changes.

### Each round

| Limit | Round | Load: change files, MB | Load: requested checkpoints | Updates: requested checkpoints | p95, s | p99, s | Kill: start of Postgres to first query, s | Kill to first query, s | Clean stop, s | Longest wait for the archive, s | Outage: smallest free space, MB | Gap: waiting files, MB | Gap: after, s |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| 64MB | 1 | 1119 | 23 | 12 | 4.1 | 6.1 | 6.6 | 32.6 | 5.4 | 8.7 | 8098 | 807 | 208 |
| 64MB | 2 | 997 | 17 | 13 | 6.9 | 10.1 | 8.0 | 25.9 | 4.9 | 10.7 | 8101 | 806 | 211 |
| 64MB | 3 | 1166 | 19 | 9 | 2.1 | 3.8 | 1.6 | 60.5 | 4.9 | 8.8 | 8100 | 807 | 208 |
| 64MB | 4 | 991 | 16 | 12 | 5.7 | 9.2 | 1.7 | 34.7 | 4.9 | 9.2 | 8102 | 806 | 206 |
| 64MB | 5 | 1087 | 18 | 10 | 2.9 | 6.8 | 8.1 | 39.6 | 5.0 | 10.6 | 8100 | 807 | 211 |
| 64MB | 6 | 1108 | 18 | 12 | 5.7 | 10.2 | 8.9 | 21.1 | 5.5 | 9.5 | 8091 | 806 | 206 |
| 128MB | 4 | 955 | 11 | 7 | 5.6 | 8.3 | 2.2 | 39.8 | 5.3 | 11.3 | 8113 | 807 | 199 |
| 128MB | 5 | 976 | 13 | 7 | 6.4 | 9.1 | 1.8 | 63.5 | 6.1 | 13.5 | 8114 | 807 | 198 |
| 128MB | 6 | 988 | 11 | 5 | 3.3 | 7.2 | 2.0 | 43.4 | 5.5 | 11.2 | 8122 | 807 | 204 |
| 256MB | 1 | 878 | 6 | 3 | 12.9 | 17.6 | 2.5 | 50.5 | 6.0 | 21.3 | 8050 | 830 | 192 |
| 256MB | 2 | 874 | 6 | 3 | 12.8 | 18.3 | 2.5 | 55.6 | 5.5 | 20.0 | 8051 | 826 | 192 |
| 256MB | 3 | 835 | 5 | 3 | 16.2 | 23.4 | 2.7 | 42.0 | 5.5 | 23.4 | 8051 | 829 | 192 |

### The rule

| Question | 128 MB | 256 MB |
|---|---|---|
| Fewer change files than 64 MB | Yes, 4 to 11% in each round | Yes, 12 to 28% in each round |
| Clean stop below 30 seconds | Yes, 6.1 at most | Yes, 6.0 at most |
| Start of Postgres after a kill below 60 seconds | Yes, 2.2 at most | Yes, 2.7 at most |
| Gives up changes not earlier | Yes, with the same amount that waits | Yes, with a larger amount that waits |
| p95 and p99 not clearly worse | Yes: better in rounds 4 and 6, worse in round 5 | **No: 2 to 8 times worse in each round** |

- **The platform needs most of the time after a kill.** It started the container again after 12 to 62 seconds. With this wait, one start with 64 MB and one with 128 MB took more than 60 seconds. The limit does not change this wait.
- **Seconds until the gap are not the rule.** With a larger limit, the same test writes faster, so it fills the volume 2 to 19 seconds earlier than with 64 MB.
- **During the blocked storage, 256 MB had the best p95 and p99.** The updates of the rule start directly after the load. The [cause of the long stalls](#cause-of-the-long-write-stalls-25-december-2026) is autovacuum after the load.

### What this does not show

- It is the image `e8159a0` with `POSTGRES_CONFIG`. An image that selects the limit itself had [one run](#one-run-of-the-candidate-25-december-2026).
- One region, one day, one load, and at most two apps at the same time. Some apps shared a computer.
- The kill ends only Postgres. A lost computer or volume is a different test.
- The start after a kill was probably not with a cold cache: the replay needed less than 1 second for up to 206 MB. On a different computer, it can be slower.

### Repeat it

The driver is not in the repository. A copy is in the evidence of the runs `886f2000` and `c14bb5b0`, in `~/.local/state/magic-postgres-tuning/runs`. For each database:

1. Set the limit in `POSTGRES_CONFIG`, and add `checkpoint_warning = 30s` for an image after `e8159a0`. Turn the backups on, with a separate name.
2. Copy the static program `compare` through the zone into the container, and compare its checksum.
3. `compare workload -updates 15000` gives the load, and then 5 minutes of updates.
4. Kill Postgres during `compare workload -part 1`, when the changes after the last checkpoint reach 80% of the limit.
5. Close the name of S3 in `/etc/hosts` during `compare workload -part 2`. Open it, and wait with `compare drain`.
6. Send SIGTERM during `compare workload -part 3`.
7. Fill the volume to 1 GB above the limit of the guard, close S3 again, and write until the journal has a gap.

## Cause of the long write stalls, 25 December 2026

**The kernel writes the data files late and in large parts, and the commits wait behind them. No setting of Postgres prevents this in gVisor. So no default changed.**

Image `e8159a0`, gVisor, region SE, new 10 GB volumes, `max_wal_size` 128 MB, 900,000 rows, then 15,000 updates at 50 each second. 12 databases, at most 4 at the same time. Runs `96376ce5` and `2fe8305a`.

| Median (smallest to largest) | Databases | p50, ms | p95, ms | p99, ms | Longest, ms |
|---|---|---|---|---|---|
| Directly after the load, backups on | 2 | 1.7 (1.6 to 1.8) | 4453 (3486 to 5420) | 8011 (7844 to 8177) | 9864 (9447 to 10282) |
| Directly after the load, backups off | 2 | 1.8 (1.7 to 1.9) | 5945 (5193 to 6697) | 9164 (8274 to 10053) | 10762 (9430 to 12093) |
| After a pause of 10 minutes, backups on | 4 | 1.5 (1.2 to 1.5) | 2.9 (2.2 to 3.2) | 1377 (1285 to 1499) | 2762 (2483 to 3167) |
| After a pause of 10 minutes, backups off | 4 | 1.5 | 4.4 (2.7 to 7.5) | 1450 (1294 to 1535) | 2668 (2521 to 3408) |

In 2 of the 4 databases of each pause row, the first updates already ran directly after the load.

### The archive is not the cause

With backups, the stalls are not longer than without them. The difference between two databases is up to 0.9 s, so this comparison alone cannot show 100 ms. But no stalled update waited for the archive: in 14,800 samples of updates above 100 ms, no wait event belongs to it.

### The cause

- **The updates wait for the fsync of the change files.** 94% of these samples are `LWLock:WALWrite` or `IO:WalSync`: one session waits for the disk, and all others wait for this session. A separate program, which writes 8 KB and calls fsync each second, stalls at the same time. So the volume is busy, and not Postgres.
- **After a pause:** the stalls start only when Postgres begins to write data files, about 100 seconds after the start, for the next checkpoint. Then they come about each 30 seconds. Before that, there is none. 30 seconds is the age at which Linux normally writes changed pages. Nobody can read the setting of the host. The checkpoint gives about 0.7 MB each second to the kernel, so about 20 MB come together. A volume needs 2 seconds for them.
- **`checkpoint_flush_after` has no effect in gVisor.** It must start this write early, with `sync_file_range`. A test wrote 40 MB, waited 8 seconds, and measured the fsync: 4.1 s without the call, and 4.1 s with it, in 4 of 4 apps. The [source of gVisor](https://github.com/google/gvisor/blob/master/pkg/sentry/syscalls/linux/sys_sync.go) ignores the call too.
- **Directly after a load:** autovacuum reads and changes the complete new table. The change files then grow by up to 8 MB each second, so checkpoints follow each other. Autovacuum ended 32 to 117 seconds after the load. Until then, 32 to 42% of the samples had a stalled update, and 4 to 6% after it.

### The settings

Two databases, each with all four cases one after the other, in opposite order. Each case starts directly after a checkpoint.

| Case | p95, ms | p99, ms | Longest, ms |
|---|---|---|---|
| Defaults | 2.8 and 2.2 | 1571 and 667 | 2621 and 1401 |
| `checkpoint_flush_after = 0` | 2.7 and 3.0 | 1535 and 1270 | 3295 and 2520 |
| `checkpoint_completion_target = 0.5` | 2.9 and 2.6 | 1856 and 2070 | 4404 and 4173 |
| Defaults, and **one fsync of the table and its indexes each second** | 2.0 and 2.2 | **3 and 28** | **108 and 191** |

The last case is not a setting. A loop with `sync -d` ran beside Postgres. It proves the cause: if the kernel gets no time to collect pages, there is no stall above 0.2 s.

Two more databases had `autovacuum_vacuum_cost_delay = 20ms` directly after the load: p95 3.8 and 5.2 s, longest 10.0 and 11.3 s. This is not better.

Not compared, because they do not fit the cause: `wal_buffers`, `io_method`, and the number of upload processes. They do not change when the kernel writes the data files.

**Decision:** this release accepts the stalls as a [documented limit](../../docs/what-works.md#operation). The image does not call fsync itself, because this can hide a disk error from Postgres. It is on the list for the next release.

### What this does not show

- One region, one day, one load, and the old image. All databases of the second run were on one computer.
- The loop did not run during or directly after a load.
- The settings that show the times of the I/O were on, and the recorder asked Postgres 5 times each second.

The driver `driver.py`, the records and the analysis are in the `evidence` folders of the two runs, in `~/.local/state/magic-postgres-tuning/runs`.

## One run of the candidate, 25 December 2026

Image `sha256:f9a7b161…` with its default settings, gVisor, region SE, a 20 GB volume, and backups on. Run `35176a5b`, with 900,000 rows, and then 50 updates each second.

- **Longest wait of an update:** 10.0 seconds directly after the load, and 8.4 seconds in the next 30 minutes. The 8.4 seconds came during an automatic `ANALYZE`, 14 minutes after the load. **They are above the documented 4 seconds.**
- **Archive:** a change file waited 13.4 seconds at most. No slow write waited for the archive.
- **Replay:** 3,034 change files needed 633 seconds, 0.21 seconds each on average. 68 of 3,033 intervals were above the limit of 0.5 seconds, and the longest was 15.5 seconds. The cause is not known.

This is one database on one day. It has no comparison with a different limit, and no crash.

## `wal_compression` and `checkpoint_timeout`

**Decision: both defaults stay.**

| Setting | Decision | Why |
|---|---|---|
| `wal_compression` | Keep `off` | In normal operation, p95 and p99 are shorter, but the longest wait is not. Directly after a load, p99 and the longest wait are longer, up to 17.1 seconds. This is above the [documented](../../docs/what-works.md#write-times) 16 seconds. |
| `checkpoint_timeout` | Keep 5 minutes | No clear effect on the stalls. |

The rule: a default changes only if the stalls are shorter by clearly more than the difference between two equal databases.

The image is the one of the [run above](#one-run-of-the-candidate-25-december-2026), with gVisor, region SE, new 10 GB volumes, and backups on. There were two runs. In each run, each case had 3 new databases. One database of each case ran at the same time, and each round started with a different case. The raw numbers are in [testdata](testdata/settings.json).

| Run | Phase | What it does |
|---|---|---|
| 1 | Load | 900,000 rows |
| 1 | After the load | 50 updates each second, for 5 minutes |
| 1 | Normal | 50 updates each second, for 17 minutes, after `ANALYZE` and a checkpoint |
| 2 | Slow | The same load, a checkpoint, and 3 updates each second: 13 minutes as a warm-up, and then 32.5 minutes without a break. The table shows the 32.5 minutes. |
| 2 | Kill | During updates, about 103 MB after the last checkpoint |

At 50 updates each second, the size of the change files starts each checkpoint before the 5 minutes end. So only the slow phase shows checkpoints that the time starts. With 15 minutes, two of them start and end in this phase.

After the kill, the test compared each confirmed update by the ID of its row, and also the text of the row. The first run also had a kill, but it compared only totals. So the table does not have it.

| Median (smallest to largest) | Defaults | `wal_compression = zstd` | `checkpoint_timeout = 15min` | Both |
|---|---|---|---|---|
| Load: seconds | 281 (254 to 289) | 235 (228 to 243) | 258 (258 to 284) | 231 (226 to 237) |
| Load: change files, MB | 1024 (944 to 1048) | 824 (799 to 825) | 964 (942 to 1024) | 792 (788 to 817) |
| Load: longest wait for the archive, seconds | 15.2 (14.7 to 15.8) | 16.5 (16.2 to 18.1) | 16.6 (14.8 to 17.9) | 16.4 (15.3 to 17.2) |
| After the load: p95, ms | 4925 (2732 to 6114) | 4969 (1771 to 8186) | 4932 (1693 to 6221) | 5292 (3728 to 9465) |
| After the load: p99, ms | 7277 (7245 to 8915) | 12216 (10858 to 15780) | 8374 (6603 to 8470) | 12207 (9074 to 14443) |
| After the load: longest, ms | 9673 (8711 to 10793) | 14367 (13280 to 17135) | 9592 (8559 to 9971) | 14547 (10776 to 17138) |
| After the load: change files, MB | 272 (268 to 480) | 199 (155 to 218) | 482 (261 to 483) | 257 (174 to 269) |
| After the load: checkpoints, by size | 4 (4 to 6) | 3 (2 to 3) | 6 (4 to 7) | 3 (3 to 4) |
| After the load: checkpoints, by time | 0 | 0 | 0 | 0 |
| After the load: longest wait for the archive, seconds | 12.1 (11.3 to 12.9) | 15.7 (14.8 to 18.6) | 10.7 (6.3 to 11.5) | 15.8 (13.6 to 16.0) |
| Normal: p95, ms | 12.3 (9.1 to 13.8) | 2.6 (2.6 to 2.7) | 11.3 (5.5 to 11.9) | 2.9 (2.7 to 3.2) |
| Normal: p99, ms | 1410 (1331 to 1418) | 984 (885 to 995) | 1355 (1276 to 1414) | 963 (927 to 1015) |
| Normal: longest, ms | 3091 (3066 to 3099) | 3224 (2864 to 3370) | 2933 (2811 to 2955) | 2833 (2699 to 3406) |
| Normal: change files, MB | 567 (567 to 572) | 325 | 570 (567 to 573) | 327 (325 to 329) |
| Normal: checkpoints, by size | 8 | 4 | 8 | 4 |
| Normal: checkpoints, by time | 0 | 0 | 0 | 0 |
| Normal: longest wait for the archive, seconds | 3.4 (3 to 9.4) | 6.2 (3.6 to 9.1) | 8.9 (3.8 to 9) | 3.7 (3.3 to 8.7) |
| Normal: CPU of Postgres, seconds | 47.0 (46.7 to 47.3) | 49.4 (48.9 to 49.5) | 46.7 (45.9 to 47.9) | 47.6 (47.5 to 47.6) |
| Normal: CPU of the other processes, seconds | 20.8 (19.9 to 24.3) | 11.4 (11.1 to 13.2) | 21.0 (20.5 to 23.6) | 12.5 (11.1 to 12.5) |
| Slow: p95, ms | 2.3 (2.1 to 2.4) | 2.5 (2.4 to 19.4) | 15.7 (2.2 to 19.3) | 15.7 (2.2 to 16.4) |
| Slow: p99, ms | 3.7 (2.9 to 14.5) | 15.1 (2.9 to 21.4) | 17.5 (4 to 22.4) | 20.3 (2.7 to 22.9) |
| Slow: longest, ms | 26.8 (26.5 to 43.2) | 35.5 (32.3 to 65.9) | 38.8 (28.3 to 135) | 45.0 (34.7 to 54.4) |
| Slow: change files, MB | 102 | 66.1 (66.1 to 66.2) | 85.0 (84.9 to 85.0) | 65.6 (65.4 to 65.8) |
| Slow: checkpoints, by size | 0 | 0 | 0 | 0 |
| Slow: checkpoints, by time | 7 | 7 | 3 | 3 |
| Slow: checkpoints, complete | 6 | 6 | 2 | 2 |
| Slow: longest wait for the archive, seconds | 1.5 (1.3 to 8.7) | 1.9 (1.4 to 5.4) | 1.6 (1.4 to 1.6) | 1.5 (1.4 to 1.6) |
| Slow: CPU of Postgres, seconds | 24.4 (24.2 to 24.7) | 23.2 (22.0 to 23.3) | 27.9 (26.9 to 30.9) | 26.8 (25.3 to 27.7) |
| Slow: CPU of the other processes, seconds | 6.5 (5.8 to 6.5) | 5.3 (4.8 to 5.8) | 5.4 (5.4 to 6.4) | 4.6 (4 to 6.2) |
| Kill: replay, seconds | 0.41 (0.4 to 0.43) | 0.88 (0.87 to 0.97) | 0.41 (0.4 to 0.42) | 0.9 (0.89 to 0.93) |
| Kill: start of Postgres to first query, seconds | 0.15 (0.1 to 5.7) | 0.06 (0.05 to 0.14) | 0.11 (0.03 to 0.16) | 0.1 (0.08 to 3.5) |
| Kill: kill to first query, seconds | 60.3 (31.4 to 66.2) | 36.2 (36.0 to 47.5) | 28.6 (19.1 to 54.8) | 41.9 (38.9 to 55.7) |
| Confirmed rows that are compared | 15707 (15705 to 15708) | 21474 (21457 to 24572) | 15715 (15706 to 15723) | 21613 (21611 to 21774) |
| Confirmed rows that are lost | 0 | 0 | 0 | 0 |

"By size" means that `max_wal_size` started the checkpoint. The other processes are those of the image, for example the upload. The test tools are not a part of them.

### What this shows

- **`zstd` makes the change files 43% smaller in normal operation, and 20% smaller during a load.** Postgres used 5% more CPU, and the other processes of the image used 45% less.
- **`zstd` moves the stalls, and does not remove them.** In normal operation, p99 fell from 1.4 to 1.0 seconds in each round. After a load, all 6 databases with `zstd` had a higher p99 than all 6 without it. Most of them also had fewer checkpoints. A larger `max_wal_size` also gave fewer checkpoints and a higher p99 after a load. This is probably the cause, but no test proves it.
- **`checkpoint_timeout` does nothing at 50 updates each second.** The size starts each checkpoint there. The longest wait was 0.16 seconds shorter, and two equal databases differ by 0.14 seconds.
- **If the time starts the checkpoints, there is no stall to remove.** In the slow phase, no update waited longer than 0.14 seconds, with 5 and with 15 minutes. 15 minutes made the change files 17% smaller, and `zstd` 35%.
- **No confirmed update is lost.** The test compared 226,765 confirmed updates of 12 databases after a kill.
- **The limits are kept in all cases.** The archive waited 18.6 seconds at most, and the limit is 60. Postgres answered 5.7 seconds after its start at most, and the limit is 60.

### The compression methods

The image has `pglz`, `lz4` and `zstd`. One local run for each, with `runc`, 1 CPU, 1 GB of memory, and no limit for the disk. 15,000 updates after a checkpoint:

| Method | Change files, MB | CPU of the container, seconds |
|---|---|---|
| `off` | 191 | 4.9 |
| `pglz` | 183 | 8.8 |
| `lz4` | 175 | 5.4 |
| `zstd` | 111 | 6.6 |

So only `zstd` was in the live cases. The rows contain hexadecimal text. Other data compresses differently.

### What this does not show

- One region, one day, and one kind of load. The four databases of a round were on one computer.
- A recorder asked Postgres 5 times each second, and the settings that show the times of the I/O were on.
- `zstd` with a smaller `max_wal_size` was not a case.
- The CPU during and directly after the load is not in the table. Its counter jumped in some databases.
- The kill ends only Postgres. Most of the time until the first query is the wait for the platform, and it took up to 66 seconds.

The driver is not in the repository.
