# Refusal of an empty volume with an existing backup

Does the image refuse to start if a fresh volume points to an existing backup, and nobody approved a recovery? Two private apps with 1 GB each, one zone, and nothing else.

**State: tested only on a local computer**, with a stand-in for the platform and with the real image. Nobody ran it with bunny.net. One fact is [open](#open-facts), and the run finds it out itself.

## What it proves

1. The source starts normally in an empty zone, and makes one backup. Then it stops.
2. The guard app gets a new volume and the same settings, without an approval. Its container stays idle.
3. The run starts the unchanged program of the image there, one time for each case:

| Case | Expected | Port 5432 | Volume | S3 |
|---|---|---|---|---|
| Backup exists, no approval | `MP401`, exit code 1. `MP420` in an image that can restore. | Closed | Empty | Unchanged |
| S3 refuses the key | `MP304`, exit code 1 | Closed | Empty | Unchanged |
| S3 does not answer | `MP305`, and it waits until the run stops it | Closed | Empty | Unchanged |
| New `BACKUP_NAME`, no backup there | `MP202`, then `MP201` | Open | Database | New files, but the first place is unchanged |

- The last case shows that the looks at the port, the volume, and S3 are not blind.
- "Unchanged" compares the name, the size, and the time of all files below `/magic-postgres`.
- "Empty" permits one file: the ID of an approval (`MP416`). The candidate `e8159a0` does not write it.
- The run never sets an approval, and never restores.

## Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability    # the folder of the package reliability
go build -o "$up/recoveryguard" ./test/platform/recoveryguard/cmd/recoveryguard
image=ghcr.io/bunnyway/magic-postgres-candidate:canary-e8159a0-51665737636@sha256:21dd4f0cb9e0898df1d581646bfd10bd584c9658c3b557fdaf7d6ac5b08f3254

"$up/recoveryguard" help
"$up/recoveryguard" plan -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 340    # starts nothing

# This creates resources that cost money.
"$up/recoveryguard" run -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 340 \
  -minutes 30 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with an incomplete cleanup. The first line of the run shows both folders.
"$up/recoveryguard" cleanup -dir "$up/runs/GUARD" -dir "$up/runs/SOURCE" -cli "$(command -v bunny)" -home "$HOME"
```

- `-outside-usd` is the sum for all runs outside of the root folder. 340 is 70 for the earlier runs, and 270 for the 80 GB run. Add each later run.
- The run needs two of the three places for open runs in the root folder.
- The test has 30 minutes. The cleanup has up to 60 more for each app. Ctrl-C starts the cleanup.
- Exit code 0 is a pass, 1 a failure, and 2 a wrong option.
- The result is `evidence/recoveryguard.json` in the folder of the source.

## Rules

- `permitted` in `driver.go` has every command of the test. None of them deletes. The guard app cannot start before 3 looks prove the stop of the source.
- The cleanup is the one of [reliability](../reliability/README.md), which passed on the platform. So the apps have the names `mpg-rel-RUN-s3-outage` (source) and `mpg-rel-RUN-persistence` (guard).
- Nothing repeats a start of the image after a lost answer. The run then fails.
- Secrets are only in `private`, with mode 600. No command, log, or evidence has one.
- The evidence has only message codes and numbers, and no line of a log.

## Open facts

**1. `command` in `bunny.jsonc`.** It must replace the program of the image, so that the container stays idle. The CLI 0.22.0 sends it as `entryPoint.commandArray`. Nobody deployed it.

- Proof: `/proc/1/cmdline` in the guard app starts with `tini -- sleep`. The run looks at this before the first case.
- Without it, the run ends with `BLOCKED` after 15 minutes at most, and cleans up. If the platform takes the command only as arguments, the image itself refuses with `MP401`. A local test showed this.

**2. The own start of the platform.** A pass does not prove it: the run starts the program through `apps exec`. This proof needs one guard app without a `command`, and these recorded answers, 10 minutes at most after its creation:

- `api GET /mc/apps/ID/logs?search=MP401&limit=100` for this exact app, with a line `REFUSED MP401`. Nobody recorded the form of this answer.
- The same with `MP202` and `MP201`, without a line. This counts only if the first answer has its line.
- `apps show` for an app whose container ends again and again. Nobody recorded its status.

## Not proven by a pass

- A restore, with or without an approval
- Automatic takeover and fencing: the stopped source only keeps S3 quiet
- A volume that lost its data
- A real outage of Bunny Storage: the run closes the name of S3 only in its own container

## Tests

```sh
go test -race -short ./test/platform/recoveryguard/...    # 10 seconds, no Docker, no network

# With Docker, 45 seconds. Without the variable, it builds the project.
GUARD_TEST_IMAGE=IMAGE go test -count=1 -run TestRealImage -v ./test/platform/recoveryguard/
```
