# Guide for coding agents

Magic Postgres is a container image with one PostgreSQL database for bunny.net Magic Containers. The program `cmd/magic-postgres` starts Postgres, makes backups to S3, and restores a lost volume. It must never lose or replace the data of a customer. **If a part is not sure, it refuses.** A guess, a default for an unknown state, or a retry that hides a failure is a bug here.

[CONTRIBUTING.md](CONTRIBUTING.md) has the [commands](CONTRIBUTING.md#commands), the [parts of the product](CONTRIBUTING.md#structure), and the steps to add [a setting](CONTRIBUTING.md#add-a-setting), [a message](CONTRIBUTING.md#add-a-message), or [an extension](CONTRIBUTING.md#add-an-extension). Read its section first for these tasks. This file does not repeat them.

## Change the product

| To change | Read first | Then |
|---|---|---|
| Start, create, restore, or refuse | `internal/start/decide.go` | `prepare` in `internal/supervisor/supervisor.go` collects the facts |
| What counts as an empty, damaged, or wrong volume | `internal/start/volume.go` | `internal/supervisor/volume.go` |
| A restore: steps and proof | `internal/restore/engine.go` | `internal/restore/plan.go`, and `internal/supervisor/restore.go` for the settings and messages |
| The approval of a restore | `internal/restore/approval.go` | `internal/supervisor/recovery.go` |
| Schedule and upload of the backups | `internal/backup/runner.go` | `internal/backup/service.go` |
| Deletion of old backups | `internal/backup/expire.go` | `test/platform/retention/README.md` |
| The automatic certificate | `internal/acmecert/README.md` | `internal/supervisor/renewal.go` |
| Own and self-signed certificates, and `ALLOWED_IPS`. `Outside` in `internal/settings/load.go` has the rule that opens the database. | `internal/supervisor/outside.go` | `internal/tlsconfig/manager.go`, `internal/access/outside.go` |
| `magic-postgres status` | `internal/control/status.go` | `internal/operations/snapshot.go` has the values, `cmd/magic-postgres/command.go` the text |
| Events of the webhook | `internal/supervisor/operations.go` | `docs/webhook.md` |
| Options of Postgres | `internal/server/server.go` | |
| The check of the sort order | `internal/collation/decide.go` | `internal/supervisor/order.go` |
| Workflows and scripts of a release | `docs/maintainers/publishing.md` | `.github/scripts/test.sh` |

## Test tools

| Folder | What it tests, or gives to tests | First file to read |
|---|---|---|
| `test/image` | The real image: start, refusals, backup, **restore**, access, update | The test of the subject, for example `test/image/restore_test.go` for a restore. `test/image/image.go` has the common functions. |
| `test/restore` | Only the engine of `internal/restore`, with the real pgBackRest and Postgres, and without the start of the image | `test/restore/restore_test.go`, with the helpers in `test/restore/fixture_test.go` |
| `test/collation` | `internal/collation` with volumes of the official images | `test/collation/collation_test.go` |
| `test/check` | The standard check for the end of a test, and one question for each extension | `test/check/check.go` |
| `test/docker` | Containers, volumes, and networks for tests, with their removal | `test/docker/docker.go` |
| `test/s3` | S3 stand-in that behaves like Bunny S3, with failures on request | `test/s3/server.go` |
| `test/writer` | A writer that finds lost rows | `test/writer/writer.go` |
| `test/acme` | Stand-in for the authority of the certificates | `test/acme/server.go` |
| `test/reference` | A plain Postgres that tests the test tools. It is not the product. | `test/reference/reference.go` |
| `test/docs` | The guides, the public texts, and this file | `test/docs/public_test.go` |
| `test/imports` | Which parts of the product can import each other, and which live tools | `test/imports/imports_test.go`, `test/imports/tools_test.go` |
| `test/scale` | Backup and restore of a large database | `test/scale/README.md` |
| `test/tuning` | Compares limits for the change files. It measures only. | `test/tuning/README.md` |
| `test/manualrestore` | A restore by hand with a script, and the commands of `docs/restore-backup-to-your-own-server.md`. Its folder `host` has the live tool `drill`, also for the big restore by the image. | `test/manualrestore/host/README.md` |
| `test/platform` | All live tests on Magic Containers. The next rows have its tools. | `test/platform/README.md` |
| `test/platform/live` | The list of the live tests, and the command that starts the tools | `test/platform/live/list.go` |
| `test/platform/quickstart` | Quick start from the text of the README, also from the own computer, the sidecar from the guide, and the default days of the backups | `test/platform/quickstart/README.md` |
| `test/platform/reliability` | Restart, sidecar, outage of S3, missing volume, volume in a wrong folder, events, extensions, data moves, and soak | `test/platform/reliability/README.md` |
| `test/platform/replica` | Read-only replica, copy time, external reads and address rules | `test/platform/replica/README.md` |
| `test/platform/recoveryguard` | Guard of an empty volume. Its command `nativestart`: the same guard at the start by the platform, the restore by the image, the write load, and the deletion of old backups | `test/platform/recoveryguard/README.md`, and `test/platform/recoveryguard/NATIVE.md` for `nativestart` |
| `test/platform/update` | Update and rollback, also after a crash and during an outage of S3 | `test/platform/update/README.md` |
| `test/platform/rpo` | Crash, and the rows that it loses | `test/platform/rpo/README.md` |
| `test/platform/tls` | Access from outside, and the automatic certificate | `test/platform/tls/README.md` |
| `test/platform/retention` | Deletion of old backups | `test/platform/retention/README.md` |
| `test/platform/base`, `test/platform/checks` | No test of its own on the platform: the common base of the tools, and the checks that they share. The next table has the parts. | `test/platform/base/README.md` |

**A new live test:** read [Add a test](test/platform/README.md#add-a-test) first. Each test is one file in `test/platform/live/tests`, and starts the tool of its subject in the table above. The README of each tool has its rules and its local tests. A restore on Magic Containers is in `test/platform/recoveryguard/NATIVE.md`.

The live tools share these parts. Use them, and do not write a copy:

| Part | File |
|---|---|
| `Spec.Command`: the commands of the CLI that list, create, or delete a resource. `HelpVersion`: the version of the CLI. | `test/platform/command.go` |
| `Regions`: the one setting for the regions of new runs, and of their storage zones | `test/platform/region.go` |
| `ParseList`: reads a list of apps or zones, and refuses an unknown form | `test/platform/parse.go` |
| `Target.Compare`: proves that exactly the planned app runs | `test/platform/observe.go` |
| `Plain`: an error with only our own text. The output of the CLI can have secrets, so it never goes into an error or a log. | `test/platform/command.go` |
| `PublicRepository`, `Shown`, `Digest`: names of images | `test/platform/spec.go` |
| The runner: starts the CLI with a time limit, looks for secrets, asks the tool if a command is permitted, and sends a long script in parts | `test/platform/base/README.md` |
| `Ledger`: the names of all resources, on the disk before each creation. `Session`: creates and proves them, and does the cleanup. | `test/platform/base/README.md` |
| `Account`: the account of the CLI in memory, only for tests. `Faults`: the common faults. Each tool with this account tests all of them. | `test/platform/base/README.md` |
| `Sum`: the sum of the texts with the commands for a customer. Each shared check is one folder in `test/platform/checks`. | `test/platform/checks/guides/guides.go` |
| `Fixture`: backups from past days, and the rule for the old ones | `test/platform/checks/history/history.go` |
| `files.Zone`: reads and compares all files of a storage zone. The tool gives the right to write. | `test/platform/checks/files/files.go` |
| The facts of a database: its rows, five extensions with known answers, and all indexes | `test/platform/checks/facts/facts.go` |
| `load.Load`: orders and bulk rows in two sessions, and the search for each lost one | `test/platform/checks/load/load.go` |
| The strict search in the log of an app: codes of messages, and the approval of a restore | `test/platform/checks/applog/applog.go` |
| A crash of Postgres in a container, with its proof, and the new start | `test/platform/checks/crash/crash.go` |
| `outage.Database`: an outage of S3 for one container, change files, a backup, and the status | `test/platform/checks/outage/outage.go` |
| `gotest.Run`: starts Go tests for a live tool, and removes their containers | `test/platform/checks/gotest/gotest.go` |

## Which tests to run

Run the tests of the package that you change, and these:

| Change | Tests | Needs |
|---|---|---|
| Anything | `make test-fast`: about 2 minutes | Go |
| `internal` or `cmd` | The test functions of the subject: `go test ./test/image -run 'TestRestoreLostVolume'` | Docker, some minutes |
| `internal/restore` | `go test ./test/restore` | Docker, some minutes |
| `internal/collation` | `go test ./test/collation` | Docker |
| `Dockerfile` | `make test-image` | Docker, slow |
| A live tool | `go test -short ./test/platform/... ./test/imports`, and the test with Docker from its README | Go, then Docker |
| `docs/restore-backup-to-your-own-server.md` | `go test -run TestOwnServer ./test/manualrestore` | Docker, some minutes |
| `test/manualrestore/host`, or a package that it imports | Only the test functions that the change can affect: `DRILL_TESTS=1 go test -short -run 'TestGate' ./test/manualrestore/host`. All of them need 3 minutes and much CPU. Without the variable, `-short` skips its slow tests. `TestJobIgnores` runs only without `-short`. | Go |
| A text, a template, or a workflow | `go test ./test/docs`, and `.github/scripts/test.sh` for a workflow | Go |

`make test` runs everything, and needs much time. **The live tests need an account and cost money.** Never start one, and never change a cloud resource, without the approval of a person. Before `go test`, make sure that `RETENTION_LIVE` and `BUNNY_S3_ENDPOINT` are not set: with them and a key, it uses a real storage zone.

## Rules that the code does not show

- **Language:** Simplified Technical English in all texts, also in comments and commit messages. Short sentences, active voice, present tense, no praise. A test permits 20 words in a sentence of a message.
- **README and guides.** Use the `open-source-docs-style` writing skill when available. Keep feature names free of links. List each guide by task in [Guides](docs/guides.md).
- Keep **Non-goals and limits** after **Features**. Keep replicas and failover on the roadmap.
  Explain design choices, limits and measurements in [Test results](docs/test-results.md).
  Explain when each setting takes effect in the [deployment guide](docs/magic-containers.md).
  Keep version comparisons and upgrade steps in the changelog.
- **Public texts** are all Markdown files, the templates, and the texts in the code of the product. They have no commits, digests, dates of test runs, costs, or IDs of resources, and promise no support. Only `docs/maintainers` can have such facts. `test/docs/public_test.go` finds the common forms.
- **The README, the guides, and the templates are for the release at the top of `CHANGELOG.md`.** Write each difference that a user sees there, in the same change. Docker Hub shows the README of a release.
- **A text claims only what a test proved.** A local test is no proof for Magic Containers, and a live result counts only for its own image.
- **The commands of the README and of `docs/magic-containers.md` are a test.** After a change there, run `go test ./test/platform/quickstart`. A new command needs a shape in `test/platform/quickstart/text.go`.
- **The build of the image runs the fast tests of `internal` and `cmd`** with only these folders, `README.md`, and the `Dockerfile`. So a test there cannot read other files or import from `test`.
- Keep original recorded API answers unchanged. The examples in `test/platform/live/testdata` are synthetic test inputs.
  Keep only fields that tests read. Keep complete execution records outside the repository.
- Each new test must be able to fail: break the code one time, see the failure, and restore the code.
- If you move, add, or remove a folder of the tests, change the map above. Parts of the product and `tools` are in CONTRIBUTING.md.
