# Loss of writes after a crash on Magic Containers

How many confirmed writes does a sudden end of Postgres cost? The limit is 1 minute.

**State: blocked for the platform.** The checker runs with a stand-in in memory. The crash script ran in the real image on a local computer. Nobody used either with bunny.net.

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

The recorded help of the CLI 0.22.0 has no command for an abrupt end of one process. A test reads this help. **Do not use `undeploy` instead.** The list is `Blockers` in `interrupt.go`:

1. A statement from the Magic Containers team that `apps exec` supports SIGSTOP and SIGKILL for processes in the own container.
2. Proof that the platform keeps a container with a frozen main program.
3. The help of `apps exec`.
4. The time of one order through `apps exec`. A pause above 5 seconds makes the measurement invalid.
5. A driver that creates and removes the resources.

## Steps of a run

Only a recovery that a person or a runner starts. The image has no automatic takeover.

| Step | Rule |
|---|---|
| 1. Create the zone `mpg-rpo-RUN-s3`, and the app `mpg-rpo-RUN-source` with a volume of 2 GB | Save each name before the creation. Read back the exact IDs with `platform.Target.Compare`. |
| 2. `seed.sql`, `scale.LoadScript` with one chunk, a backup, `after-backup.sql`, `scale.CheckScript` | 100 MB at most |
| 3. `scale.WriteEach` from the computer of the runner | More than 1 minute after the backup, 10,000 orders at most. The journal is never on a volume of the run. |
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
