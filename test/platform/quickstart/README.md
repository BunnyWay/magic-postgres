# The quick start from the text of the README

This tool does the quick start on Magic Containers with the commands from the text. **It has no copy of a command.** It gives the evidence for `quick-start/readme` and `retention/default-days` of the [live tests](../README.md).

**State: tested with a stand-in for the CLI only.** Nobody ran it on Magic Containers yet.

```sh
go build -o /tmp/quickstart ./test/platform/quickstart/cmd/quickstart
/tmp/quickstart run -dir "$HOME/.local/state/magic-postgres-quickstart/NAME" -cli /PATH/bunny -home "$HOME" -profile PROFILE \
  -image NAME:TAG@sha256:DIGEST -registry ID -public-registry ID
/tmp/quickstart cleanup -dir FOLDER -cli /PATH/bunny -home "$HOME" -profile PROFILE    # after a kill
```

**`run` costs money.** It makes one zone and one app for each template, with names that start with `mpg-`. It has no public endpoint.

| Option | Meaning |
|---|---|
| `-dir` | A new folder outside of a repository, also behind a link. No folder above it can have `.env`, `.bunny`, or `bunny.jsonc`, because the CLI looks there too. |
| `-cli` | The CLI with the version that the README names. With a different version, nothing starts. |
| `-image` | The image under test: from GHCR, or `bunnyway/magic-postgres` on Docker Hub |
| `-registry` | Can read the image from GHCR. The public image does not use it. |
| `-public-registry` | The registry of Docker Hub without a login, for the public image and for the test app |
| `-template` | `sidecar` or `standalone`. The default is both, one after the other. |

## What it does

| Section | Sidecar | Standalone |
|---|---|---|
| Guide: "Storage zone" | Yes | Yes |
| README: "Quick start" | Yes | No. The commands for this template are in "Deploy" of the guide. |
| README: "Check that it works" | Yes | Yes |
| README: "Connect your app" | Yes | No, there is no app |
| Guide: "A setting that is not a secret", without the approval of a restore | No | Yes |
| Guide: "A secret" | For `DATABASE_URL` | For `POSTGRES_PASSWORD` |
| Guide: "The password of the user `app`" | Yes | No |

- **It changes only these parts:** the image, the `REPLACE_` values, the secrets, and the example name of the zone.
- **Limit:** the first good query must come in 300 seconds after the first command. The zone exists before.
- **First backup:** `first_backup_s` is the time when the tool saw the backup. It looks only after the first good query, so the backup can be earlier. This time has no limit.
- **Folder:** the deploy starts only in the folder of the new template, and only if this folder has no `.bunny`. So it changes no foreign app.
- **Days:** the line `Deletion` must show the default number of `BACKUP_DAYS` from the README.
- **Passwords:** after a change, only the new one works.
- **Secrets** are only in `private` in the folder of the run, with the mode 600. The cleanup deletes it first. The log does not show them.
- **Names:** each name has the random ID of the run. The tool proves that a name is free before it creates something. The cleanup refuses a ledger with a different name.
- **Cleanup:** three looks in a row must prove the end. No list has the app or the zone, the app gives 404, and its list of volumes is empty.

The evidence is `evidence/summary.json`, with the digest, the version of the CLI, and the SHA-256 of the text. The text is the README, the guide, both templates, and `check.sh`. A change of the text during the run is a failure. `not_proven` names the open parts.

## After a change of the text

`TestText` reads the real files. If it fails, the tool does not understand the new text. The error names the section and the command. Correct the text, or change the shapes at the start of [`text.go`](text.go):

- Each command in a section needs one shape, in the same order. So a new command is an error too.
- A `*` in a shape is one plain value. All else must be equal. So an added `echo` or `--dry-run` is an error.
- `~/NAME` in a shape is one folder in the home folder. It must be the same in all commands of the section.
- A command must be on one line. A backslash at the end is an error.
- The README must name the version of the CLI in its install command, and the good values of the status.

The console needs a terminal, so the tool works only on Linux.
