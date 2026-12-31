# Contributing

We maintain Magic Postgres. It is tested and ready to use. It is currently an unofficial bunny.net project. Our maintenance is not official bunny.net support, and we promise no response time. Issues, questions, and pull requests are welcome.

**Report a vulnerability in private,** and not in an issue or a pull request: see the [security policy](SECURITY.md).

**You need no bunny.net account.** All tests of the commands below run on your computer, with stand-ins for the storage and the webhook.

For an issue, write the `MP` code, the lines with `[magic]` from the log, and the output of `magic-postgres status`. Remove passwords, keys, and addresses first.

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
| `make generate` | Writes the settings into the README and the Dockerfile | Go |

## Local setup

`make local` starts two services:

| Service | Address | State |
|---|---|---|
| Database | Only for containers of the same app: `make psql` | Works. The password is `local-password`. |
| S3 stand-in | `https://localhost:9000`, with its own certificate | Works. It keeps the backups in memory. |

The database uses a real address of Bunny S3, which leads to the stand-in. After a restart of only the database with an empty volume, it refuses with `MP420`. Use `docker compose down -v` to start again.

`docker compose down` stops everything, and keeps the data. `docker compose down -v` also deletes the data.

## Structure

Each part has one responsibility:

| Folder | Responsibility |
|---|---|
| `internal/supervisor` | Starts and stops the other parts in order |
| `internal/settings` | All settings, and their checks |
| `internal/message` | All texts for the customer |
| `internal/start` | Selects start, create, restore, copy a primary, follow a primary, or refuse. Locks the volume. The only part that creates a new database. |
| `internal/replica` | On the primary: manages the replication role, the physical slot and its WAL limit. On the replica: makes the copy of the primary, proves it before each start, and deletes only its own incomplete copy. Reads the replication state on both. |
| `internal/restore` | Brings a database back to an empty volume: the approval, the plan, the replay, and the proof of the result |
| `internal/collation` | Finds text indexes that can have the wrong order. It changes nothing. |
| `internal/server` | Runs the Postgres programs, and has their options. Only the replay of `internal/restore` starts Postgres on its own. |
| [`internal/tuning`](internal/tuning/README.md) | Sets WAL limits for new databases. The benchmarks use `capture` to read PostgreSQL settings and resource limits. |
| `internal/access` | Passwords, and who can connect |
| `internal/tlsconfig` | Certificates, keys, and allowed networks. The only part that makes and stores certificates. |
| `internal/acmecert` | Requests to an ACME authority: when, for which names, and the account key. See its [README](internal/acmecert/README.md). |
| `internal/backup` | Archive, schedule, checks, and deletion of the backups. Protects the volume in an S3 outage. It runs pgBackRest, and `internal/restore` does too. |
| `internal/alerts` | Sends events to the webhook. The only part that connects to it. |
| `internal/control` | The socket for the commands in the console |
| `internal/operations` | Connects the commands with the backups and the webhook |
| `cmd/magic-postgres` | The program, and the output of the commands |
| `tools/generate` | `make generate`: writes the settings into the texts and the Dockerfile. Not in the image. |
| `tools/local` | The S3 stand-in of `make local`. Not in the image. |

[AGENTS.md](AGENTS.md#test-tools) has the folders of the tests, and the first file to read for a usual change.

The list in `test/imports/imports_test.go` says which parts can import each other. A new import needs an entry there, and a reason in the commit message.

**If a part is not sure, it refuses.** The image never creates a database when a backup can exist.

## Design for Magic Containers

Tune PostgreSQL for the gVisor runtime. Check [volume detection](internal/tuning/README.md) before you use host measurements.
Give operators only PostgreSQL hints they can act on in Magic Containers.
Keep standalone deployments compatible. A restore approval permits recovery on one volume only. It never authorizes replica promotion.

## Add a setting

1. Add one entry in `internal/settings`. A secret needs `Secret: true`, and never has a default. A setting only for tests needs `Test: true`. `First: true` puts it into the first table, for what people probably change.
2. Add a setting only together with the part that uses it. If it can have no effect, give a warning such as `MP103`.
3. Run `make generate`. It writes the [tables of the README](README.md#settings), and `ENV` of the Dockerfile. Docker Hub shows the README, and Magic Containers reads the tables there. A test fails if one is old. Do not edit them by hand.

A problem or a log line never contains the value of a setting.

## Add a message

1. Add one entry in `internal/message`. It says what happened, what it means for the data, and what to do next.
2. Use a new code. Never change a code, and never use it again.
3. Use `Refusal` only if the volume did not change.
4. Add the code to [docs/log-codes.md](docs/log-codes.md).

5. If a program must know it, add an event to `signals` in `internal/supervisor/operations.go`, and to [docs/webhook.md](docs/webhook.md). A refusal is always an event.

A test checks the format of the code, and the length of the sentences. No test compares the guide with the code yet.

## Change the version of pgBackRest

Its answers decide if a database starts, so the `Dockerfile` has a fixed version.

1. Change `PGBACKREST` in the `Dockerfile`.
2. Run `go test ./test/image -run 'TestTool|Deletion'`. It compares the answers and the failures with the ones that the image understands. `Deletion` needs the network, because it installs `faketime`.
3. If the format is new, read the difference first. Then run the test again with `RECORD=1`, and run `make test`.

The archive command must contain the word `pgbackrest`. If not, the tool refuses to make a backup.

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
- Optional: `BUNNY_S3_ENDPOINT`, `BUNNY_S3_ZONE`, and `BUNNY_S3_KEY` send the S3 behaviour tests to a real zone. The tests write to it, and it can cost money. Use only a test zone.
- `test/platform` has tests for Magic Containers. They need an account, and cost money. A pull request does not need them.
- `test/docs` checks links and public text in the README, guides, templates, and messages. It rejects commit IDs, image digests, and test dates.

## Commits

Write the design decision and the rejected options in the commit message. Plans stay in the local folder `plans`, which git ignores.

## Pull requests

1. Make a fork, and a branch in it.
2. Run `make test-fast`, and the tests that your change can affect. `make test` runs all tests, and needs much time.
3. Say in the pull request what you changed, why, and what you tested.

GitHub runs all tests for each pull request, and again for each update. For an external contributor, the run waits for the approval of a maintainer. The tests get no secrets, and can only read the code.

Your contribution gets the [MIT license](LICENSE) of this project.

## For maintainers

These steps need rights in this repository: [images and release tags](docs/maintainers/publishing.md), [release gates](docs/maintainers/release-gates.md), and [versions](docs/maintainers/versioning.md).
