# Reliability tests on Magic Containers

Seven small, isolated tests, and one soak of up to 24 hours. Each run creates its own apps, and removes them. Only `sidecar` with `-case public-port` and the receivers of `soak` and `events` have a public address.

**State: all tracks passed on Magic Containers.** With the image `19.0-v2.rc1`, `persistence` and `wrong-folder` passed in ES, `s3-outage` and `sidecar` in PL, and `no-volume`, `events`, and `moves` in IT. The track `soak` passed with 24 hours of load in PL. The storage zones of `s3-outage`, `events`, and `soak` were in DE, and the other five tracks had none. A new digest needs its own runs.

**With the image `19.0-v2`,** `sidecar` passed in PL with the state of TLS in the app. Its case `public-port` passed in IT. The cases `database` and `files` of `wrong-folder` passed in PL and ES.

**With the image `19.0-v3.rc1`,** the cases `after-restore`, `after-interruption`, and `lost-file` of `events` passed in ES, IT, and PL. Their storage zones were in DE.

| Track | What it does | Own resources |
|---|---|---|
| `persistence` | Rows stay after a restart, and after a planned stop and start, on the same volume. The image refuses a second start with `MP208`. | App |
| `s3-outage` | Closes the name of S3 in the container of its own app. Writes continue, the status shows it, and all change files arrive later. | App, zone |
| `sidecar` | A second container logs in with the password. A wrong password, no password, and the address of the instance are refused. In the app, `sslmode=require` gets `server-has-no-tls`, and `sslmode=disable` gets `no-tls`. No endpoint. | App with two containers |
| `sidecar` with `-case public-port` | The same app with the public port 5432 from its creation. In the app, `sslmode=require` gets `tls`, and `sslmode=disable` gets `server-needs-tls`. The run does not connect from outside. | App with two containers, one endpoint |
| `no-volume` | Starts two apps with `BACKUPS=off`. Both logs show the start, `MP201`. Only the app without a volume warns with `MP206`. The app with a volume shows no `MP223`. | Two apps, one volume |
| `wrong-folder` | Starts an app with a new volume only at `/data`. The image refuses it with `MP207`, names the folder, and creates no database. The app does not become ready. A second app also has a volume for the database. It starts, and its log has no message about a volume. | Two apps, three volumes |
| `wrong-folder` with `-case database` | The command of the container creates a database at `/data`, and then starts the image. The image refuses it with `MP207`, and names the folder. | App, one volume |
| `wrong-folder` with `-case files` | The same with other files. The image warns with `MP206`, names the folder, and starts with `MP201`. | App, one volume |
| `soak` | Writes for hours, takes samples, and proves the webhook with one real event. Then a clean stop, a start, and a comparison of all confirmed orders. The end judges the log, the samples, and the webhook. | App with 10 GB, zone, receiver with a public address |
| `events` | Causes 21 events of the webhook, and asks each extension its question: after the installation, a crash, and a restore. Also an almost full volume, refusals, and a start without settings. Refuses a database of `postgres:19-alpine` with `MP220`. | App with two containers, zone, receiver with a public address |
| `events` with `-case after-restore` | The database lost its volume in the past, and the image restored it with an approval. The image on the platform deletes the backups from before the loss, with `MP317`. All kept files stay the same, and three moments restore on this computer. | App, zone, receiver with a public address |
| `events` with `-case after-interruption` | The container died in the past, in the middle of a deletion. The image on the platform refuses the next one with `MP318`, and `backups_kept` arrives. All files stay the same, also both lists of the backups. | The same |
| `events` with `-case lost-file` | A kept change file disappears during the deletion. The image shows `MP319`, and `deletion_wrong` arrives. Only the files of the first old backup are gone. The second one stays the same. | The same |
| `moves` | Changes a volume of `postgres:19-trixie` to our image. Imports from Postgres 18 and exports to 19 with `pg_dump`. Fills the volume without backups. | App with three containers |

## Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability    # not in a repository, and not below a .env
mkdir -p -m 700 "$up/runs"
go build -o "$up/reliability" ./test/platform/reliability/cmd/reliability
image=bunnyway/magic-postgres:TAG@sha256:DIGEST
track=persistence    # or s3-outage, sidecar, no-volume, wrong-folder, events. For events and moves, add -public-registry with the ID of DockerHub Public

# For a case, add it to plan and run: -case public-port to sidecar, -case database or -case files to wrong-folder.
# events has -case after-restore, after-interruption, and lost-file. They need Docker, and run also needs -repo "$PWD".
"$up/reliability" plan -track $track -profile default -registry REGISTRY_ID -region REGION -image $image -allowance-usd 2

"$up/reliability" run -track $track -profile default -registry REGISTRY_ID -region REGION -image $image -allowance-usd 2 \
  -minutes 45 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with NOT REMOVED. You can repeat it.
"$up/reliability" cleanup -dir "$up/runs/RUN" -cli "$(command -v bunny)" -home "$HOME"
```

- Start each track in its own `tmux` window, some seconds apart. Three runs can be open in one root folder.
- A run needs up to 45 minutes, and then up to 60 for the cleanup. Ctrl-C starts the cleanup.
- `-cleanup-minutes` changes the limit of the cleanup, also for `cleanup`.
- The result is `evidence/summary.json` in the folder of the run.

**Run `persistence` first.** The tests of [update](../update/README.md) and [tls](../tls/README.md) need its result.

### `events` and `moves`

In `events`, a loop in the container starts the image again after each end. So the test can change the volume and the settings between two starts, and it does not wait for the platform. The settings are in a file in `/tmp`, and the approval of a restore never leaves the container. The log of the platform gets only the first line of each message, because the complete log has the approvals and a generated password.

A second container has `postgres:19-alpine`. `pg_basebackup` copies its files to the volume, so the image gets a real database with a different sort order.

**No track has `certificate_failed` with `MP612`.** It needs an authority. The run has this event with `MP607`.

### Deletion of old backups

The three cases of `events` have their own steps, and none of the normal ones.

1. A test of [retention](../retention/README.md) makes backups from past days in a local container with a wrong clock. It also saves the volume of the database.
2. The run uploads the backups to a new zone, and compares them.
3. The app starts with an empty volume, and its command waits. The run fills the volume. Then the normal program of the image starts, with the correct clock and 14 days.
4. The run reads the log and the webhook, and stops the app. Then it compares all files with the rule of the documentation. For `lost-file`, this is only the first deletion.
5. If containers of the run stay on this computer, the run fails, and its cleanup is `incomplete`.

For `lost-file`, the command of the container puts a script before the backup tool. When the image starts the first deletion, the script deletes one change file, and then starts the tool. The file is between two backups, because the image gives a different reason for a file that a backup itself needs. Bunny Storage has no fault. The run with `19.0-v3.rc1` used an earlier form that paused the backup tool; the present form has no run on Magic Containers.

`moves` changes the registry in `.bunny/app.json`. **The CLI 0.25.1 ignores a new registry in `bunny.jsonc` and in `--registry`** when it deploys a ready image to an existing app. Then the platform looks for the new image in the old registry, and the app stays in `progressing`. With the same registry, for example from Docker Hub to Docker Hub, this is no problem.

### Soak of 24 hours

Set `image` to the image that you want to test. Look at the plan first: use `plan` with the options before `-root`.

```sh
image=bunnyway/magic-postgres:TAG@sha256:DIGEST
"$up/reliability" run -track soak -profile default -registry REGISTRY_ID -region REGION -image $image -allowance-usd 5 \
  -load-minutes 1440 -minutes 1620 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME" -cleanup-minutes 120

# Only if it died, or ended with NOT REMOVED. You can repeat it.
"$up/reliability" cleanup -dir "$up/runs/RUN" -cli "$(command -v bunny)" -home "$HOME" -cleanup-minutes 120
```

It can need 29 hours: 24 for the load, 3 for the start, the end, and slow answers, and 2 for the cleanup. Start it as a job or in `tmux`: the end of its terminal starts the cleanup.

- **Load:** a little less than 5 orders each second, in batches of 2 minutes. Between two batches is a pause of some seconds.
- **Lost answer:** its orders are unknown, and the load continues. It ends early only if no order is confirmed for 30 minutes, or if the app is not the planned one.
- **Receiver:** a second app with the same image and a small Perl program. It accepts only a secret path. Its address is in no evidence.
- **Region:** `-region` is necessary, and is one of the [shared setting](../README.md#regions). The setting also has the region of the zone.
- **Real event:** after the first sample, the run closes S3 in the container until `changes_wait` arrives. Then it opens S3, and waits for `changes_arrive`. The limit is 1 hour, and then the run opens S3 again. Without the events the load still ends normally, but the run fails.

| File in `evidence` | Content |
|---|---|
| `orders.jsonl` | Each order before it goes out, and its answer |
| `samples.jsonl` | Each 10 minutes: status, waiting changes, sizes of the volume and S3, number of files on the volume, memory, start times, and line counts of the log |
| `archive.jsonl` | For each batch of orders: how many change files wait, and the age of the oldest one |
| `log.jsonl` | Each line of the log with a warning, an error, or a hint. For a start and a clean stop, only the code and the time |
| `events.jsonl` | Each call of the webhook: name, code, ID, times, and the complete body. A second call with the same ID is a new line. A secret in a body stops the run |

**The end of the run judges these files. No person must read them.** The result is in the last step of `summary.json`. If the run fails, its counts are in `failed_step`. The run fails if one of these points is not true:

| Subject | Rule |
|---|---|
| Start | Exactly one `MP201` before the planned stop, and one after it. The start time of Postgres is the same in all samples |
| Clean stop | Exactly one `MP215`, after the planned stop began |
| Log | No `ERROR`, `PANIC`, `REFUSED`, or `HINT`. No other `WARNING` or `FATAL` than the ones below. The log is complete |
| Archive | Outside of the planned outage, no change file waits longer than 60 seconds. No 30 minutes without a look |
| Memory | `memory_programs_bytes` grows by 1 MB at most in the last 2 hours |
| Files on the volume | 10 more at most, in the last 20 hours |
| Webhook | `webhook_test`, `changes_wait`, and `changes_arrive` arrive, and no other event. A second call with the same ID is permitted. If the run repeats its test, `webhook_test` can have more IDs |

These lines of the log have a known reason. The result has their numbers:

| Line | Accepted only |
|---|---|
| `FATAL:  the database system is starting up` | From 10 seconds before `MP201` to 5 seconds after it. A connection arrives while Postgres starts |
| `FATAL:  terminating connection due to administrator command` | At the same time. The start checks the sort order in a private Postgres. It stops this Postgres directly after the last client |
| `FATAL:  terminating background worker "pg_cron launcher" …` | In the planned stop. Postgres writes it at each clean stop |
| `WARNING MP311`, and `WARNING:  archiving write-ahead log file … failed too many times` | In the planned outage |

**Why 1 MB in the last 2 hours.** In the soak of 24 hours, the memory grew by 8 to 10 MB in each 2 hours, until hour 20. This is the speed of the database, and it stopped when the shared buffers of 128 MB were probably full. After that, it changed by less than 0.1 MB. So 1 MB is far above the noise, and far below the normal growth. The rule compares the median of the last hour with the median of the hour that ended 2 hours before. So a short peak does not count.

- A growth below 0.5 MB in an hour stays invisible.
- The buffers must be full 3 hours before the end. If `shared_buffers` becomes larger, they are not full in time, and the run fails. Then select a new rule. Do not make the limit wider.
- Only a load of 24 hours judges the memory and the files. The live list requires these values, so a shorter load does not pass there.

The look at the archive comes each 2 minutes, and each sample counts too. Between two looks, the image itself warns with `MP311` after about one minute, and this line fails the run.

`commands_not_normal` is the number of console commands without a normal end. It does not decide, because the cause can be the connection. The check for lost orders stays strict.

`memory_bytes` includes the file cache, and `memory_programs_bytes` does not. A count `at_least_N` had more than 1000 lines in one answer, or its last answer was not good. At the end, the run reads the missing lines again, and fails without them. `s3_bytes` is the sum of all files of the backups at that moment. While S3 is closed, it is in `problems`.

Values of the rehearsal with 60 minutes of load, for a comparison: 17400 confirmed orders, 7 samples without a problem, 92 to 97 MB in `memory_programs_bytes`, 143 to 150 MB in `memory_bytes`, no waiting change file, and 5 MB more in the database. The log had 1 start, 1 clean stop, 0 errors, 2 warnings, and 2 hints about `max_wal_size`. That run used an older build than the 24 hours.

Values of the 24 hours, with the image `19.0-v2.rc1`, the app in PL, and the storage zone in DE:

- 423000 confirmed orders, none missing, and an `orders.jsonl` of 58 MB. All 145 samples were complete.
- `memory_programs_bytes` grew from 93 to 187 MB in 20 hours, and then stayed there for 4 hours. The judge measured -0.07 MB for the last 2 hours. It grew at the speed of the database, so the cause is probably the cache of Postgres (`shared_buffers`).
- Five single samples were 10 to 25 MB above the ones around them, but none was above 187 MB.
- The database grew from 58 to 172 MB, and the used space of the volume from 101 to 208 MB. The number of files on the volume did not grow in the last 20 hours.
- Outside of the planned outage, the oldest waiting change file was 1 second old. In the outage, it was 121 seconds old. The app and its storage zone were in different regions.
- The webhook had its 3 expected events one time each, and no other event.
- The log had 1 start before the planned stop, 1 clean stop, 1 start after it, 0 errors, 1 warning from the planned outage, and 0 hints. The two starts wrote 3 `FATAL` lines, and the stop wrote 1.
- `commands_not_normal` was 1. The run does not record which command, or why.

`TestJudge` uses the samples of an earlier run of 24 hours, with an earlier build.

## Rules

- `permitted` in `driver.go` has every command. All others stop the run.
- The random name is in `ledger.json` before the creation. Each change needs the same ID and name directly before.
- A deletion counts only after 3 looks: the recorded 404 for the exact app, not in the list, and no volume. For a zone, only the list.
- Secrets are only in `private`, with mode 600. No command, log, or evidence has one.

## What a pass does not prove

| Subject | State |
|---|---|
| Refusal of a second start (`MP208`) | `persistence` sees it, but only in the same container |
| A volume in a wrong folder that has files or a database | The live cases `database` and `files` passed, each with one small new volume. `TestVolumeElsewhere` in `internal/supervisor` has them too, with recorded data of the platform. |
| Refusal with an empty volume and a backup (`MP420`) | Not in these tracks. [recoveryguard](../recoveryguard/README.md) has it. |
| A deletion after 14 real days | Not tested. The backups of the three cases have an invented age, and their restore and interruption were on a local computer. |
| Automatic takeover | **The image does not have it** |
| Fencing | **Not claimed.** A stopped app and a free volume are no proof. |
| Clean stop (`MP215`) | `soak` requires it in the log |
| Sudden loss | Not in these tracks. [update](../update/README.md) and [rpo](../rpo/README.md) have it |
| A real outage of Bunny Storage | Not tested |

## What the tracks need from the platform

The live runs had all of them. A different answer fails the run, and then the cleanup starts:

1. **Start of a stopped app.** The run deploys again in the same folder. First, the CLI must have saved the ID of the app there. Without it, the run ends with `BLOCKED`. If a second app appears, the cleanup removes both.
2. **Restart.** The run sends SIGTERM to process 1 of its container. The platform must start the container again.
3. **`/etc/hosts`** must be writable in the container.
4. **Two containers** with `apps deploy --container db`.
5. **Two volumes** for one container, for `wrong-folder`. The platform permits this. The list of the volumes shows the folder of each one.
6. **A refused app** keeps its volume, for `wrong-folder`. Its status changes between `progressing` and `active`, because the platform starts the container again and again. `active` can stay for more than a minute after the container ended. The run needs three looks in a row without `active`, and it also accepts no instance. It fails if the app stays `active`, or if the log shows a database.
7. **A command of the container** can write to a new volume before the image starts. The cases of `wrong-folder` need this, because a deploy cannot attach a used volume.

## Facts for `soak`

From rehearsals on the platform, with an earlier build of the image:

| Subject | Answer |
|---|---|
| Certificate of the receiver | Valid at once: a wildcard certificate for the name that the CDN gives |
| `ssl: false` | HTTP between the CDN and the container. The public side has HTTPS, and also plain HTTP without a redirect |
| `StorageUsed`, `FilesStored` | Both exist, but both were still 0 after one hour with a backup and changes. The run asks pgBackRest in the container for `s3_bytes` and `s3_files` |
| `from`, `to` in the request for the log | Both work, and select by `timestamp` |
| Form of the log | `message` is an object with `log`, `stream` and `time`. `time` can be some seconds before `timestamp` |
| Longest script | The tool sends its SQL with `gzip`, and refuses above 3900 characters. For the limit of the CLI, see [Bunny CLI](../README.md#bunny-cli) |
| Memory in gVisor | No `memory.stat`. `memory_programs_bytes` is `AnonPages` of `/proc/meminfo`, which is only about the container |
| Start of the container in gVisor | The time of `/proc/1` is the time of the first look. The run uses `/proc/1/stat` |
| Cleanup after SIGKILL | Removed both apps, the volume, and the zone. The folder with the secrets also went away |

## Tests

```sh
go test -race -short ./test/platform/reliability/...           # 2 minutes, no Docker
go test -run RealImage -v ./test/platform/reliability/         # 8 minutes, real image and the network
```

Docker never refuses a volume at `/data`. So `RealImage` attaches it below the database folder, and gets the same refusal. Only the live run proves the refusal for `/data`. `TestRealImageDatabase` starts the command of the case `database` two times, and gets only `MP206`.
