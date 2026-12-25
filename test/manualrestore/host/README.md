# Host driver for the manual recovery drill

It does the steps of [the drill](../README.md) from the computer of the operator: it creates one storage zone and two private apps, runs the drill inside them, and removes everything.

**State: the small drill passed with bunny.net on 2026-12-25**, with `pitr`, `latest`, and the cleanup, on the image of `e8159a0`. The [large run](#large-run) passed there on the same day with 10 GB. **A run with 80 GB is [ready, but refused](#80-gb).**

```sh
go run ./test/manualrestore/host/cmd/drill rehearse -dir /tmp/drill-rehearsal
go run ./test/manualrestore/host/cmd/drill plan -profile default -registry 1249 \
  -image ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST
```

**A real run** creates resources that cost money. Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-drill    # not in a repository, and not in /tmp
run=$up/$(date -u +%Y%m%d-%H%M%S)             # must not exist: the driver makes it
mkdir -p -m 700 "$up"
go build -o "$up/drill" ./test/manualrestore/host/cmd/drill
"$up/drill" run -dir "$run" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD" \
  -profile default -registry 1249 -image NAME:TAG@sha256:DIGEST

# Only if it died, or ended with NOT REMOVED. You can repeat it.
"$up/drill" cleanup -dir "$run" -cli "$(command -v bunny)" -home "$HOME"
```

- Use the built program: `go run` does not pass each signal and exit code.
- The run can take 150 minutes. Start it where no other tool ends it, for example in `tmux`.
- Keep the folder until the cleanup is complete. Its `ledger.json` is the only record of the names. `/tmp` can lose it at a restart.
- The driver refuses a folder in a repository, also in its `.git`.

| Command | What it does |
|---|---|
| `plan` | Shows the names, both `bunny.jsonc`, and the gaps. Starts nothing. |
| `rehearse` | Does a complete run with a stand-in, and shows each command. The class is `simulated`. |
| `run` | Does the drill and the cleanup. A line in `Blockers` prevents it. |
| `preflight` | Only for [80 GB](#80-gb): reads the free space of one empty volume, and removes everything. |
| `cleanup` | Removes what a dead run left. It creates nothing, and no blocker stops it. |

## Order

1. Prove that no app and no zone has a planned name.
2. Create the zone. Prove its ID, its region, and that it has no pull zone.
3. Save the write password and the read-only password, each in its own private folder.
4. Deploy the source. Wait for the first backup, run `seed.sql`, make a backup, run `after-backup.sql`, and save the manifest.
5. Stop the source, and prove it 3 times.
6. Deploy the destination with an empty volume, `BACKUPS=off`, and only the read-only password.
7. Prove the stop again before each mode. Run the job `pitr`, then `latest`, and compare the evidence with the manifest.
8. Always clean up: destination, source, zone.

If a restore fails, `evidence/MODE-failure.json` has the reason before step 8 starts. It has the exit code, the reason of `recover.sh`, and known values, but no raw line. Without a `reason`, `recover.sh` ended without one.

## Rules

| Subject | Rule |
|---|---|
| Commands | `gate.go` permits only exact arguments. It reads the ledger from the disk before each command, and knows the order. No shell of this computer reads a command. |
| Creation | A new list must show that the name is free. Each creation starts only one time. |
| Settings | `bunny.jsonc` must be equal to the ledger, byte for byte. So no endpoint and no other S3 address is possible. |
| Folder | A real run refuses a folder below a `.env`, `.bunny`, or `bunny.jsonc`. The CLI looks there: it can change a foreign app, or write a password into that `.env`. |
| Ownership | The random names are in `ledger.json` before each creation. |
| Readback | The answer of a change proves nothing. The driver reads the exact ID and name again. |
| App | Exact digest and registry ID, one pod, one attached volume, no endpoint |
| Creation without an answer | It can still have an effect. The cleanup looks for the name for 15 minutes. |
| Deletion | Needs the same ID **and** name directly before. For an app, also only the planned volume. |
| Proof of a deletion | 3 looks. For an app: not in the list, the recorded 404 for the exact ID, and no volume. For a zone: only the list. |
| Interruption | Ctrl-C and SIGTERM start the cleanup, and cannot stop it. After SIGKILL, use `cleanup`: it needs only the folder. |
| Stop of the source | Only a condition of this drill. It does not prove that a takeover is safe. |
| Secrets | Only in files of the folder `private` with mode 600, never in a command. The driver deletes each file after its use. It never evaluates or shows an output of the CLI. |
| Time | 90 minutes for the drill, and 60 for the cleanup |

`NOT REMOVED` in the error names each resource that a person must look at.

The destination gets the read-only password and the passphrase as secrets of the app, so its own database can read them. Nobody knows if `apps exec` can receive a file without a secret in the command.

## Large run

The same drill with up to 10 GB of data from [the package scale](../../scale/README.md). A specification turns it on:

```sh
cp test/manualrestore/host/scale-10gb.example.json "$up/spec.json"    # then fill it in
"$up/drill" plan -spec "$up/spec.json" -profile default -registry 1249
go run ./test/manualrestore/host/cmd/drill rehearse -spec "$up/spec.json" -dir /tmp/large-rehearsal
"$up/drill" run -dir "$run" -spec "$up/spec.json" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD" \
  -profile default -registry 1249
```

- Fill in the image, `spent`, and the allowance: see [Budget](../../scale/README.md#1-specification). The example is refused until then.
- **Do a run with 75 MB first:** `"size": "75MB"`, `"source_volume": "2GB"`, `"restore_volume": "2GB"`, `"max_hours": 2`. It uses all new scripts on the platform.
- `cleanup` is the same command as above, and needs no specification.

| Limit | Value |
|---|---|
| Data | 10 GB |
| Volumes | 2, with the same size: 3 times the data at least, and 40 GB at most |
| Time | `max_hours`, 12 at most, and then 60 minutes for the cleanup |
| Budget | 25 USD for the run, and 500 USD for all runs. This is an estimate, and never a measured cost. |
| Change files that wait | A fifth of the data. Then the load waits for S3. |

### Steps

1. `seed.sql`, then the job `load` with 95% of the data, then the wait for its change files.
2. The backup, `after-backup.sql`, and the job `tail` with the other 5%. So the replay has real work.
3. Read all data of the source, and compare it with the manifest.
4. Send 30 orders, one at a time. `journal.jsonl` on this computer has each order before it goes out, and then each answer.
5. Stop the source. Restore `latest`. Read all data of the copy, all indexes, and all orders.

There is no `pitr`: both copies do not fit on one volume.

### Result

Only these files leave the containers. They are in `evidence`:

| File | Content |
|---|---|
| `summary.json`, part `scale` | The measured sizes, times, and orders, and `not_proven` |
| `report.json` | The start, the end, and the source of each phase |
| `manifest.json` | The sums of all chunks |
| `journal.jsonl` | The orders |
| `latest` | The evidence of `recover.sh` |

- **Volume:** `most_used`, `most_wal`, and `least_free` come from a look each 2 seconds. A peak between two looks is not in them. If the container does not see the size of the volume, `not_proven` says so.
- **Times:** `backup`, `transfer`, `replay`, and `ready_after_stop` are separate. `transfer` has an accuracy of 2 seconds. `ready_after_stop` contains the stop, the proofs, and the start of the new app.
- **A changed or lost row, index, or confirmed order fails the run.**

### 80 GB

**State: the empty preflight passed on the platform. The complete run never ran. It starts only with a signature.** The usual rule of `recover.sh` wants 2 times the backup and 256 MiB as free space. It is unchanged. Only this run uses the bounded copy instead.

`scale-80gb.json` is complete, except `signed_off`: write who accepts the 38 hours and the cost, and when. Add the cost of later runs to `spent`.

```sh
cp test/manualrestore/host/scale-80gb.json "$up/80gb.json"     # then a person signs it
"$up/drill" plan -spec "$up/80gb.json" -profile default -registry 1249      # shows the numbers

# Creates one zone and one empty app with 100 GB. Loads nothing.
"$up/drill" preflight -dir "$run" -spec "$up/80gb.json" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD" \
  -profile default -registry 1249

# The complete run. Use a new folder for -dir.
"$up/drill" run -dir "$run" -spec "$up/80gb.json" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD" \
  -profile default -registry 1249
```

`preflight` takes 30 minutes at most, and then 2 hours at most for the cleanup. It ends with `result=room-proven` and the real bytes, or fails if the volume is too small. `recover_wants` and `enough` show the most that `recover.sh` can want: this does not fail the preflight.

| On each volume | Bytes at most | From |
|---|---|---|
| Free, when empty | 92.0 GB | The live preflight measured 92,779,204,608 bytes. The driver calculates with less. |
| Source | 87.7 GB | Data and 1%, 512 change files, `pg_wal`, and the floor |
| Copy | 90.2 GB | Data and 1%, all change files after the backup, `pg_wal`, and the floor |
| `recover.sh` | 91.8 GB | The backup and 1%, the data and all change files after it, 1 GiB for `pg_wal`, and the floor |
| Floor | 6.0 GB | The image can give up changes below 4.3 GB. The rest is for 140 seconds without a look. |

- **Before the load, and before the copy:** the driver reads the free bytes. The source must also have enough for the copy.
- **During each job:** `job.sh` looks each second, and ends the job below the floor. Then the cleanup starts. During the backup, the driver looks each 30 seconds.
- **Change files:** 512 can wait, and not a fifth of the data. The image gives up changes only from 1024, so it keeps all of them. 40 chunks come after the backup, and not 5%.
- **Output:** the check has 221 kB. The driver reads it in parts of 250 lines, and compares the sum of all.
- **No separate volume for change files:** they need 3.4 GB at most. The driver accepts only one volume, and `recover.sh` wants its space on the volume of the data.

**The bounded copy** starts only if all of this is true:

- The mode is `latest`, and `DRILL_BOUNDED` has the exact number of the driver.
- The parent process is the job `latest` of `job.sh`, with its lock and a floor of 6 GB or more.
- The volume has 95 to 100 GB, 1 GB at most is used, and there is no drill folder.
- The backup has 75 to 79.5 GB.
- The free bytes are above the 90.2 GB of the driver, and above the sum of `recover.sh`. This sum uses the real size of the backup and of the change files.

Then `recover.sh` looks each second. It stops the transfer if the space for the replay is not free, and the replay below the floor. It also stops both if `job.sh` ends. The partial copy stays until the driver deletes the app.

| Can it make a second copy? | Answer |
|---|---|
| Transfer | No. pgBackRest writes each file to its last place, in an empty folder. |
| Change files | No. All of them can be there together, and the sum has them. |
| Replay, and check of the copy | No. Postgres changes the same files. The queries read chunk by chunk. |
| Checksums, and the end | No. The first only reads, and the second renames the folder. |
| Mode `pitr` | Yes. So the bounded copy refuses it. |

| Step | Expected from 10 GB | Limit |
|---|---|---|
| Load | 8.1 hours | 14 hours |
| Backup | 1.8 hours | 4 hours |
| Rest of the data | 10 minutes | 1 hour |
| Check of the source | 2.0 hours | 4 hours |
| Restore, with its checksums | 3.9 hours | 10 hours |
| Check of the copy | 2.0 hours | 4 hours |
| All | 18 hours | 36 hours, and 2 for the cleanup |

The budget is 300 USD at most for this run, and 500 USD for all runs. The 270 USD are the allowance of the 10 GB run, multiplied with the GB hours. Nobody measured a cost.

### The loss of writes is not measured

`rpo` is always `not-measured`. The source stops cleanly and uploads everything, so this run proves only that a manual restore is correct. A measurement needs three parts that do not exist:

1. **A writer outside of the source** that sends orders all the time, with no pause above 5 seconds. The app has no address, so `scale write` cannot reach it. It needs a third private app, or a private connection.
2. **A sudden loss.** `undeploy` and `delete` can be a clean stop. Nobody knows a command of the platform that ends an app without one.
3. **A journal that survives**, on a different volume or computer, with the moment of the loss.

`scale lost`, `scale ready`, and the loss gate of the package scale are ready for this.

## Tests

```sh
go test -short ./test/manualrestore/host/...              # 25 seconds, no Docker
go test -run RealImage -v ./test/manualrestore/host/      # 1 minute, plus the build of the image
```

The first one stops a run at each different command, and kills the driver during creations and deletions. It also breaks each answer of a job, tests `job.sh` with the real bash, and uses the real `run` and `cleanup` with the stand-in. `TestRealImage` and `TestScaleRealImage` run the same scripts in the real image with the real `recover.sh` and the local S3 stand-in. The large one has 75 MB. **None of them is evidence for bunny.net, or for an automatic failover.**

## Jobs

Three steps can be too long for one connection: `after-backup.sql`, and both restores. A live command without output for 300 seconds lost its connection before the end. `job.sh` starts such a step apart from the connection. All other commands are short.

| Command in the container | What it does |
|---|---|
| `start` | Starts one of the known jobs, one time at most |
| `status` | `absent`, `running`, `ended`, or `lost` |
| `output` | Shows the output, only after the end |
| `stop` | Ends all processes of the job. A start that arrives later fails. |

- **Proof of the end:** only a saved result with the exit code, the size, and the sum of the output. The driver compares the output with it. The end of a connection proves nothing.
- **Never a second start:** the ledger, the gate, and a folder on the volume each refuse it. After a start without an answer, the driver only looks. With `absent` or `lost`, the run fails.
- **Limits:** 4 minutes for `after-backup.sql`, and 24 for each restore. They apply in the container, also when the driver is dead.
- **Stop:** if the driver sees no end, it stops the job first. Then the cleanup deletes the app. This is the final stop.
- **Looks:** 5 failed looks one after the other end the wait.
- **Secrets:** `recover.sh` reads them from the settings of the app. No command has one.

## Live checks

All of them passed with the CLI 0.22.0, with small apps without storage and one empty zone. Everything is deleted.

| Subject | Result |
|---|---|
| Image | The CLI can deploy the private image. |
| Length | A command with 2400 bytes arrives complete. |
| Job | `silent` ran 330 seconds without a connection. New commands saw its end, and read `silent=done`. |
| Second start | The container refused it. |
| Stop of a job | `silent` ran, and then got a stop: `state=ended`, `end=stopped`, `code=143`, `bytes=0` |
| Stop of an app | `inactive`, no instance, and `attachedInstancesCount` 0. This needs some time. |
| Deletion of an app | The exact 404 below, not in the list, and `[]` for the volumes. The list can have the volume for some time. |
| Zone | A number as `Id`, an empty `PullZones`, and the 4 names `AWS_*`. After the deletion, it was not in the list. |

```json
{"error": {"title": "Not Found", "status": 404, "detail": "Application not found", "instance": "/v3/apps/ID"}, "status": 404}
```

One connection without output for 300 seconds closed before the end of its command. So each long step is a job.

**Not known yet:** `plan` shows the list from `gaps.go`. Each of these facts stops the run with an error if it is different, and then the cleanup starts. The exceptions are the `api_url` of the profile and the privacy of the package: check both before the run.

With a different version of the CLI, the driver stops. Do the checks again, and add a line to `Blockers` for each one that fails.
