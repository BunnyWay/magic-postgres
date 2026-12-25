# Reliability tests on Magic Containers

Three small, isolated tests. Each run creates its own private app with a 1 GB volume, and removes it.

**State: all three tracks passed on Magic Containers for the `e8159a0` private canary.** See [release gates and evidence](../../../docs/release-gates.md#evidence-ledger) for the run IDs, results, and limits. A new digest still needs its own checks.

| Track | What it does | Own resources |
|---|---|---|
| `persistence` | Rows stay after a restart, and after a planned stop and start, on the same volume. The image refuses a second start with `MP208`. | App |
| `s3-outage` | Closes the name of S3 in the container of its own app. Writes continue, the status shows it, and all change files arrive later. | App, zone |
| `sidecar` | A second container logs in with the password. A wrong password, no password, and the address of the pod are refused. No endpoint. | App with two containers |

## Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability    # not in a repository, and not below a .env
mkdir -p -m 700 "$up/runs"
go build -o "$up/reliability" ./test/platform/reliability/cmd/reliability
image=ghcr.io/bunnyway/magic-postgres-candidate:canary-e8159a0-51665737636@sha256:21dd4f0cb9e0898df1d581646bfd10bd584c9658c3b557fdaf7d6ac5b08f3254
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
- The result is `evidence/summary.json` in the folder of the run.

**Run `persistence` first.** It answers two of the unknown facts below.

## Rules

- `permitted` in `driver.go` has every command. All others stop the run.
- The random name is in `ledger.json` before the creation. Each change needs the same ID and name directly before.
- A deletion counts only after 3 looks: the recorded 404 for the exact app, not in the list, and no volume. For a zone, only the list.
- Secrets are only in `private`, with mode 600. No command, log, or evidence has one.

## What a pass does not prove

| Subject | State |
|---|---|
| Refusal of a second start (`MP208`) | `persistence` sees it, but only in the same container |
| Refusal with an empty volume and a backup (`MP401`) | Only in local tests: `test/image` |
| Automatic takeover | **The image does not have it** |
| Fencing | **Not claimed.** A stopped app and a free volume are no proof. |
| Sudden loss, clean stop (`MP215`), and a real outage of Bunny Storage | Not tested |

## Unknown on the platform

A different answer fails the run, and then the cleanup starts:

1. **Start of a stopped app.** The run deploys again in the same folder. First, the CLI must have saved the ID of the app there. Without it, the run ends with `BLOCKED`. If a second app appears, the cleanup removes both.
2. **Restart.** The run sends SIGTERM to process 1 of its container. The platform must start the container again.
3. **`/etc/hosts`** must be writable in the container.
4. **Two containers** with `apps deploy --container db`.

## Tests

```sh
go test -race -short ./test/platform/reliability/...           # 15 seconds, no Docker
go test -run RealImage -v ./test/platform/reliability/         # 3 minutes, real image
```
