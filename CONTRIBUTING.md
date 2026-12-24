# Contributing

You need Docker. For the tests and the generator, you also need Go. `go.mod` has the version.

## Commands

| Command | What it does | Needs |
|---|---|---|
| `make image` | Builds the image, and runs the fast tests of its program | Docker |
| `make local` | Starts the local setup | Docker |
| `make psql` | Connects to the database of the local setup | Docker |
| `make test-fast` | Runs the tests without containers | Go |
| `make test-image` | Runs the tests of the real image | Go, Docker |
| `make test` | Runs all tests | Go, Docker |
| `make generate` | Writes the settings table into the README | Go |

## Local setup

`make local` starts three things:

| Service | Address | State |
|---|---|---|
| Database | Only for containers of the same app: `make psql` | Works. The password is `local-password`. |
| S3 stand-in | `https://localhost:9000`, with its own certificate | The image does not use it yet. |
| Webhook viewer | `http://localhost:8080` | The image does not use it yet. |

Do not give the database the address of the S3 stand-in. The image then refuses to start, because it cannot make backups yet.

`docker compose down` stops everything, and keeps the data. `docker compose down -v` also deletes the data.

## Structure

Each part has one responsibility:

| Folder | Responsibility |
|---|---|
| `internal/supervisor` | Starts and stops the other parts in order |
| `internal/settings` | All settings, and their checks |
| `internal/message` | All texts for the customer |
| `internal/start` | Selects start, create, or refuse. Locks the volume. The only part that writes to an empty volume. |
| `internal/server` | Runs the Postgres programs. The only part that knows their options. |
| `internal/access` | Passwords, and who can connect |
| `internal/backup` | Only says if S3 can have a backup. It has no backup tool yet. |
| `test/image` | Tests of the real image |
| `test/check` | The standard check, for the end of each test |
| `test/s3`, `test/writer` | S3 stand-in, and a writer that finds lost rows |
| `test/reference` | A plain Postgres with backups. It tests the test tools, and is not the product. |

**If a part is not sure, it refuses.** The image never creates a database when a backup can exist.

## Add a setting

1. Add one entry in `internal/settings`. A secret needs `Secret: true`.
2. If no part uses the setting yet, add it to the `notReady` list, and to the README.
3. Run `make generate`. A test fails if the table is old. Do not edit the table by hand.

A problem or a log line never contains the value of a setting.

## Add a message

1. Add one entry in `internal/message`. It says what happened, what it means for the data, and what to do next.
2. Use a new code. Never change a code, and never use it again.
3. Use `Refusal` only if the volume did not change.
4. Add the code to [docs/messages.md](docs/messages.md).

A test checks the format of the code, and the length of the sentences. No test compares the guide with the code yet.

## Add an extension

1. Add the package to the `Dockerfile`.
2. Add a question with a known answer in `test/check/extensions.go`. Without it, a test fails.
3. If it needs a preload, add it to the `preload` list in `internal/server`.
4. Add it to [docs/extensions.md](docs/extensions.md).

Never remove an extension inside a major version. Existing databases can need it.

## Tests

- Tests with containers run in parallel, and remove what they create. After an interrupted run, find the rest with the label `magic-postgres-test`:

  ```sh
  docker ps -a --filter label=magic-postgres-test
  docker volume ls --filter label=magic-postgres-test
  ```

- End each new image test with `StandardCheck`. It names the parts that the image does not have yet.
- Do not repeat a failed test until it passes. An unstable test is a bug.
- `BUNNY_S3_ENDPOINT`, `BUNNY_S3_ZONE`, and `BUNNY_S3_KEY` send the S3 behaviour tests to a real zone. The tests write to it, and it can cost money. Use only a test zone.

## Commits

Write the design decision and the rejected options in the commit message. Plans stay in the local folder `plans`, which git ignores.
