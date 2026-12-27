# The quick start from the text of the README

This tool does the quick start on Magic Containers with the commands from the text. **It has no copy of a command.** It gives the evidence for `quick-start/readme` and `retention/default-days` of the [live tests](../README.md).

**State: an earlier text passed on Magic Containers with the CLI 0.25.1, with an older image. The steps 2 and 3 of the README are new, and passed only with a stand-in.** The first good query came after 19 to 36 seconds, and the first backup was visible after 26 to 41 seconds.

**Open: the check of the days.** The status of that image has no number of days, so the complete script failed at this check. A temporary build without this check did the steps after it. It read `BACKUP_DAYS` in the container and not in the status. The next run needs a newer image.

```sh
go build -o /tmp/quickstart ./test/platform/quickstart/cmd/quickstart
/tmp/quickstart run -dir "$HOME/.local/state/magic-postgres-quickstart/NAME" -cli /PATH/bunny -home "$HOME" -profile PROFILE \
  -image NAME:TAG@sha256:DIGEST -registry REGISTRY_ID -public-registry REGISTRY_ID
/tmp/quickstart cleanup -dir FOLDER -cli /PATH/bunny -home "$HOME" -profile PROFILE    # after a kill
```

**`run` costs money.** It makes one zone and one app for each template, with names that start with `mpg-`. It has no public endpoint.

| Option | Meaning |
|---|---|
| `-dir` | A new folder outside of a repository, also behind a link. Its path has no colon. No folder above it can have `.env`, `.bunny`, or `bunny.jsonc`, because the CLI looks there too. |
| `-cli` | The CLI with the version that the README names. With a different version, nothing starts. |
| `-image` | The image under test: `bunnyway/magic-postgres:TAG@sha256:DIGEST`, or an older image from a private registry |
| `-registry` | Can read the image from the private registry. The image from Docker Hub does not use it. |
| `-public-registry` | The registry of Docker Hub without a login, for the image from Docker Hub and for the test app |
| `-template` | `sidecar` or `standalone`. The default is both, one after the other. |

## What it does

| Section | Sidecar | Standalone |
|---|---|---|
| README: "1. Create a storage zone for the backups" | Yes | Yes |
| README: "2. Write two files", and "3. Check the files, and deploy" | Yes | No. The commands for this template are in "Deploy" of the guide. |
| README: "Check that it works" | Yes | Yes |
| README: "Connect your app" | Yes | No, there is no app |
| Guide: "A setting that is not a secret", without the approval of a restore | No | Yes |
| Guide: "A secret" | For `DATABASE_URL` | For `POSTGRES_PASSWORD` |
| Guide: "The password of the user `app`" | Yes | No |

- **It changes only these parts:** the image, the `REPLACE_` values, and the example name of the zone. The README makes the passwords of the sidecar itself, and the tool makes the ones of the standalone template.
- **Files:** the tool saves the `bunny.jsonc` from the README. Both files must be equal to the template of the sidecar, without its comments. If not, nothing starts, and `TestText` fails.
- **Missing secret:** the two checks of the files must show nothing, and the dry run must say `Dry run complete`. If not, the tool does not deploy.
- **First query:** `first_query_s` is the time from the first command to the first good query. The zone exists before. A slow query is no failure. The tool stops after 15 minutes without a good query, because the run then hangs.
- **First backup:** `first_backup_s` is the time when the tool saw the backup. It looks only after the first good query, so the backup can be earlier. This time has no limit.
- **Folder:** the deploy starts only in the folder of the new template, and only if this folder has no `.bunny`. So it changes no foreign app.
- **Days:** the line `Deletion` must show the default number of `BACKUP_DAYS` from the README.
- **Passwords:** after a change, only the new one works.
- **Two instances:** after a change of a setting, the old and the new instance exist for about 25 seconds. `apps console` then ends with `Pass --pod`, or asks which one. The tool tries again.
- **Restarts of the app:** the test app stops if it cannot connect. In the live runs, it connected 45 seconds to 2 minutes after the creation of the user or the change of the password.
- **Secrets** are only in `private` in the folder of the run, with the mode 600. The cleanup deletes it first. The log does not show them.
- **Names:** each name has the random ID of the run. The tool proves that a name is free before it creates something. The cleanup refuses a ledger with a different name.
- **Cleanup:** three looks in a row must prove the end. No list has the app or the zone, the app gives 404, and its list of volumes is empty.

The evidence is `evidence/summary.json`, with the digest, the version of the CLI, and the SHA-256 of the text. The text is the README, the guide, both templates, and `check.sh`. A change of the text during the run is a failure. `not_proven` names the open parts.

## After a change of the text

`TestText` reads the real files. If it fails, the tool does not understand the new text. The error names the section and the command. Correct the text, or change the shapes at the start of [`text.go`](text.go):

- Each command in a section needs one shape, in the same order. So a new command is an error too.
- A `*` in a shape is one plain value. All else must be equal. So an added `echo` or `--dry-run` is an error.
- `~/NAME` in a shape is one folder in the home folder. It must be the same in all commands of the section.
- A command must be on one line. A backslash at the end is an error. Only the lines from `<<END` to `END` belong to the command before them.
- The README must name the version of the CLI in its install command, and the good values of the status.

The console needs a terminal, so the tool works only on Linux.
