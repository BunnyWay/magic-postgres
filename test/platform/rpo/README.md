# Loss of writes after a crash on Magic Containers

How many confirmed writes does a sudden end of Postgres cost? The limit is 1 minute.

**State: 3 runs passed on Magic Containers with the candidate `10e3089`** (`sha256:f9a7b161…`), on 25 December 2026 in region DE. The two runs with the old image `e8159a0` are only a rehearsal.

| Run | Image | One order each | `-hold-seconds` | Lost window | Confirmed | Lost | Uncertain |
|---|---|---|---|---|---|---|---|
| `25acb416` | `10e3089` | 3 s | 0 | 25.2 s | 54 | 9 | 0 |
| `f2a8cedb` | `10e3089` | 3 s | 4 | 0.1 s | 56 | 1 | 0 |
| `bedd3e7f` | `10e3089` | 200 ms | 10 | 4.9 s | 836 | 25 | 0 |
| `484193aa` | `e8159a0` | 200 ms | 0 | 6.4 s | 786 | 32 | 0 |
| `e47c0081` | `e8159a0` | 3 s | 0 | 25.8 s | 54 | 9 | 0 |

Do not read the difference as an effect of the rate. The loss depends on the moment of the crash between two uploads: a crash 5 seconds later changed it from 25.2 s to 0.1 s.

```sh
go test -short -race ./test/platform/rpo/...    # 5 seconds, no Docker, no network
go test -short -run TestLoss ./test/manualrestore/host    # 1 minute, a stand-in for the CLI

# The complete run with Docker, 5 minutes. Without the variable, it builds the project.
RPO_TEST_IMAGE=IMAGE go test -run TestLossRealImage -v ./test/manualrestore/host

go build -o /tmp/rpo ./test/platform/rpo/cmd/rpo    # go run does not pass the exit code
/tmp/rpo blockers                  # what prevents a run
/tmp/rpo check -dir RUN/evidence   # the verdict for one run
```

## The live run

`IMAGE` is the private candidate, `ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST`. `-outside-usd` is the allocation for all other runs: 400 on 25 December 2026. Add 5 for each earlier run of this test.

```sh
up=~/.local/state/magic-postgres-rpo && mkdir -p -m 700 "$up" && run="$up/run1"    # a new folder for each run
/tmp/rpo plan -profile default -registry 1249 -image IMAGE -allowance-usd 5 -outside-usd 400    # starts nothing

/tmp/rpo run -dir "$run" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD" \
  -profile default -registry 1249 -image IMAGE -allowance-usd 5 -outside-usd 400

/tmp/rpo cleanup -dir "$run" -cli "$(command -v bunny)" -home "$HOME"    # only after a dead run
```

`run` creates everything, removes everything, and prints the verdict. `-pause-ms` is the time between two orders, from 200 (the default) to 3000. Do one run with each of the two values, in different folders. `-hold-seconds` makes the crash 0 (the default) to 30 seconds later. Use different values: without it, two runs with 3 s ended at almost the same moment between two uploads. A run needs about 11 minutes, and 2 hours at most. Ctrl-C and SIGTERM start the cleanup. One run is one measurement: the loss depends on the moment between two uploads.

| Result of `check` | Code | Meaning |
|---|---|---|
| `pass` | 0 | Only for the platform, and only without a blocker |
| `fail` | 1 | A proof is missing or wrong |
| `blocked` | 3 | Good evidence from the platform, but a blocker is left |
| `simulated`, `local-image` | 3 | Good evidence, but not for the platform |

`automatic_failover` is always `not-tested`, and `fencing` is always `not-claimed`.

## The crash

`CrashScript` runs one time in the container of the source:

1. It compares the system ID of the database.
2. SIGSTOP freezes the main program of the image. So the container does not end, nothing starts Postgres again, and no change is uploaded.
3. SIGKILL ends all processes of the user `postgres`.

`LookScript` changes nothing, so you can repeat it. After a lost answer, only this script tells what happened.

| Proof | Value |
|---|---|
| End | `pg_controldata` shows `in production`. A clean stop shows `shut down`. |
| No new start | Same start of the container, main program in state `T`, no process of Postgres, same checkpoint |
| No late upload | Same newest change file in S3. The recovery must end with exactly this file. |

These ends are refused: `undeploy`, `delete`, SIGTERM, SIGKILL without the freeze, and a guess from the status of the app.

## The writer

A single `apps exec` for each order is too slow. So [one long command](../../scale/stream.go) writes orders for at least 10 minutes inside the container, one after the other. Its output is the only connection.

| Line | When | In the journal on this computer |
|---|---|---|
| `sent=N` | Directly before the order | `intent` |
| `confirmed=N TIME` | After the commit | `confirmed`, on the disk before the next line |

- An order without the second line is uncertain, and never lost.
- After the first unknown line, for example the error of `psql`, the record accepts nothing.
- `answer_delay_seconds` is the difference between the slowest and the fastest answer. A late answer makes the loss look smaller, so the checker adds this time before it compares with the limit.
- The crash comes only after 150 seconds without a pause above 4 seconds.

## Blockers

The list is `Blockers` in `interrupt.go`, and it is empty. Add a line if a check fails later. **Do not use `undeploy` for the crash.**

## Facts of the platform

Measured on 25 December 2026 in region DE, with the CLI 0.22.0 and the image `e8159a0` (`sha256:21dd4f0c…`). These are measurements, and no promise of the Magic Containers team. `EXEC` is `bunny apps exec --id APP --pod POD --container db --`.

| Question | Command | Result |
|---|---|---|
| Do SIGSTOP and SIGKILL work? | `EXEC bash -c "$CrashScript"` | Yes. `killed=yes` after 1 second. `LookScript`: `in_production`, main program `T`, 0 processes of Postgres. |
| Does the platform keep the frozen container? | `LookScript`, 12 times in 633 s | Yes. Same pod, same start, same checkpoint, same newest change file in S3. The app stays `active`. It has no health probe. |
| How long does one order need? | 50 times `EXEC bash -c "psql … insert"` | All 50 confirmed. Median 1.97 s, p95 3.27 s, **maximum 5.34 s**. About 0.4 s of this is the guard of the test computer. The computer was busy. |
| Can one command stream the orders? | One `EXEC` with a loop into one `psql`, 300 s | Yes. 1,472 orders in the correct order. The longest pause was 0.30 s. An answer needed 0.12 s at most. |
| Does a command get input? | `EXEC bash -c 'read -t 6 x'` with a pipe | No. Nothing arrived. So the orders must come from the container. |
| How long is the stop? | Heartbeat of a frozen container during `apps undeploy`, 2 times | SIGKILL comes **30.0 s** after SIGTERM (±0.3 s). The API shows `terminationGracePeriodSeconds: 30`. |
| When does SIGTERM arrive? | Log of Postgres after `apps undeploy` and `apps restart` | 17 to 23 s after the command. Until then, Postgres runs normally. |

- **Always use `psql -P pager=off`.** `apps exec` gives a terminal, so `psql` waits for a key. Such a command ended only after about 121 s, 3 times.
- **App ID:** the platform sets `BUNNYNET_MC_APPID`. Without `BACKUP_NAME`, the log shows `/magic-postgres/APP_ID/repo`. The ID stays the same after `apps restart`, after `apps env set`, and after `apps undeploy` with `apps deploy`. Only the pod gets a new ID.
- **`apps deploy` changes only the image** of an existing app. It ends with the code 0, but ignores a new variable in `bunny.jsonc`. Use `apps env set`: the new pod was ready after 29 s.

The help of `apps exec` is in [testdata/help](../testdata/help/apps-exec.txt).

## Steps of a run

The driver is [loss.go](../../manualrestore/host/loss.go), a variant of the [drill](../../manualrestore/host/README.md). Only the runner starts the recovery. The image has no automatic takeover.

| Step | Rule |
|---|---|
| 1. Create the zone `mpg-rpo-RUN-s3`, and the app `mpg-rpo-RUN-source` with a volume of 2 GB | Each name is in the ledger before the creation. `platform.Target.Compare` reads back the exact IDs. |
| 2. `seed.sql`, `scale.LoadScript` with one chunk, a backup, `after-backup.sql`, `scale.CheckScript` | 100 MB at most |
| 3. The writer | The journal is never on a volume of the run. |
| 4. `CrashScript`, then the end of the writer, then `scale.MarkLost`, then `LookScript` | The mark comes 5 seconds later at most |
| 5. 90 seconds later `LookScript` again, then remove the source | 3 looks must prove that the source is gone |
| 6. Create `mpg-rpo-RUN-copy` with an empty volume and the read-only password | Only after step 5 |
| 7. `recover.sh latest`, then `scale.CheckScript` in the copy | See [the drill](../../manualrestore/README.md) |
| 8. Remove the copy, then the zone | 3 looks for each one |

All commands go through the gate of the drill. It permits only exact commands and scripts, with the IDs from the ledger. The writer and the crash can start one time, and the crash only for the database of the run. The source can be deleted only after the crash.

The limits are 60 minutes for the test, 60 for the cleanup, 5 USD for the run, and 500 USD for all runs.

## Files of a run

They are in the folder `evidence` of the run. No file has a secret: the driver compares each one with all passwords of the run.

| File | From |
|---|---|
| `spec.json`, `evidence.json` | `Spec` and `Evidence` in this package |
| `journal.jsonl`, `manifest.json` | Package `scale` |
| `source.txt`, `copy.txt` | Outputs of `scale.CheckScript` |
| `recovery.txt` | Evidence of `recover.sh` |
| `summary.json` | Result, verdict, and ledger |

## The number

- `window_ns` is the age of the oldest lost order at the mark. The mark is late, so the number is never too small.
- `uncertain` counts the orders without an answer. They are no loss and no success.
- The crash ends only Postgres. A lost computer or volume is a different test.

## Not proven

- **The largest possible loss.** Each run is one moment between two uploads, and no upper limit. No run hit the last seconds before an upload.
- **A newer image** than `10e3089`.
- **A pause above 3 seconds between two orders.** The checker refuses a pause above 5 seconds.
- **The real cost.** 5 USD is an allowance, and nobody measured the cost.
- **The facts in `evidence.json`.** The checker compares them, but it trusts the runner that wrote them.
