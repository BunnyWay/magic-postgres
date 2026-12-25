# Comparison of `max_wal_size`

Gives the same load to disposable databases that differ only in the limit for the change files: 64 MB (the value of `initdb` now), 256 MB, and 1 GB. It measures. It does not select an optimum, and it changes no product part.

| Command | What it does |
|---|---|
| `compare local` | Makes, measures, and removes containers on this computer |
| `compare summary` | Writes the table again from a saved report |
| `compare workload` | Gives the load once to the new, empty server in `TUNING_DSN` |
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

## Next comparison on Magic Containers

**State: not run.** The budget, the names, and the cleanup follow [test/platform](../platform/README.md). Do not use an app that does other work.

1. Make one app for each limit, one after the other: the same image digest, region, CPU, memory, and volume size, and a new empty volume. Set both limits in `POSTGRES_CONFIG`: `max_wal_size = 64MB` and `min_wal_size = 5MB`, then `256MB` and `64MB`, then `1GB` and `256MB`. Add `checkpoint_warning = 30s`, because the image writes no hints without it.
2. Turn the backups on, with a separate place for each app.
3. Run `compare workload` from a second container in the same app, and save its output. It refuses a server that is not new.
4. Save the counts from the log, and the counters of `pg_stat_checkpointer`.
5. Kill the database during the updates. Record the time until the first query.
6. Block the storage for a fixed time during the updates. Record the smallest free space, the queue, and each message of the guard.
7. Stop the app cleanly during the updates. Record the time.
8. Do 3 rounds or more, each with a different first limit. Remove each app and volume before the next one.

| Question | 256 MB can become the default if |
|---|---|
| Change files and hints | Fewer than with 64 MB in each round |
| p95 and p99 of the updates | Not worse than with 64 MB |
| Start after a kill | A person accepts the longest time |
| Clean stop | Below 30 seconds in each run |
| Storage away | The guard starts at the same free space, and gives up no changes earlier than with 64 MB |

Use 1 GB only if it passes too, and if its gain over 256 MB is worth the longer start after a kill.
