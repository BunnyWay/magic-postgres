# Refusal in the own start of the platform

Does the image refuse an empty volume with an existing backup when Magic Containers starts it itself? The [other run](README.md) starts it with `apps exec` in an idle container.

**State: passed on Magic Containers in DE with real Bunny Storage and private canary `e8159a0`.** The source backed up and stopped. Normal platform startup of the second app on a new volume logged `MP401` without any initialization, readiness, or restore marker in the bounded sample. Run `f76d9640`, `evidence/nativestart.json`; both apps, their volumes, and the test zone were verified removed.

## Steps

1. The source starts in an empty zone, and makes one backup.
2. The log of the source must show `MP202` and `MP201`. This proves that the search finds a creation and a start.
3. The source stops. 3 looks prove it.
4. The second app starts with a new volume and the settings of the source. It has no `command`, no endpoint, and no approval.
5. The log of exactly this app must show `MP401`, or `MP420` in an image that can restore. It must not show `MP202`, `MP201`, or `MP406`. 6 looks one after the other must agree.
6. The cleanup removes both apps with their volumes, and then the zone. It proves each absence.

Each wait has 10 minutes at most. The run saves no line of a log.

## Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability
go build -o "$up/nativestart" ./test/platform/recoveryguard/cmd/nativestart
go build -o "$up/recoveryguard" ./test/platform/recoveryguard/cmd/recoveryguard    # for a cleanup after a dead run
image=ghcr.io/bunnyway/magic-postgres-candidate:canary-e8159a0-51665737636@sha256:21dd4f0cb9e0898df1d581646bfd10bd584c9658c3b557fdaf7d6ac5b08f3254

"$up/nativestart" plan -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 340    # starts nothing

# This creates resources that cost money.
"$up/nativestart" run -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 340 \
  -minutes 30 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with an incomplete cleanup. The first line of the run shows both folders.
"$up/recoveryguard" cleanup -dir "$up/runs/SECOND" -dir "$up/runs/SOURCE" -cli "$(command -v bunny)" -home "$HOME"
```

- `-outside-usd` is the sum for all runs outside of the root folder. Add each later run.
- The run needs two of the three places for open runs. One run of [tls](../tls/README.md) fits beside it.
- Exit code 0 is a pass, 1 a failure, and 2 a wrong option.
- The result is `evidence/nativestart.json` in the folder of the source.

## Unknown on the platform

1. **The form of the log.** The run expects a list with the name `items`. With a different form, step 2 fails, and the second app never exists.
2. **The log of a container that ends after a second.** If the platform loses it, the run fails.
3. **The answer of `apps deploy`** for an image that ends. The run records it, and accepts an error if the exact app exists.
4. **The status of the app.** The run only records it.
5. **The cleanup** of an app that starts again and again.

## Not proven by a pass

- The state of the volume and of S3 after the refusal. The other run compares both.
- A restore, automatic takeover, or fencing

## Tests

```sh
go test -race -short -run 'Native|TestCommand' ./test/platform/recoveryguard/...    # 10 seconds, no Docker, no network
```
