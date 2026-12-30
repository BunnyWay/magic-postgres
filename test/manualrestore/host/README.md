# Host driver for the manual recovery drill

It does the steps of [the drill](../README.md) from the computer of the operator: it creates one storage zone and two private apps, runs the drill inside them, and removes everything.

**State: the small drill passed with bunny.net**, with `pitr`, `latest`, and the cleanup, on an older image. The [large run](#large-run) uses the image itself, and passed there with 2 GB. **Its run with [80 GB](#80-gb) is prepared, and nobody did it yet.** An older form of this tool restored 10 GB and 80 GB with `recover.sh`.

```sh
go run ./test/manualrestore/host/cmd/drill rehearse -dir /tmp/drill-rehearsal
go run ./test/manualrestore/host/cmd/drill plan -profile default -registry REGISTRY_ID -region REGION \
  -image bunnyway/magic-postgres:TAG@sha256:DIGEST
```

**A real run** creates resources that cost money. Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-drill    # not in a repository, and not in /tmp
run=$up/$(date -u +%Y%m%d-%H%M%S)             # must not exist: the driver makes it
mkdir -p -m 700 "$up"
go build -o "$up/drill" ./test/manualrestore/host/cmd/drill
"$up/drill" run -dir "$run" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD" \
  -profile default -registry REGISTRY_ID -region REGION -image NAME:TAG@sha256:DIGEST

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
| `continue` | Goes on with a [large run](#continue-a-run) whose driver died. |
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

If a restore fails, `evidence/MODE-failure.json` has the reason before step 8 starts. It has the command, the exit code, the reason of `recover.sh`, and known values. It has no other line of the output, except a [known error](#jobs). Without a `reason`, `recover.sh` ended without one.

## Rules

| Subject | Rule |
|---|---|
| Commands | `gate.go` permits only exact arguments. It reads the ledger from the disk before each command, and knows the order. No shell of this computer reads a command. |
| Creation | A new list must show that the name is free. Each creation starts only one time. |
| Settings | `bunny.jsonc` must be equal to the ledger, byte for byte. So no endpoint and no other S3 address is possible. |
| Folder | A real run refuses a folder below a `.env`, `.bunny`, or `bunny.jsonc`. The CLI looks there: it can change a foreign app, or write a password into that `.env`. |
| Ownership | The random names are in `ledger.json` before each creation. |
| Readback | The answer of a change proves nothing. The driver reads the exact ID and name again. |
| App | Exact digest and registry ID, one instance, one attached volume, no endpoint |
| Creation without an answer | It can still have an effect. The cleanup looks for the name for 15 minutes. |
| Deletion | Needs the same ID **and** name directly before. For an app, also only the planned volume. |
| Proof of a deletion | 3 looks. For an app: not in the list, the recorded 404 for the exact ID, and no volume. For a zone: only the list. |
| Interruption | Ctrl-C and SIGTERM start the cleanup, and cannot stop it. After SIGKILL, use `cleanup`: it needs only the folder. A large run [can continue](#continue-a-run), and keeps its resources after SIGTERM. |
| Stop of the source | Only a condition of this drill. It does not prove that a takeover is safe. |
| Secrets | Only in files of the folder `private` with mode 600, never in a command. The driver deletes each file after its use. A large run keeps `secrets.json` there until its cleanup. The driver never evaluates or shows an output of the CLI. |
| Time | 90 minutes for the drill, and 60 for the cleanup |

`NOT REMOVED` in the error names each resource that a person must look at.

The destination gets the read-only password and the passphrase as secrets of the app, so its own database can read them. A command of `apps console` gets no input, so it cannot receive a secret in this way.

## Large run

It uses only the normal ways of the image: the schedule makes the backup, and the image restores itself after the approval. `recover.sh` has no part in it. The data comes from [the package scale](../../scale/README.md). A specification turns it on:

```sh
cp test/manualrestore/host/scale.example.json "$up/spec.json"    # then fill it in
"$up/drill" plan -spec "$up/spec.json" -profile default -registry REGISTRY_ID
go run ./test/manualrestore/host/cmd/drill rehearse -spec "$up/spec.json" -dir /tmp/large-rehearsal
"$up/drill" run -dir "$run" -spec "$up/spec.json" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD" \
  -profile default -registry REGISTRY_ID
```

- Fill in the image, the region, and `"allowance"`: see [Specification](../../scale/README.md#1-specification). The example is refused until then.
- `cleanup` is the same command as above, and needs no specification.
- After a restart of the computer that runs the test, use [`continue`](#continue-a-run). For a run of the list, [start the list again](../../platform/README.md#after-a-restart-of-the-computer).
- The [list of the live tests](../../platform/README.md) has this run with 2 GB, and then with 10 GB. It has 80 GB only [after a material change](../../platform/README.md#sizes-of-the-restore).

| Limit | Value |
|---|---|
| Data | 75 MB to 10 GB, or [80 GB](#80-gb) |
| Region | One region of the [shared setting](../../platform/README.md#regions), for the apps. The setting also has the region of the zone. |
| Volumes | 2, with the same size: 3 times the data at least, and 40 GB at most |
| Time | `max_hours`, 12 at most, and then 60 minutes for the cleanup |
| Cost | `limit` is 25 at most, in USD. The estimate must fit into it, and is never a measured cost. |

No step has a target for its speed. The limits only end a step that hangs. `plan` shows them.

### Steps

1. Deploy the source without backups. Load 95% of the data in 2 connections.
2. Turn on the backups with `apps env push`. The platform starts the app again on the same volume, and the schedule makes the full backup. The orders start with the new container. They do not wait until the platform shows the app as active, because a small backup can end before.
3. During the backup: load the other 5%, read and compare all data, and send an order at each look. `journal.jsonl` on this computer has each order before it goes out, and then each answer.
4. After the backup: send orders, prove their upload, and send more orders.
5. Lose the volume: delete the app, and prove that the app and its volume are gone.
6. Deploy a new app with the `BACKUP_NAME` of the source. It must refuse with `MP420`, and its log must show the approval.
7. Set `RESTORE_APPROVAL`. The image restores one time, and starts.
8. Compare all rows, sums, and indexes with the manifest, and all orders with the journal.
9. Wait for the next full backup of the new app.

### Continue a run

The jobs, the backup, and the restore run in the containers, also without the driver. After the death of the driver, start a new one with the same folder and the same built program:

```sh
"$up/drill" continue -dir "$run" -cli "$(command -v bunny)" -home "$HOME" -repo "$PWD"
```

**The resources cost money until `continue` or `cleanup` ends.** Nothing continues without a command.

| End of the driver | What happens |
|---|---|
| Ctrl-C | A person stops the run: the cleanup starts. |
| SIGTERM or SIGHUP, for example at the end of the computer | No cleanup. The resources stay, and the exit code is 3. |
| SIGKILL, or no power | The resources stay. |
| During the cleanup | `continue` or `cleanup` completes it. |

Before the first step, `continue` proves these points. If one is not sure, it refuses, and changes no resource. Then correct the cause and try again, or use `cleanup`.

- **Run:** no other driver uses the folder. The ledger, the specification, the time limit, and the scripts are the ones of the start. `max_hours` counts from the first start, and is not over after the proofs.
- **Image:** each app has exactly the digest and the registry of the ledger.
- **Resources:** each one has its ID and its name, and no other one has a planned name. An app has one instance, one attached volume, and no endpoint. In the steps `source`, `backups on`, `new app`, `approval`, and `restore`, the instance can still start. Before the settings of the backups, the source must run. Before the approval, the driver proves the digest and the volume of the new app.
- **Saved progress:** `progress.json` fits the other files. A folder of an older build does not have it, so only `cleanup` works there.

Then it goes on with the first step without a saved result:

| Step | After the death of the driver |
|---|---|
| `zone` | Continues, but fails if the creation has no answer |
| `passwords` | Continues: reads the password of the zone again |
| `source` | Continues, but fails if the creation has no answer |
| `load` | Continues: follows the same job |
| `backups on` | Continues, but never sends the settings again. The container must have them. |
| `last chunks` | Continues: follows the same job |
| `check of the source` | Continues: follows the same job |
| `full backup` | Continues: waits for the backup |
| `last upload` | Continues: follows the same job |
| `loss` | Continues: completes the deletion |
| `new app` | Continues, and looks for the app after a creation without an answer. Without a sign of it, the run fails. |
| `approval` | Continues, but never sends the approval again. The log must show its effect. |
| `restore` | Continues: waits for the image |
| `end of the restore` | Continues: waits for the image |
| `check of the copy` | Continues: follows the same job |
| `next full backup` | Continues: waits for the backup |
| `cleanup` | Continues: completes only the cleanup, with the known version of the CLI |

- **No job starts again.** With `absent` or `lost`, the run fails. A run that fails names the step, and cleans up.
- **A new container needs a look in 140 seconds.** Its small program for the free space starts with the first look. This look does not wait until the platform shows the app as active. So the run fails if the driver is dead for longer directly after `backups on` or the approval.
- **Evidence:** `continued` counts the new drivers, and `continued_in` has the step of each one. All checks stay the same. Without a driver, no order goes out, and `not_proven` says for how long.

### Result

Only these files leave the containers. They are in `evidence`:

| File | Content |
|---|---|
| `summary.json`, part `scale` | The measured sizes, times, and orders, and `not_proven` |
| `report.json` | The start, the end, and the source of each phase |
| `manifest.json` | The sums of all chunks |
| `journal.jsonl` | The orders |

- **`orders_missing` must be 0.** It counts the orders that were confirmed before the last proven upload. `later_orders_missing` can be more, and is no error: see [the loss of writes](#the-loss-of-writes-is-not-measured).
- **Volume:** a small program in each container looks each 2 seconds, also while no command reaches the container. A peak between two looks is not in `most_used` and `least_free`. **The run fails after more than 140 seconds without a look**, also if much space was free before and after. On the new volume, this time begins with the approval.
- **Times:** `restore` is from the approval to the first query, and `ready_after_loss` from the command to delete the source. The image does not show the transfer and the replay separately.
- **A changed or lost row, index, or confirmed order fails the run.**

### 80 GB

`"full_volume": true` permits exactly 80 GB on two volumes with 100 GB. `max_hours` is 21 at most, and 2 hours for the cleanup come after it. `limit` is 300 at most, in USD.

| On each volume | Bytes at most | From |
|---|---|---|
| Free, when empty | 92.0 GB | An empty volume on the platform had 92.8 GB. The driver calculates with less. |
| Source | 87.7 GB | Data and 1%, 512 change files, `pg_wal`, and the floor |
| Copy | 90.2 GB | Data and 1%, all change files after the backup, `pg_wal`, and the floor |
| Floor | 6.0 GB | The image can give up changes below 4.3 GB. The rest is a reserve for the time between two looks. |

- **Before the load:** the source must have enough free bytes for the copy too, because both volumes have the same size.
- **During each job:** `job.sh` looks each second, and ends the job below the floor. In all other waits, the driver reads the numbers of the small program. Then the cleanup starts.
- **Change files:** 512 can wait, and not a fifth of the data. The image gives up changes only from 1024, so it keeps all of them. 40 chunks come after the start of the backup, and not 5%.
- **Output:** the check has 221 kB. The driver reads it in parts of 250 lines, and compares the sum of all.

| Step | Expected | From |
|---|---|---|
| Load | 6.5 hours | The live run with 2 GB |
| Backup, and the check of the source at the same time | 4.5 hours | An older run with 80 GB needed 2.1 and 2.2 hours, one after the other. |
| Restore by the image | 2.5 hours | The copy in this older run |
| Check of the copy | 2.3 hours | This older run |
| Next full backup | 2.1 hours | This older run |
| All, with the starts and the cleanup | 19 hours | Limit: 21 hours, and 2 for the cleanup |

**The load writes few bytes, because a volume writes only about 10 MB each second.** It uses 2 connections, and `max_wal_size` is 1 GB until its end. It then writes 2.2 bytes for each byte of data. With the 128 MB of the image, one connection writes 2.8, and 8 connections write 6.4. A local container with 1.3 to 2 GB gave these numbers.

### The loss of writes is not measured

`rpo` is always `not-measured`. The platform stops the source before it deletes it, so the last orders have time to arrive in S3. The [crash test](../../platform/rpo/README.md) measures the loss with a small database. It is a variant of this drill, in `loss.go`.

## Tests

```sh
go test -short ./test/manualrestore/host/...                  # only the fast tests, no Docker
DRILL_TESTS=1 go test -short ./test/manualrestore/host/...    # also the slow tests: some minutes, no Docker
go test ./test/manualrestore/host/...                         # all tests, with Docker
go test -run RealImage -v ./test/manualrestore/host/          # 1 minute, plus the build of the image
```

Without `-short`, `DRILL_TESTS` changes nothing. **After a change of the driver, run the second one.** It stops a run at each different command, and kills the driver during creations and deletions. It also kills the driver of a large run in each step, and continues. It also breaks each answer of a job, tests `job.sh` with the real bash, and uses the real `run` and `cleanup` with the stand-in. `TestRealImage` and `TestScaleRealImage` run the same scripts in the real image with the local S3 stand-in. The first one uses the real `recover.sh`. The second one has 75 MB, and the image restores itself. `TestContinueRealImage` also kills the driver during the load. **None of them is evidence for bunny.net, or for an automatic failover.**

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
- **Failed job:** the error shows the command and its exit code. It also shows the reason of `recover.sh`, or the first known error of Postgres, psql, or Bash. An error of Postgres has its code, and a text only if `after-backup.sql` defines it. The error shows no other line, and says if no error is known.
- **Looks:** 5 failed looks one after the other end the wait.
- **Secrets:** `recover.sh` reads them from the settings of the app. No command has one.

## Live checks

All of them passed with the CLI 0.22.0, with small apps without storage, and one empty zone.

| Subject | Result |
|---|---|
| Image | The CLI can deploy an image from a private registry. |
| Length | A command with 2400 bytes arrives complete. The CLI 0.25.1 permits [only 1024](../../platform/README.md#bunny-cli). |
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
