# The quick start from the text of the README

This tool runs the commands from the README and deployment guide on Magic Containers.
The [live list](../README.md) uses it for `quick-start/readme`, `quick-start/secret-name` and `retention/default-days`.

**Previous live results** cover the earlier tool with image `19.0-v2` and CLI 0.25.1 in IT. The storage zone was in DE.
The current tool passed on Magic Containers: the digest check, the public TLS write and the refusal with `MP105`.

- **Standalone:** seven runs, also with the text before the step for a second try of `psql`. In each one, the first `psql` from the own computer failed with `No route to host`. The tool tried again, and the login worked 11 to 18 seconds after the first try. The first two runs did not do the first query at the prompt.
- **Sidecar:** four runs.

**`run` costs money.** Each template creates one app with a volume. The default runs also create one storage zone each.
The standalone app opens a public endpoint and requests a certificate from Let's Encrypt. It needs Docker for `psql`.

```sh
go build -o /tmp/quickstart ./test/platform/quickstart/cmd/quickstart
/tmp/quickstart run -dir "$HOME/.local/state/magic-postgres-quickstart/NAME" -cli /PATH/bunny -home "$HOME" -profile PROFILE \
  -image NAME:TAG@sha256:DIGEST -public-registry REGISTRY_ID -region REGION
/tmp/quickstart cleanup -dir FOLDER -cli /PATH/bunny -home "$HOME" -profile PROFILE    # after a kill
```

| Option | Meaning |
|---|---|
| `-dir` | A new folder outside of a repository, also behind a link. Its path has no colon. No folder above it can have `.env`, `.bunny`, or `bunny.jsonc`, because the CLI looks there too. |
| `-cli` | The CLI with the version that the README names. With a different version, nothing starts. |
| `-image` | The image under test: `bunnyway/magic-postgres:TAG@sha256:DIGEST` |
| `-public-registry` | The registry of Docker Hub without a login, for the image and for the test app |
| `-region` | One region of the [shared setting](../README.md#regions). It replaces the region of the text. The setting also has the region of the zone. |
| `-template` | The default runs `sidecar` and `standalone` in order. Select either one or `secret-name` for a single run. |

## What it does

### Manual walk and automated checks

The standalone part of `quick-start/readme` covers the functional steps of the v2 walk.

| Manual step | Automated check |
|---|---|
| Create a folder, app link, password and configuration | Run the README setup. Check the empty app link and mode `600` of `.env`. Compare the configuration with the template. |
| Deploy and check the image | Run `bunny apps deploy`. Check the image digest and the regions of the app and volume. |
| Run the first query in the console | Repeat the guide query until it returns the PostgreSQL major version. |
| List endpoints and read the password | Wait for an IPv4 address on port 5432. Read the password from `.env` without printing it. |
| Connect from the local computer | Start `psql` from `postgres:19-trixie` with `sslmode=require`. Answer the prompt and check `SELECT version();`. Retry while the endpoint starts. |
| Check TLS and write a row | Check the current connection in `pg_stat_ssl`. Create a table and check the value from `INSERT ... RETURNING`. |
| Quit, list and delete the app | Send Ctrl-D to `psql`. After the guide checks, find and delete the app. Verify removal of the app, volume and endpoint. |
| Measure the walk by hand | Record manual times separately. The tool cannot measure how long a person needs to read and type. |

Both runs use an installed CLI with a login. Neither checks installation or sign-in on a clean computer.

The tool also checks that backups are off at first. It enables them and reads the same row through the console.
It then changes the backup retention period and the password of `postgres`.

### Secret name refusal

`quick-start/secret-name` uses the standalone configuration without an endpoint or `.env`.
The app must receive the literal secret name as `POSTGRES_PASSWORD` on a new volume.
The log must show `REFUSED MP105` and exit code 1.
The check rejects database creation (`MP202`), startup (`MP201`), password generation (`MP601`) and a visible password.
It does not test an existing database.

### Sidecar

1. "Storage zone", "Write two files", "Check the files, and deploy", and "Check that it works".
2. "Connect your app (sidecar)", "The password of the user `app`", and "A secret" for `DATABASE_URL`.

No run starts the commands of "Deploy with a template". `TestText` only compares their text.

### Run details

- **The default runs change only these parts:** the image, the names, the region, the `REPLACE_` values, and `ADDRESS`. The text itself makes all first passwords.
- **Files:** the `bunny.jsonc` of the README must be equal to the template with a public endpoint, without the registry, the backups, and the list of addresses. Both files of the sidecar must be equal to their template, without its comments. If not, nothing starts, and `TestText` fails.
- **Own computer:** `own_computer` is `pass` or `fail`, and `own_computer_s` is the time from the first command to the first public query result or failure. **An image that is closed by default fails here,** after the first query. The error names the step.
- **Public address:** the standalone app is open to everybody with the password for some minutes. The password is random, and the data is test data.
- **Registry:** the README names none, so the CLI selects it. Only the sidecar proves the pull without a login.
- **Sidecar file checks:** the two checks of the files must show nothing, and the dry run must say `Dry run complete`. If not, the tool does not deploy.
- **First query:** `first_query_s` is the time from the first command to the first good query. The zone of the sidecar exists before. A slow query is no failure. The tool stops after 15 minutes without a good query, because the run then hangs.
- **First backup:** `first_backup_s` is the time when the tool saw the backup. It looks only after the first good query, so the backup can be earlier. For the standalone app, it includes the connection from the own computer and the new zone. This time has no limit.
- **Folder:** the deploy starts only in the new folder, and only if its `.bunny/app.json` is empty. So it changes no foreign app. Without this file, the CLI can use the app of a folder above.
- **Days:** the line `Deletion` must show the default number of `BACKUP_DAYS` from the [README](../../../README.md#settings).
- **Passwords:** after a change, only the new one works.
- **Two instances:** after a change of a setting, the old and the new instance exist for about 25 seconds. `apps console` then ends with `Pass --pod`, or asks which one. The tool tries again.
- **Restarts of the app:** the test app stops if it cannot connect. In the live runs, it connected 45 seconds to 2 minutes after the creation of the user or the change of the password.
- **Secrets** are only in `private` in the folder of the run, with the mode 600. The cleanup deletes it first. The log does not show them.
- **Names:** each name has the random ID of the run. The tool proves that a name is free before it creates something. The cleanup refuses a ledger with a different name. If two apps or two zones have one name, the tool deletes none of them, and a person must look.
- **Isolation:** the zone must have no pull zone, and the app of the sidecar no endpoint. If not, the run fails.
- **Limits:** the test ends after 90 minutes. The cleanup then has 60 minutes more.
- **Shared parts:** the wait, the record on the disk, and the cleanup are in the [common base](../base/README.md). The tool has its own form of `ledger.json`.
- **Cleanup:** it needs the recorded version of the CLI. An app with a volume that is not planned stays, and a person must look. Three looks in a row must prove the end. No list has the app or the zone, the app gives 404, its list of volumes is empty, and its public address does not answer on port 5432. The tool sends nothing to this address. Only a refused connection, no route to the host, or no answer in 5 seconds is a proof. If nobody could read the address before the deletion, this cleanup and each later one are a failure. Then a person must look.

The evidence is `evidence/summary.json`, with the digest, the version of the CLI, and the SHA-256 of the test inputs.
The inputs include the instructions, commands, settings, templates and `check.sh`.
The test skips prose in Features, Roadmap and A public endpoint for your app.
These sections are outside the walkthrough. Code blocks, inline settings and tables still count.
A change to these inputs during the run stops the test. `not_proven` names the open parts.

## After a change of the text

`TestText` reads the real files. If it fails, the tool does not understand the new text. The error names the section and the command. Correct the text, or change the shapes at the start of [`text.go`](text.go):

- Each command in a section needs one shape, in the same order. So a new command is an error too.
- A `*` in a shape is one plain value. All else must be equal. So an added `echo` or `--dry-run` is an error.
- `~/NAME` in a shape is one folder in the home folder. It must be the same in all commands of the section.
- A command must be on one line. A backslash at the end is an error. A line that ends with `&&` continues on the next one, and the lines from `<<END` to `END` belong to the command before them.
- The README must name the version of the CLI in its install command, and the version of a good query. The guide must have the good values of the status.

The console needs a terminal, so the tool works only on Linux.
