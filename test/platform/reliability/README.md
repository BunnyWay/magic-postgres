# Reliability tests on Magic Containers

Three small, isolated tests, and one soak of up to 24 hours. Each run creates its own private app, and removes it.

**State: the first three tracks passed on Magic Containers in DE for the candidate `sha256:f9a7b161…`:** `persistence` in run `2fc859de`, `s3-outage` in `729ff7bb`, and `sidecar` in `a89ecc4f`. They passed before for the old image `e8159a0`. A new digest needs its own runs. **The track `soak` passed a rehearsal with 60 minutes of load for the old image. The run of 24 hours with the candidate is still open.**

| Track | What it does | Own resources |
|---|---|---|
| `persistence` | Rows stay after a restart, and after a planned stop and start, on the same volume. The image refuses a second start with `MP208`. | App |
| `s3-outage` | Closes the name of S3 in the container of its own app. Writes continue, the status shows it, and all change files arrive later. | App, zone |
| `sidecar` | A second container logs in with the password. A wrong password, no password, and the address of the pod are refused. No endpoint. | App with two containers |
| `soak` | Writes for hours, takes samples, and proves the webhook with one real event. Then a clean stop, a start, and a comparison of all confirmed orders. | App with 10 GB, zone, receiver with a public address |

## Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability    # not in a repository, and not below a .env
mkdir -p -m 700 "$up/runs"
go build -o "$up/reliability" ./test/platform/reliability/cmd/reliability
image=ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST
track=persistence    # or s3-outage, or sidecar

"$up/reliability" plan -track $track -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 60

"$up/reliability" run -track $track -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 60 \
  -minutes 45 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with NOT REMOVED. You can repeat it.
"$up/reliability" cleanup -dir "$up/runs/RUN" -cli "$(command -v bunny)" -home "$HOME"
```

- Start each track in its own `tmux` window, some seconds apart. Three runs can be open in one root folder.
- `-outside-usd` is the sum for all runs outside of the root folder, also the open ones. 60 is 35 for the earlier runs, and 25 for the 10 GB restore. The runs in the root folder count automatically. The limit for all is 500 USD.
- A run needs up to 45 minutes, and then up to 60 for the cleanup. Ctrl-C starts the cleanup.
- `-cleanup-minutes` changes the limit of the cleanup, also for `cleanup`.
- The result is `evidence/summary.json` in the folder of the run.

**Run `persistence` first.** The tests of [update](../update/README.md) and [tls](../tls/README.md) need its result.

### Soak of 24 hours

Set `image` to the candidate, and `outside` to the cost of all other runs. The rehearsal used 400. Look at the plan first: use `plan` with the options before `-root`.

```sh
image=ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST
outside=400
"$up/reliability" run -track soak -profile default -registry 1249 -image $image -allowance-usd 5 -outside-usd $outside \
  -load-minutes 1440 -minutes 1620 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME" -cleanup-minutes 120

# Only if it died, or ended with NOT REMOVED. You can repeat it.
"$up/reliability" cleanup -dir "$up/runs/RUN" -cli "$(command -v bunny)" -home "$HOME" -cleanup-minutes 120
```

It can need 29 hours: 24 for the load, 3 for the start, the end, and slow answers, and 2 for the cleanup. Start it as a job or in `tmux`: the end of its terminal starts the cleanup.

- **Load:** a little less than 5 orders each second, in batches of 2 minutes. Between two batches is a pause of some seconds.
- **Lost answer:** its orders are unknown, and the load continues. It ends early only if no order is confirmed for 30 minutes, or if the app is not the planned one.
- **Receiver:** a second app with the same image and a small Perl program. It accepts only a secret path. Its address is in no evidence.
- **Region:** always `DE`. It is a constant of the tool.
- **Real event:** after the first sample, the run closes S3 in the container until `changes_wait` arrives. Then it opens S3, and waits for `changes_arrive`. The limit is 1 hour, and then the run opens S3 again. Without the events the load still ends normally, but the run fails.

| File in `evidence` | Content |
|---|---|
| `orders.jsonl` | Each order before it goes out, and its answer |
| `samples.jsonl` | Each 10 minutes: status, waiting changes, sizes of the volume and S3, memory, start times, and line counts of the log |
| `events.jsonl` | Name, code, ID, and times of each event |

The samples do not decide about pass or fail. **A person must read them**, for example `log_ERROR`, `log_MP201` (starts), and the memory. `memory_bytes` includes the file cache, and `memory_programs_bytes` does not. A count `at_least_N` had more than 1000 lines in one answer, or its last answer was not good. `s3_bytes` is the sum of all files of the backups at that moment. While S3 is closed, it is in `problems`.

Values of the rehearsal with 60 minutes of load, for a comparison: 17400 confirmed orders, 7 samples without a problem, 92 to 97 MB in `memory_programs_bytes`, 143 to 150 MB in `memory_bytes`, no waiting change file, and 5 MB more in the database. The log had 1 start, 1 clean stop, 0 errors, 2 warnings, and 2 hints about `max_wal_size` from the old image. 24 hours give about 420000 orders, and a file of about 55 MB.

## Rules

- `permitted` in `driver.go` has every command. All others stop the run.
- The random name is in `ledger.json` before the creation. Each change needs the same ID and name directly before.
- A deletion counts only after 3 looks: the recorded 404 for the exact app, not in the list, and no volume. For a zone, only the list.
- Secrets are only in `private`, with mode 600. No command, log, or evidence has one.

## What a pass does not prove

| Subject | State |
|---|---|
| Refusal of a second start (`MP208`) | `persistence` sees it, but only in the same container |
| Refusal with an empty volume and a backup (`MP420`) | Not in these tracks. [recoveryguard](../recoveryguard/README.md) has it. |
| Automatic takeover | **The image does not have it** |
| Fencing | **Not claimed.** A stopped app and a free volume are no proof. |
| Clean stop (`MP215`) | `soak` counts it in the log, but the count does not decide |
| Sudden loss, and a real outage of Bunny Storage | Not tested |

## What the tracks need from the platform

The runs of the candidate had all four. A different answer fails the run, and then the cleanup starts:

1. **Start of a stopped app.** The run deploys again in the same folder. First, the CLI must have saved the ID of the app there. Without it, the run ends with `BLOCKED`. If a second app appears, the cleanup removes both.
2. **Restart.** The run sends SIGTERM to process 1 of its container. The platform must start the container again.
3. **`/etc/hosts`** must be writable in the container.
4. **Two containers** with `apps deploy --container db`.

## Facts for `soak`

From rehearsals on the platform, December 25, 2026, with the old image `e8159a0`:

| Subject | Answer |
|---|---|
| Certificate of the receiver | Valid at once: a wildcard certificate for the name that the CDN gives |
| `ssl: false` | HTTP between the CDN and the container. The public side has HTTPS, and also plain HTTP without a redirect |
| `StorageUsed`, `FilesStored` | Both exist, but both were still 0 after one hour with a backup and changes. The run asks pgBackRest in the container for `s3_bytes` and `s3_files` |
| `from`, `to` in the request for the log | Both work, and select by `timestamp` |
| Form of the log | `message` is an object with `log`, `stream` and `time`. `time` can be some seconds before `timestamp` |
| Longest command of `apps exec` | Below 4096 characters. The platform does not start a longer one, and the CLI waits for minutes. The tool sends its SQL with `gzip`, and refuses above 3900 |
| Memory in gVisor | No `memory.stat`. `memory_programs_bytes` is `AnonPages` of `/proc/meminfo`, which is only about the container |
| Start of the container in gVisor | The time of `/proc/1` is the time of the first look. The run uses `/proc/1/stat` |
| Cleanup after SIGKILL | Removed both apps, the volume, and the zone. The folder with the secrets also went away |

## Tests

```sh
go test -race -short ./test/platform/reliability/...           # 40 seconds, no Docker
go test -run RealImage -v ./test/platform/reliability/         # 6 minutes, real image
```
