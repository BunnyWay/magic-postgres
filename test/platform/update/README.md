# Update and rollback on Magic Containers

One private app with a 1 GB volume gets a new image, and then the first image again. The major version of Postgres stays the same.

**State: tested only with a stand-in for the platform.** Its SQL ran on real Postgres in local images. Nobody ran it with bunny.net.

**Blocked:** only one image has a persistence run on the platform. A run needs two.

## What it proves

| Moment | Proof |
|---|---|
| Before | For each image: the manifest has the digest, a reader without a login is refused, and a persistence run of its own passed |
| Update | Same app and volume. New digest and registry on the platform. Other program or packages in the container. New start of Postgres. |
| Rollback | The same, and the container has exactly the program and packages of the first image |
| Each time | All rows, also those from the target. Five extensions with their versions, and known answers from four of them. All B-tree indexes. |
| End | The app and the volume are gone, with the cleanup of [reliability](../reliability/README.md) |

The run stops if an app, a volume, or a registry is not the expected one.

## Run

Do a `persistence` run for each image first. Then save this file outside of the repository:

```json
{
  "profile": "default", "registry": "1249", "minutes": 45, "allowance_usd": 2, "outside_usd": 60,
  "initial": {
    "image": "ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST",
    "manifest": "/PATH/initial.json", "anonymous_status": 401, "checked_at": "2026-12-25T12:00:00Z",
    "canary": "/ROOT/RUN/evidence/summary.json"
  },
  "target": {"image": "", "manifest": "", "anonymous_status": 0, "checked_at": "2026-12-25T12:00:00Z", "canary": ""},
  "rollback": "the image of initial again"
}
```

- `manifest` has the exact bytes from the registry.
- `checked_at` is the time of `anonymous_status`, 24 hours ago at most.
- `outside_usd` is the sum for all runs outside of the root folder.

```sh
go build -o "$up/update" ./test/platform/update/cmd/update    # $up is the folder from the guide of reliability
"$up/update" plan -spec FILE
"$up/update" run -spec FILE -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or the cleanup is incomplete:
"$up/reliability" cleanup -dir "$up/runs/RUN" -cli "$(command -v bunny)" -home "$HOME"
```

The result is `evidence/update.json` in the folder of the run. The app has the name `mpg-rel-RUN-persistence`, because the cleanup accepts only this form.

## Times

- `command_seconds`: the command.
- `proven_seconds`: from the command to all proofs. The downtime is shorter. A look happens each `poll_seconds`.

## Counts from the log

The run asks only for the log of its own app, and keeps only numbers: starts (`MP201`), clean stops (`MP215`), and unclean stops. They never decide about the result.

`state` is `counted` only if the log has exactly the expected starts. With each other state, the numbers mean nothing.

## Unknown on the platform

1. **Update of a running app.** The new container can start before the old one stops. The image must then wait or refuse with `MP208`, and the platform must try again.
2. **The new image in `bunny.jsonc`.** The guide says that a second deployment changes only the image. No run proved it.
3. **The names inside `items[].message` of the log**, and how late a line appears. The count looks at all texts, so a line that is there two times gives `unclear`.

## Tests

```sh
go test -short -race ./test/platform/update/...    # 15 seconds, no Docker, no network

# With Docker: the complete run with two images, and damage that the facts must find.
# It pulls neither image. Without the variable, it builds the project.
# Without a second name, the target is the first image with a changed program.
UPDATE_TEST_IMAGES="INITIAL TARGET" go test -run TestReal -v ./test/platform/update
```
