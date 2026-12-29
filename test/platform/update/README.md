# Update and rollback on Magic Containers

One private app with a 1 GB volume gets a new image. Most cases then deploy the first image again. The major version of PostgreSQL stays the same.

| Case | Setup |
|---|---|
| `plain` | Only the database, without backups |
| `backups` | The normal setup: encrypted backups in an own zone, and a second container in the app |
| `first-update` | The update interrupts the first full backup. No rollback. |
| `first-rollback` | The rollback interrupts the first full backup on the target. |
| `outage` | Like `backups`. An update during an outage of S3. Then a crash of Postgres during a long outage. No rollback. |
| `crash` | Like `backups`. A crash before the update, one before the rollback, and one between them |

Earlier builds passed `outage` and `crash` on Magic Containers. The update from `19.0-v1` to `19.0-v2` passed `plain`, `backups`, `first-update`, and `first-rollback` in ES, with the storage zones in DE. A new image needs its own runs.

## What it proves

| Moment | Proof |
|---|---|
| Before | For each image: a reader without a login gets exactly its digest from Docker Hub, and a persistence run of its own passed |
| Update | Same app and volume. New digest on the platform. Other program or packages in the container. New start of Postgres. |
| Rollback | The same, and the container has exactly the program and packages of the first image |
| Each time | All rows, also those from the target. Five extensions with their versions, and known answers from four of them. All B-tree indexes. |
| End | The app, the volume, and the zone are gone, with the cleanup of the [base](../base/README.md) |

The `backups` case records `client_tls` at three stages in `update.json`. The client uses `sslmode=prefer` and reads its own TCP connection from `pg_stat_ssl`. Without public port 5432, `initial`, `update`, and `rollback` must each show `false`.

Each case with backups checks these conditions after each start, except during an interrupted backup:

- The second container of the app writes rows with the password.
- A new change file is in S3: Postgres names it as archived.
- A new backup is complete.
- The status shows `Protected`, no late change files, and no gap.

It has no `BACKUP_NAME`, like a customer. The run deletes `.env` after the first deployment, as the [guide](../../../docs/magic-containers.md#the-image) says. It records each downtime, and has no limit for it. It never restores: after a restore, an older image can refuse the volume with `MP409`.

### During the first full backup

Each case starts with an empty storage zone. When pgBackRest starts a worker, the test pauses the parent process. It checks that the full backup is paused and no backup is complete. Then it updates the image.

- `first-update` lets the target finish the full backup.
- `first-rollback` pauses the full backup again on the target. The original image must finish the full backup after rollback.

The test checks all rows after each image change. The full backup must start after the last image change. It keeps the label of the first attempt, because pgBackRest resumes the interrupted backup. The test checks that the next backup uses it as its base. It counts the write-ahead log (WAL) files in S3 from that base through a new WAL segment.

### After a crash

The crash is the one of [rpo](../rpo/README.md): it freezes the main program, and ends all processes of Postgres with SIGKILL. Then one of these starts the database again on the same volume:

- a new image, for the update and for the rollback;
- the platform, after the end of the frozen program. It starts the same container again.

The second container of the app keeps its own list of the rows that Postgres confirmed. After the start, the database must have exactly these rows, up to the last confirmed one. A row whose answer was lost in the crash is later, so it cannot replace a lost one.

### During an outage of S3

- The run closes the name of S3 only in the container of its database. A mark on the volume keeps S3 closed after a restart and after an update.
- During the outage, the app writes. The long outage ends after at least 5 change files wait too long.
- **The image waits for S3 at each start.** So the database is not available after the update or the crash until S3 answers. The run proves the wait with `MP305`, and then opens S3.
- After it, S3 has each change file from the begin of the outage. The run counts them in S3 itself. The status shows no gap.

## Run

The [command for all live tests](../README.md#live-tests-of-a-release) does all cases, with everything that they need:

```sh
/tmp/live run "${options[@]}" -only update,long-outage,crash-restart
```

To start the tool yourself, **first do a `persistence` run of [reliability](../reliability/README.md) with each of the two images.** Then start this in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-update    # not in a repository, and not below a .env
mkdir -p -m 700 "$up" "$up/plain" "$up/backups" "$up/first-update" "$up/first-rollback" "$up/outage" "$up/crash"
go build -o "$up/update" ./test/platform/update/cmd/update
go build -o "$up/reliability" ./test/platform/reliability/cmd/reliability

initial=bunnyway/magic-postgres:PREVIOUS_TAG@sha256:PREVIOUS_DIGEST
target=bunnyway/magic-postgres:TAG@sha256:DIGEST
```

Write the specification `$up/spec.json`. The function `image_of` and the part `update` of [`start.sh`](../live/start.sh) have the commands for all fields. Use these values:

| Field | Value |
|---|---|
| `profile` | The profile of the CLI. The `persistence` runs must have the same one. |
| `registry` | The `REGISTRY_ID` of Docker Hub without a login. The `persistence` runs must have the same one. |
| `minutes`, `allowance_usd` | 60 and 2 |
| `region` | The region of the apps, one of the [shared setting](../README.md#regions). The setting also has the region of the zone. |
| `rollback` | `$initial` again |
| `initial`, `target` | For each image: its name, the answer to a reader without a login, the present time, and the path of `evidence/summary.json` from its `persistence` run |

```sh
"$up/update" plan -spec "$up/spec.json"             # starts nothing
"$up/update" plan -case backups -spec "$up/spec.json"

# These create resources that cost money. They can run at the same time.
"$up/update" run -spec "$up/spec.json" -root "$up/plain" -cli "$(command -v bunny)" -home "$HOME"
for case in backups first-update first-rollback outage crash; do
  "$up/update" run -case "$case" -spec "$up/spec.json" -root "$up/$case" -cli "$(command -v bunny)" -home "$HOME"
done

# Only if a run died, or its cleanup is incomplete. It also removes the zone. CASE is the name of the case.
"$up/reliability" cleanup -dir "$up/CASE/RUN" -cli "$(command -v bunny)" -home "$HOME"
```

- `minutes` is the limit of the test. The cleanup can need 60 more.
- `anonymous_status` is the HTTP status for a reader without a login. It must be 200.
- `checked_at` is the time of `anonymous_status`, 24 hours ago at most.
- `manifest` is a file with the exact bytes that Docker Hub gives to this reader for the tag. The run compares them with the digest before the start.
- Ctrl-C starts the cleanup. After SIGKILL, use the command `cleanup`.
- If the CLI has a different version after the test, the cleanup deletes only the secrets on this computer. Install the known version, and use the command `cleanup`.
- The result is `evidence/update.json` in the folder of the run.
- The app has the name `mpg-rel-RUN-persistence` or `mpg-rel-RUN-s3-outage`, because the cleanup accepts only these forms.

## Times

- `command_seconds`: the command.
- `proven_seconds`: from the command to all proofs. A look happens each `poll_seconds`.
- `start_seconds`: from the start of the container to `MP201` in the log, with an error of one second.
- `downtime_seconds`, not for `plain`: from the last row of the second container to its first row after the change. The app opens a new connection each half a second. Its own start counts too, because the platform replaces the complete instance. For `plain`, use the time from `MP215` to the next `MP201` in `log_events`.

## Counts from the log

The run asks only for the log of its own app. It keeps the number and the times of starts (`MP201`), clean stops (`MP215`), unclean stops, and refused starts (`MP208`). They never decide about the result.

`state` is `counted` only if the log has exactly the expected starts. With each other state, the numbers mean nothing.

## Not proven by a pass

The plan and the result have the complete list for the case. The most important points are:

- A restore from these backups, and a rollback after a restore
- Load, and the real app of a customer. A loop in the first image stands in for it.
- A real outage of Bunny Storage, or a crash of the computer.

## Facts of the platform

Points 1 to 4 are from two runs of `plain` and of `backups`. Point 5 is from two runs of `outage` and of `crash`. All used the same two earlier builds:

1. **The new instance starts before the old one stops, but its containers do not.** While the old instance has the volume, the platform cannot create them: `Failed to create container config`. It tries again after the old instance stopped. So the image never saw a second container, and `MP208` did not appear.
2. **A second deployment with a different image** in `bunny.jsonc` changes only this image, also with two containers. It keeps the volume and all secrets, also without `.env`.
3. **Times.** The table has the range of all four changes in each case:

   | Case | Start of the container to `MP201` | Without the database |
   |---|---|---|
   | `plain` | 1 to 2.3 seconds | 2.6 to 4.5 seconds, from `MP215` to `MP201` |
   | `backups` | 1.8 to 3.4 seconds | 33.8 to 35.6 seconds, `downtime_seconds` |

   Most of the time in `backups` is the wait until the platform tries again.
4. **A line of the log** is `{"timestamp", "message": {"log", "stream", "time"}, "labels": {"pod", "container", "source", "region"}}`. It appears up to 3 seconds after `time`. `System` in `source` is a message of the platform.
5. **Crash and outage.** The platform started the ended container again on the same volume, in the same instance. A deployment also replaced a container with a frozen main program. No confirmed row of the app was lost in eight crashes. One run of each case compared all rows, and the other one only the number and the last row. After each long outage, S3 had all 6 change files.

## Tests

```sh
go test -short -race ./test/platform/update/...    # 1 minute, no Docker, no network

# With Docker, 5 minutes: all cases with two images, a lost row, a stop of the backups,
# and damage that the facts must find.
# It pulls neither image. Without the variable, it builds the project.
# Without a second name, the target is the first image with a changed program.
UPDATE_TEST_IMAGES="INITIAL TARGET" go test -run TestReal -v ./test/platform/update
```
