# Update and rollback on Magic Containers

One private app with a 1 GB volume gets a new image, and then the first image again. The major version of Postgres stays the same.

| Case | Setup |
|---|---|
| `plain` | Only the database, without backups |
| `backups` | The normal setup: encrypted backups in an own zone, and an app in the same pod |

**State: both cases passed on Magic Containers**, from the canary `e8159a0` to the candidate `f9a7b161…` and back. This is evidence for this pair only. A new digest needs its own runs.

## What it proves

| Moment | Proof |
|---|---|
| Before | For each image: a reader without a login is refused, and a persistence run of its own passed |
| Update | Same app and volume. New digest and registry on the platform. Other program or packages in the container. New start of Postgres. |
| Rollback | The same, and the container has exactly the program and packages of the first image |
| Each time | All rows, also those from the target. Five extensions with their versions, and known answers from four of them. All B-tree indexes. |
| End | The app, the volume, and the zone are gone, with the cleanup of [reliability](../reliability/README.md) |

The case `backups` also proves this with the first image, after the update, and after the rollback:

- The app in the same pod writes rows with the password.
- A new change file is in S3: Postgres names it as archived.
- A new backup is complete.
- The status shows `Protected`, no late change files, and no gap.

It has no `BACKUP_NAME`, like a customer. The run deletes `.env` after the first deployment, as the [guide](../../../docs/magic-containers.md#the-image) says. It fails if one downtime is longer than 2 minutes, the limit of the [release gate](../../../docs/release-gates.md#what-must-pass). It never restores: after a restore, `e8159a0` refuses the volume with `MP409`.

## Run

**Do a `persistence` run of [reliability](../reliability/README.md) with the target first.** `e8159a0` has its run, `7e956715`.

Start this in the root of the repository. Set `target` and the name of its persistence run.

```sh
up=$HOME/.local/state/magic-postgres-update    # not in a repository, and not below a .env
mkdir -p -m 700 "$up" "$up/plain" "$up/backups"
go build -o "$up/update" ./test/platform/update/cmd/update
go build -o "$up/reliability" ./test/platform/reliability/cmd/reliability

initial=ghcr.io/bunnyway/magic-postgres-candidate:canary-e8159a0-51665737636@sha256:21dd4f0cb9e0898df1d581646bfd10bd584c9658c3b557fdaf7d6ac5b08f3254
target=ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST
runs=$HOME/.local/state/magic-postgres-reliability/runs

# The answer to a reader without a login. It must be 401 or 403.
code=$(curl -q -sS -o /dev/null -w '%{http_code}' "https://ghcr.io/token?service=ghcr.io&scope=repository:bunnyway/magic-postgres-candidate:pull")

jq -n --arg initial "$initial" --arg target "$target" --argjson code "$code" --arg now "$(date -u +%FT%TZ)" \
  --arg one "$runs/7e956715/evidence/summary.json" --arg two "$runs/RUN/evidence/summary.json" '
  {profile: "default", registry: "1249", minutes: 60, allowance_usd: 2, outside_usd: 366, rollback: $initial,
   initial: {image: $initial, manifest: "", anonymous_status: $code, checked_at: $now, canary: $one},
   target: {image: $target, manifest: "", anonymous_status: $code, checked_at: $now, canary: $two}}' >"$up/spec.json"

"$up/update" plan -spec "$up/spec.json"             # starts nothing
"$up/update" plan -backups -spec "$up/spec.json"

# These create resources that cost money. Start them at the same time.
"$up/update" run -spec "$up/spec.json" -root "$up/plain" -cli "$(command -v bunny)" -home "$HOME"
"$up/update" run -backups -spec "$up/spec.json" -root "$up/backups" -cli "$(command -v bunny)" -home "$HOME"

# Only if a run died, or its cleanup is incomplete. It also removes the zone. CASE is plain or backups.
"$up/reliability" cleanup -dir "$up/CASE/RUN" -cli "$(command -v bunny)" -home "$HOME"
```

- `outside_usd` is the sum for all runs outside of the root folder: 346 for the earlier runs, 12 for the persistence folder, 6 for the restore cases, and 2 for the other case. Add each later run.
- `minutes` is the limit of the test. The cleanup can need 60 more.
- `checked_at` is the time of `anonymous_status`, 24 hours ago at most.
- `manifest` can be a file with the exact bytes from the registry. The run then finds a wrong digest before the start. It needs a login with `read:packages`.
- Ctrl-C starts the cleanup. After SIGKILL, use the command `cleanup`.
- The result is `evidence/update.json` in the folder of the run.
- The app has the name `mpg-rel-RUN-persistence` or `mpg-rel-RUN-s3-outage`, because the cleanup accepts only these forms.

## Times

- `command_seconds`: the command.
- `proven_seconds`: from the command to all proofs. A look happens each `poll_seconds`.
- `start_seconds`: from the start of the container to `MP201` in the log, with an error of one second. The limit of the gate is 30 seconds. A person must compare it.
- `downtime_seconds`, only with `backups`: from the last row of the app in the same pod to its first row after the change. The app opens a new connection each half a second. Its own start counts too, because the platform replaces the complete pod. For `plain`, use the time from `MP215` to the next `MP201` in `log_events`.

## Counts from the log

The run asks only for the log of its own app. It keeps the number and the times of starts (`MP201`), clean stops (`MP215`), unclean stops, and refused starts (`MP208`). They never decide about the result.

`state` is `counted` only if the log has exactly the expected starts. With each other state, the numbers mean nothing.

## Not proven by a pass

The plan and the result have the complete list for the case. For `backups`, the most important points are:

- A restore from these backups, and a rollback after a restore
- Load, and the real app of a customer. A loop in the first image stands in for it.
- An update during a backup or an outage of S3, or after a crash. Only [local tests](../../image/update_test.go) have them.

## Facts of the platform

From two runs of each case, December 25, 2026, from `e8159a0` to the candidate `f9a7b161…` and back:

1. **The new pod starts before the old one stops, but its containers do not.** While the old pod has the volume, the platform cannot create them: `Failed to create container config`. It tries again after the old pod stopped. So the image never saw a second container, and `MP208` did not appear.
2. **A second deployment with a different image** in `bunny.jsonc` changes only this image, also with two containers. It keeps the volume and all secrets, also without `.env`.
3. **Times.** The table has the range of all four changes in each case:

   | Case | Start of the container to `MP201` | Without the database |
   |---|---|---|
   | `plain` | 1 to 2.3 seconds | 2.6 to 4.5 seconds, from `MP215` to `MP201` |
   | `backups` | 1.8 to 3.4 seconds | 33.8 to 35.6 seconds, `downtime_seconds` |

   Most of the time in `backups` is the wait until the platform tries again.
4. **A line of the log** is `{"timestamp", "message": {"log", "stream", "time"}, "labels": {"pod", "container", "source", "region"}}`. It appears up to 3 seconds after `time`. `System` in `source` is a message of the platform.

## Tests

```sh
go test -short -race ./test/platform/update/...    # 1 minute, no Docker, no network

# With Docker, 2 minutes: both cases with two images, a lost row, a stop of the backups,
# and damage that the facts must find.
# It pulls neither image. Without the variable, it builds the project.
# Without a second name, the target is the first image with a changed program.
UPDATE_TEST_IMAGES="INITIAL TARGET" go test -run TestReal -v ./test/platform/update
```
