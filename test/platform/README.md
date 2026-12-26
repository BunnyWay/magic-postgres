# Validation run on Magic Containers

This tool plans a run on the real platform, records what a person sees there, and proves the cleanup.

**State: only plans, records, and simulations.** It never uses the network, and never starts a program. A test checks this. Nobody used it with bunny.net yet: the first canary was by hand. `platform run` shows the [missing work](#before-a-real-run).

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

The largest database is 66 GB: a volume has 100 GB at most, and `test/scale` keeps a third of it free. **So a run with 80 GB is not possible with these templates.**

That report shows deleted resources too. Use `status` of this tool for the cleanup.

## Read a real app

The package `bunny` can read one exact app from the real CLI. **No command uses it yet, and nobody tested it with bunny.net.** It cannot change anything.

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
