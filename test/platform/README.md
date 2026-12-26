# Tests on Magic Containers

One command does all live tests of a release on one image. It starts the tools of this folder.

## Live tests of a release

**State: tested with stand-ins only.** Each tool ran live alone, but nobody ran the complete command yet. The script for the second computer of `tls` is new too.

[`live/tests.json`](live/tests.json) is the list: 11 tests with their runs, gate, command, needs, usual time, and cost.

```sh
go build -o /tmp/live ./test/platform/live/cmd/live
options=(-image ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST    # the image of the release
  -previous ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST        # the last good image, for the update
  -commit COMMIT                                                               # 40 characters, the source of the image
  -root "$HOME/.local/state/magic-postgres-live/RELEASE"                       # not in a repository, and not below a .env
  -spent-usd N                                                                 # the sum of all runs before this release
  -limit-usd 120)                                                              # for this release

/tmp/live plan "${options[@]}"     # shows order, time, and cost. Starts nothing.
/tmp/live run "${options[@]}" -accept-staging-terms
/tmp/live table "${options[@]}"    # shows the results. Starts nothing.
```

**`run` costs money, and opens public ports for a short time.** The repository needs a clean state, `bash`, `jq`, `curl`, Docker, and a CLI with a login.

| Subject | Value |
|---|---|
| Order | The order of the list. First `update/persistence`: `update`, `tls`, and `staging-certificate` need its result. At most 4 runs at the same time, because the guard of the CLI permits 16 resources. |
| Time | About 25 hours, and 29 at most, because of the soak. All other commands need about 3 hours. The steps by hand need about 2 hours more. |
| Cost | An allowance of 92 USD. A large restore adds 270 USD. |
| Limit | Each attempt counts, also a failed one. With `-spent-usd`, the tools permit 500 USD at most. |

### Verdict

| Verdict | Code | Meaning |
|---|---|---|
| `pass` | 0 | Each test of the list passed with exactly this digest, and all resources are gone |
| `fail` | 1 | The last result of a test is a failure |
| `open` | 3 | A result is missing, or resources can be left. The table names each one. |

The code 1 also means that the command refused to start. The table is in `ROOT/table-DIGEST.md`. The log of each attempt is in `ROOT/TEST-RUN/NUMBER/log.txt`.

### Continue

- **After an interruption,** use the same command. It first cleans up. A test that passed for this digest does not run again.
- **After a failure,** read the log first. Then start this run alone: `-only basic/guard`. The table shows the number of attempts.
- **One test alone:** `-only tls`. The runs that it needs start too, if they did not pass yet.
- **`Resources can be left`:** `run` tries the cleanup again, and starts no new attempt of this run before it works.

### Staging certificate

`staging-certificate` runs only with `-accept-staging-terms`. This accepts the terms of Let's Encrypt for staging. Without the option, the verdict stays `open`. No option permits production.

### By hand

The table shows the exact steps of each open run by hand. Save the result with its files:

```sh
/tmp/live record "${options[@]}" -only quick-start/readme -result pass \
  -evidence FILE -gone FILE -value first_query_s=24 -value first_backup_s=35
```

`-gone` is the proof that all resources are gone. A value above its limit makes the result a failure.

| Run | Missing for a command |
|---|---|
| `soak/samples` | Accepted limits for the growth of the memory, and for errors in the log |
| `basic/no-volume` | A track without a volume in `reliability` |
| `retention/default-days`, `quick-start/readme` | A script that takes the commands from the text of the README |
| `load/load-and-replay` | The driver, in the repository and with tests |
| `restore-size/80gb` | Nothing. The cost needs the signature of a person. |

### Restore above 10 GB

Necessary only if `restore-size/10gb` is worse than the last large run, for each GB:

- backup, copy, or replay needs more than 10% more time;
- the peak use of a volume is more than 2% higher.

The limits are `larger_above` in the list. They come from the 10 GB run of `e8159a0`, because the 80 GB run has no result yet. After each large run, write its values there. The table then names `restore-size/80gb` as missing, or as not necessary.

### Change the list

A test fails if a run has no command and no steps by hand. A run with a command also needs a cleanup, and evidence with the digest. After a change, run `go test ./test/platform/live/...`. It needs no network and no Docker.

## Tools

| Folder | Tests |
|---|---|
| [reliability](reliability/README.md) | `update/persistence`, `soak`, `basic/sidecar`, `basic/s3-outage` |
| [recoveryguard](recoveryguard/README.md) | `basic/guard` |
| [nativestart](recoveryguard/NATIVE.md) | `basic/native-guard`, `restore` |
| [update](update/README.md) | `update` |
| [rpo](rpo/README.md) | `crash` |
| [tls](tls/README.md) | `tls`, `staging-certificate` |
| [retention](retention/README.md) | `retention` |
| [drill](../manualrestore/host/README.md) | `restore-size` |

All use the fixed total limit and the image rule of this package. Their READMEs show what passed live, and for which digest.

# The tool `platform`

This older tool plans a run, records what a person sees, and proves the cleanup. **It only plans, records, and simulates.** It never uses the network, and never starts a program. A test checks this. The live tests above do not use it.

```sh
go test -race ./test/platform/...
go run ./test/platform/cmd/platform simulate -dir /tmp/simulation
```

`simulate` does a complete run with a stand-in in memory. Its evidence always has the verdict `simulated`. Other templates: `-template standalone` and `-template scale`. `-measured` uses prices and a bill, and not an allowance.

## Rules

| Subject | Rule |
|---|---|
| Profile | Explicit in the specification. Each command contains it. For the internal account, write `default`. |
| Image | Only `ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:...`. The tool calculates the digest from the manifest. A public package stops the run. |
| Cost | All runs together cost 500 USD at most, at each size, with the runs of `test/scale`. An unknown cost refuses. |
| Size | One volume for each app, with 1 to 100 whole GB, like in the folder `templates` |
| Time | No creation after `work_hours`. `cleanup_hours` is reserved, and is part of the cost. The cleanup also works later. |
| Names | The name is on the disk before the creation starts. Each name is for one creation only. |
| Other resources | The tool never deletes a resource without a plan, or one that existed before. It saves their IDs, but not their names. |
| Deletion | Needs a list from the last 10 minutes with the same ID **and** name |
| End | Needs complete lists, 15 minutes after the last deletion |
| Commands | A fixed list in `command.go`. No text from a person becomes a command. |
| Secrets | The specification has no field for them. The run saves only the sum of an output. Errors never contain the text of another program. |

## Cost

There are two amounts: the estimate of this run, and the cost of all other runs. Each has its origin, and the evidence keeps an estimate apart from a bill.

### This run

**An allowance** is a careful guess for the whole run, with the cleanup. The examples use it. It is enough, and exact prices are not necessary:

```json
"limit_usd": 10, "allowance": {"usd": 8, "source": "Twice the cost of a similar app."}
```

It replaces only prices, and never a size or a time limit. If you know some prices, add them: the allowance cannot be below them.

**Without an allowance,** all five prices are necessary in `prices_usd`, from the same day. The estimate is then the worst case until the end of the cleanup:

- 2 instances, 2 volumes, and 2 public addresses at the same time;
- S3 stores 4 times the data, and 8 times the data goes to S3 and back;
- each size and time is rounded up, and one hour is added.

### All other runs

| `-basis` | `-usd` | Good for |
|---|---|---|
| `allocated` | The sum of the estimates of **all other** runs since the first one, also of the open ones, and of those in other folders | 24 hours |
| `measured` | The bill of **all** runs since the first one, and not of one month | 1 hour |

- **First run:** `-usd 0 -basis allocated -source "No earlier run."`
- **Next runs:** `status` shows the amount to start with. The tool refuses less, but it knows only the runs in its folder. Add the others yourself.
- **If a different run starts meanwhile,** record the new sum with `spend`. Each creation compares it with the limit.
- **An allocation never expires,** and only a bill can replace it. For a new run with `measured`, the open run and the runs of the last 48 hours still count with their estimate, because the bill can be late.
- **A late cleanup** takes more from the total: the estimate grows with the time.
- A bill in a run with `allocated` is only one more lower limit. The cleanup never needs a cost.

## Record a run by hand

`platform` is `go run ./test/platform/cmd/platform`, always with `-dir D`. D must be outside of a repository.

| Step | Command |
|---|---|
| Copy `examples/sidecar.json`, and complete it. Then check it. | `dry-run -spec F -usd 0 -basis allocated -at T -source "..."` |
| Start | `start`, with the same options |
| Verify the image | `image -manifest F -anonymous-status 401 -source "..."` |
| Record what exists: apps, then zones | `list -file F` |
| Save a name | `plan -kind app -role db` |
| Complete a file from the folder `templates`, and compare it with the plan | `config -name NAME -file bunny.jsonc` |
| Directly before the creation | `begin -kind app -name NAME` |
| After it: apps, then the volumes of the app | `list -file F` |
| Record the limits and the image | `facts -file F` |
| Record a case | `case -name NAME -app ID -result pass -at T -source "..." -output F` |
| If the cost of the other runs changed | `spend -usd 12 -basis allocated -at T -source "..."` |
| Before each deletion: volume, app, zone | `delete -kind volume -id ID`, then `list -file F` |
| End. `spend` only for a run that started with `measured`. | `close`, `spend`, and `evidence` |

`status` shows the run at any time.

`config` needs the zone of the run first, because `S3_BUCKET` must be this zone. It compares the name, the region, the image, one instance, the volume, and the public port. It refuses each field that the templates do not use. `sidecar` is for `sidecar/app.template.jsonc`, `standalone` for `standalone/external.template.jsonc`, and `scale` for `standalone/app.template.jsonc`.

The files are in our own format, because the format of the CLI is unknown:

```json
{"kind": "volume", "app": "APP_ID", "at": "2026-12-24T10:00:00Z", "complete": true, "source": "dashboard",
 "resources": [{"id": "VOLUME_ID", "name": "NAME"}]}
```

```json
{"app": "APP_ID", "at": "2026-12-24T10:00:00Z", "source": "dashboard", "image": "", "region": "", "runtime": "", "cpu": "", "memory": "", "volume": ""}
```

- `kind` is `app`, `zone`, or `volume`. Only `volume` has `app`.
- `at` is the time of the request.
- Set `complete` only if you know that no page is missing.
- Leave unknown facts empty. The evidence then shows them as missing.

### After a problem

- **A creation without an answer:** never repeat it. Record new lists. The resource appears, or it counts as never created after 15 minutes. Then use `plan` again.
- **"not planned":** a resource has the name of the run, or is in its app, but has no plan. A person must look at it. The tool never deletes it.
- **A failed case** stays in the evidence, also after a later success.
- **A disappeared app:** nobody can list its volumes, so the run stays open. Look for the volumes on the platform.

### Pause

`pause` stops new creations. **The resources, the cost, and the time limit continue.** `resume` needs a new image check, complete lists, and a new bill if the run has no allocation. It refuses after the time limit.

## Scale test

The template `scale` also starts a run of `test/scale`, in the same folder and with the same names and IDs. So skip `preflight`, `plan`, and `own` there. `handoff` shows the other steps. The evidence takes the result from the report of the scale test.

The largest database is 66 GB: a volume has 100 GB at most, and `test/scale` keeps a third of it free. **So a run with 80 GB is not possible with these templates.** `drill` has its own rule for 80 GB.

That report shows deleted resources too. Use `status` of this tool for the cleanup.

## Read a real app

The package `bunny` can read one exact app from the real CLI. **No command uses it.** The live tools have their own checks. It cannot change anything.

| Function | Proves |
|---|---|
| `Live` | Exactly this app is active: ID, name, containers with digest and registry, one pod, one attached volume, and no public endpoint. The result has the IDs of the volume and the pod. |
| `Absent` | The app of a `Live` is gone. It needs three answers: the exact app is not found, no app in the list has its ID or name, and the list of its volumes is empty. |

- A failed command is never a proof. The only exception is the exact read, with the code 1 and the 404 of the API as JSON.
- `Absent` needs the result of `Live`. Without it, a wrong account also answers "not found".
- An empty list of volumes alone proves nothing: the CLI also shows it for an answer without volumes.
- `Absent` is one look. Repeat it 15 minutes after the last deletion.
- An app with a public endpoint is refused, because nobody recorded the form of an endpoint.
- A run does not use these results yet. Its cleanup still needs complete lists.

`testdata/answers/README.md` shows which fields the canary recorded.

## Before a real run

These gaps are only in the tool `platform`. The live tools do not have them.

The commands come from the help of the Bunny CLI 0.22.0, in `testdata/help`. A test compares each option. For `api` and `apps endpoints list`, the help is missing. The help does not say how the CLI answers. So no command counts as ready. The complete list is in `Gaps` in `command.go`.

The most important parts:

1. **Answers:** the answers of the changes have no parser. A deletion only starts with its answer, so `Absent` must prove the end.
2. **Complete lists:** find out if a list has pages. Without this, no cleanup has a proof.
3. **`bunny.jsonc`:** the first two templates work on the platform, but this tool did not deploy them. The canary used a smaller file. The live wiring must run `config` and `templates/check.sh` before `begin`.
4. **Name of the volume:** the platform keeps `postgres-data`, but the plan of a run expects the name of the app with `-data`. So a real volume counts as not planned.
5. **Cost:** nothing, for a run with `allocated`. For a bill, implement `Meter`, because the CLI has no command for it.
6. **Cases:** implement `Checker`.

The waiting times (15 minutes for lists, 48 hours for the bill) are assumptions.

After an update of the CLI, run `testdata/record-help.sh`, change `HelpVersion`, and run the tests.

The cases are only a first canary. Encryption, a selected moment, cloning, updates, alerts, gVisor measurements, and the soak are not part of it.
