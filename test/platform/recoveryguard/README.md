# Refusal of an empty volume with an existing backup

Does the image refuse to start if a fresh volume points to an existing backup, and nobody approved a recovery? Two private apps with 1 GB each, one zone, and nothing else.

**State: passed on Magic Containers in DE with real Bunny Storage and an earlier build of the image.** A new image needs its own run. Both apps, their volumes, and the zone were verified removed.

[NATIVE.md](NATIVE.md) has the runs where the platform itself starts the image: the refusal, and **the restore with an approval**.

## What it proves

1. The source starts normally in an empty zone, and makes one backup. Then it stops.
2. The guard app gets a new volume and the same settings, without an approval. Its container stays idle.
3. The run starts the unchanged program of the image there, one time for each case:

| Case | Expected | Port 5432 | Volume | S3 |
|---|---|---|---|---|
| Backup exists, no approval | `MP420`, exit code 1. `MP401` from an image that cannot restore. | Closed | Empty | Unchanged |
| S3 refuses the key | `MP304`, exit code 1 | Closed | Empty | Unchanged |
| S3 does not answer | `MP305`, and it waits until the run stops it | Closed | Empty | Unchanged |
| New `BACKUP_NAME`, no backup there | `MP202`, then `MP201` | Open | Database | New files, but the first place is unchanged |

- The last case shows that the looks at the port, the volume, and S3 are not blind.
- "Unchanged" compares the name, the size, and the time of all files below `/magic-postgres`.
- "Empty" permits one file: the ID of an approval (`MP416`). An image that cannot restore does not write it.
- This run never sets an approval, and never restores.

## Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability    # the folder of the package reliability
go build -o "$up/recoveryguard" ./test/platform/recoveryguard/cmd/recoveryguard
image=bunnyway/magic-postgres:TAG@sha256:DIGEST

"$up/recoveryguard" help
"$up/recoveryguard" plan -profile default -registry REGISTRY_ID -region REGION -image $image -allowance-usd 2    # starts nothing

# This creates resources that cost money.
"$up/recoveryguard" run -profile default -registry REGISTRY_ID -region REGION -image $image -allowance-usd 2 \
  -minutes 30 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with an incomplete cleanup. The first line of the run shows both folders, with the source first.
"$up/recoveryguard" cleanup -dir "$up/runs/GUARD" -dir "$up/runs/SOURCE" -cli "$(command -v bunny)" -home "$HOME"
```

- The run needs two of the three places for open runs in the root folder.
- The test has 30 minutes. The cleanup has up to 60 more for each app. Ctrl-C starts the cleanup.
- `-region` is necessary, and is one of the [shared setting](../README.md#regions). The setting also has the region of the zone.
- Exit code 0 is a pass, 1 a failure, and 2 a wrong option.
- The result is `evidence/recoveryguard.json` in the folder of the source.

## Rules

- `permitted` in `driver.go` has every command of the test. None of them deletes. The guard app cannot start before 3 looks prove the stop of the source.
- The cleanup is the one of the [common base](../base/README.md#cleanup). Its ledgers have the form of [reliability](../reliability/README.md), so the apps have the names `mpg-rel-RUN-s3-outage` (source) and `mpg-rel-RUN-persistence` (guard).
- Nothing repeats a start of the image after a lost answer. The run then fails.
- Secrets are only in `private`, with mode 600. No command, log, or evidence has one.
- The evidence has only message codes and numbers, and no line of a log.

## Facts from the platform

- `command` in `bunny.jsonc` replaces the program of the image, so the container stays idle. `/proc/1/cmdline` in the guard app started with `tini -- sleep`. Without it, the run ends with `BLOCKED`.
- This run starts the program through `apps console`. The own start of the platform is in [NATIVE.md](NATIVE.md).

## Not proven by a pass

- A restore. The [restore cases](NATIVE.md#restore-with-an-approval) have it.
- Automatic takeover and fencing: the stopped source only keeps S3 quiet
- A volume that lost its data
- A real outage of Bunny Storage: the run closes the name of S3 only in its own container
- An ambiguous backup location (`MP307`). The live case [`basic/unclear-place`](NATIVE.md#ambiguous-backup-location) checks this refusal on an empty volume with one incomplete backup.
  It stops the app and compares the entire Bunny Storage zone.
  Until the first live run, [`testdata`](../live/testdata/nativestart-unclear/restore.json) contains simulated evidence.
  Only `TestUnclearPlace` in `test/image` checks four S3 states on both empty and existing database volumes.
  It also checks the volume contents after each refusal.

## Tests

```sh
go test -race -short ./test/platform/recoveryguard/...    # 3 minutes, mostly waits. No Docker, no network

# With Docker, 45 seconds. Without the variable, it builds the project.
GUARD_TEST_IMAGE=IMAGE go test -count=1 -run TestRealImage -v ./test/platform/recoveryguard/
```
