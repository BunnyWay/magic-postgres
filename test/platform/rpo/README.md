# Loss of writes after a crash on Magic Containers

How many confirmed writes does a sudden end of Postgres cost? The limit is 1 minute.

**State: blocked for the platform.** The checker runs with a stand-in in memory. The crash script ran one time on Magic Containers, and it works there. No complete run exists.

```sh
go test -short -race ./test/platform/rpo/...    # 5 seconds, no Docker, no network

# With Docker, 25 seconds. Without the variable, it builds the project.
RPO_TEST_IMAGE=IMAGE go test -run TestRealCrash -v ./test/platform/rpo

go build -o /tmp/rpo ./test/platform/rpo/cmd/rpo    # go run does not pass the exit code
/tmp/rpo blockers         # what prevents a run
/tmp/rpo check -dir D     # the verdict for one run
```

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

## Blockers

The list is `Blockers` in `interrupt.go`. **Do not use `undeploy` for the crash.**

1. A driver that creates and removes the resources.
2. A writer that uses one long `apps exec`. See the facts below.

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

Only a recovery that a person or a runner starts. The image has no automatic takeover.

| Step | Rule |
|---|---|
| 1. Create the zone `mpg-rpo-RUN-s3`, and the app `mpg-rpo-RUN-source` with a volume of 2 GB | Save each name before the creation. Read back the exact IDs with `platform.Target.Compare`. |
| 2. `seed.sql`, `scale.LoadScript` with one chunk, a backup, `after-backup.sql`, `scale.CheckScript` | 100 MB at most |
| 3. `scale.WriteEach` from the computer of the runner, through one long command | More than 1 minute after the backup, 10,000 orders at most. The journal is never on a volume of the run. |
| 4. `CrashScript`, then stop the writer, then `scale.MarkLost`, then `LookScript` | The mark comes 5 seconds later at most |
| 5. `LookScript` again, then remove the source | 3 looks must prove that the source is gone |
| 6. Create `mpg-rpo-RUN-copy` with an empty volume and the read-only password | The recovery starts only after step 5 |
| 7. `recover.sh latest`, then `scale.CheckScript` in the copy | See [the drill](../../manualrestore/README.md) |
| 8. Remove the copy, then the zone | 3 looks for each one |

The limits are 60 minutes for the test, 60 for the cleanup, 5 USD for the run, and 500 USD for all runs.

## Files of a run

| File | From |
|---|---|
| `spec.json`, `evidence.json` | `Spec` and `Evidence` in this package |
| `journal.jsonl`, `manifest.json` | Package `scale` |
| `source.txt`, `copy.txt` | Outputs of `scale.CheckScript` |
| `recovery.txt` | Evidence of `recover.sh` |

## The number

- `window_ns` is the age of the oldest lost order at the mark. The mark is late, so the number is never too small.
- `uncertain` counts the orders without an answer. They are no loss and no success.
- The crash ends only Postgres. A lost computer or volume is a different test.

## Not proven

- **The complete run.** No test connects the real crash with a real recovery. The loss in the tests is from the stand-in.
- **The facts in `evidence.json`.** The checker compares them, but it trusts the runner that wrote them.
