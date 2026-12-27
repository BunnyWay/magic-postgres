# Tests on Magic Containers

One command does all live tests of a release on one image. It starts the tools of this folder.

## Live tests of a release

**State: tested with stand-ins only.** Each tool ran live alone, but nobody ran the complete command yet. The script for the second computer of `tls/outside` and `certificate/production` is new too.

[`live/tests`](live/tests) is the list. Each test is one file, with its runs, gate, command, needs, usual time, and cost. **The tests check the logic, and not the speed.**

```sh
go build -o /tmp/live ./test/platform/live/cmd/live
options=(-image bunnyway/magic-postgres:TAG@sha256:DIGEST                     # the image of the release
  -previous bunnyway/magic-postgres:PREVIOUS_TAG@sha256:PREVIOUS_DIGEST        # the last release, for the update
  -commit COMMIT                                                               # 40 characters, from the summary of "Verify"
  -root "$HOME/.local/state/magic-postgres-live/RELEASE"                       # not in a repository, and not below a .env
  -profile PROFILE                                                             # of the CLI
  -registry REGISTRY_ID                                                        # Docker Hub without a login, from "bunny apps registries list"
  -public-registry REGISTRY_ID                                                 # the same ID
  -restore-80gb "no: REASON")                                                  # or "yes: REASON", see "Sizes of the restore"
# options+=(-regions DE,PL,ES)                                                 # spreads the runs, see "Regions"

/tmp/live plan "${options[@]}"     # shows order, time, cost, and region. Starts nothing.
/tmp/live run "${options[@]}"
/tmp/live table "${options[@]}"    # shows the results. Starts nothing.
```

**`run` costs money, and opens public ports for a short time.** It gets certificates from Let's Encrypt, and accepts the terms. The repository needs a clean state, `bash`, `jq`, `curl`, Docker, and a CLI with a login.

**All runs need the CLI 0.25.1.** `-cli` selects it for all of them. The default is `bunny` in the `PATH`.

| Subject | Value |
|---|---|
| Order | The longest chain of runs starts first. A run waits for the runs that it needs. At most 4 runs at the same time, so the number of resources stays limited. |
| Time | About 25 hours, and 29 at most, because of the soak. All other commands need about 4 hours, or about 20 with the restore of 80 GB. |
| Cost | `plan` shows it. It is a careful guess, and never a measured cost. |
| Limit | One round has a fixed cost limit. `plan` shows it. A round has all attempts with one image digest, also the failed ones. Earlier rounds do not count. A round above the limit does not start. |

**Both images come from Docker Hub, and need no login.** Before the first new run, `run` asks Docker Hub for the tag of each image without a login, and compares the answer with the digest. It also proves that the registry of the account has no login. A result counts only for the same registry.

**Only the runs with an update need `-previous`.** These are `update/persistence-previous`, `update/plain`, `update/backups`, `long-outage`, and `crash-restart`. All others start without it, for example with `-only quick-start`. Without `-only`, the option is necessary.

### Regions

`-regions DE,PL,ES` spreads the runs over these regions, in turn. `plan` shows the region of each run. Without the option, each run is in `DE`. **Only stand-ins tested the option.**

- **One run has one region,** from its first deploy to its cleanup. A run that uses the evidence of a different run has its region.
- **The root folder keeps the regions.** A later start needs no option. It refuses a different list: use a new root folder.
- **The storage zone is always in `DE`.** So the backups of an app in `PL` or `ES` go to a different region.
- A region that is not `DE`, `PL`, or `ES` is refused.

These runs permit only `DE`. If the list has no `DE`, select other tests with `-only`.

| Run | Reason |
|---|---|
| `restore-size/80gb` | The drill permits 80 GB only in `DE` |
| `quick-start/readme`, `retention/default-days` | They prove the text of the README, and it names `DE` |
| `retention/plain`, `retention/passphrase` | They have no app. Their containers run on your computer. |

**If the platform refuses a deploy,** no tool waits or changes the region. Start a new attempt of this run in a different region:

```sh
/tmp/live run "${options[@]}" -only basic/guard -regions PL
```

- `-only` needs `TEST/RUN`, and `-regions` exactly one region. This value replaces the one in `options`.
- The folder of the earlier attempt stays. The table shows the regions of all attempts.
- The runs that give the evidence start again in this region too, also after a pass. `plan` shows them with their cost.
- **A run that can still have resources refuses a different region.** After a dead start, use the command one time without `-regions`: it cleans up, and starts again in the old region. A run of `restore-size` [continues](#after-a-restart-of-the-computer) in the old region instead: Ctrl-C ends it, and cleans up. After a failed cleanup, no new attempt starts before the cleanup works.
- Later starts keep this region for the run. All other runs keep theirs. So a run can have a different region than the evidence that it uses. Then it refuses to start: use `-only` with this run and one region.
- If the new attempt does not start, this command never reports `pass`. The earlier result stays in the table.

### Sizes of the restore

`restore-size` loses a volume, and the image itself restores it. **Each round has 2 GB, and then 10 GB. 80 GB runs only after a material change.** It waits only for 2 GB.

`-restore-80gb` is the answer for this round, with its reason: `"yes: REASON"` or `"no: REASON"`. Without it, `plan` and `run` refuse, if `restore-size` is in their scope. The table shows the reason. It is a public text, so it has no names or IDs of an account.

**To decide,** compare the new image with the last image that has a passed 80 GB restore by the image itself. **Compare the source and the images.** Each build takes the newest base image and Debian packages, so an image can change without a change of the source.

```sh
git diff OLD_COMMIT COMMIT -- cmd internal Dockerfile go.mod go.sum

inside() {   # the packages, the defaults of Postgres, and the configuration of an image
  docker run --rm --pull always --network none --entrypoint bash "$1" -c 'dpkg-query -W && cat /usr/share/postgresql/postgresql.conf.sample' &&
    docker image inspect -f '{{json .Config}}' "$1" | jq .
}
out=$(mktemp -d)   # not in the repository: "run" refuses new files there
inside OLD_IMAGE >"$out/old" && inside IMAGE >"$out/new" && diff "$out/old" "$out/new"
```

`OLD_IMAGE` and `IMAGE` have a digest. A different label for the commit or the time is no material change. **If the digest of the base image is different, read the changes of the official image too,** also if all packages are the same. For a different version of PostgreSQL, pgBackRest, or a library that they use, read its list of changes.

| Part | A material change is, for example |
|---|---|
| Backup | How the image makes, checks, or deletes a backup, or a different version of pgBackRest |
| Restore | The plan, the download, the replay, or the proof |
| WAL | The archive, its queue, or the size and number of the change files |
| Disk I/O | Options of Postgres or pgBackRest that change how much they write or read, or when |
| Volume layout | The place of the data, the change files, or the temporary files, and the free space that they need |

- One material change in one part, from the source, the base image, or a package: `yes`. Name the part in the reason.
- No such change in both comparisons: `no`. Name the version that you compared.
- **No image with such a restore, a comparison that failed, or not sure: `yes`.** A restore by a test script does not count.
- Each new round and each later release decides again for its own commit.

After a "no", the answer can change to "yes" for the same digest. Then only 80 GB runs. **An attempt with 80 GB and this digest always counts.** A later "no" does not hide it: it only cleans up, and starts no new attempt.

### Verdict

| Verdict | Code | Meaning |
|---|---|---|
| `pass` | 0 | Each selected test of the list passed with exactly this digest, the runs with the commands of the README also with exactly this text, and all resources are gone |
| `fail` | 1 | The last result of a test is a failure |
| `open` | 3 | A result is missing, a run did not start in its new region, or resources can be left. The table names each one. `not selected` is no missing result. |

The code 1 also means that the command refused to start. The table is in `ROOT/table-DIGEST.md`. The log of each attempt is in `ROOT/TEST-RUN/NUMBER/log.txt`.

### Continue

- **After an interruption,** use the same command. A test that passed for this digest does not run again. A run of `restore-size` [continues](#after-a-restart-of-the-computer). For each other run, the command first cleans up, and then starts it again.
- **After a change of the README, its guide, the page with the settings, or the templates,** `quick-start/readme` and `retention/default-days` run again, also with the same digest. Their old results do not count.
- **After a failure,** read the log first. Then start this run alone: `-only basic/guard`. The table shows the number of attempts.
- **One test alone:** `-only tls`. The runs that it needs start too, if they did not pass yet.
- **`Resources can be left`:** `run` tries the cleanup again, and starts no new attempt of this run before it works. A run of `restore-size` that can continue does so instead.

#### After a restart of the computer

A restore needs hours, and most of its work runs in the cloud. So a run of `restore-size` keeps its resources and its progress. **They cost money until you start the command again.** Nothing starts by itself.

1. Use the same repository, at the same commit. The program that continues needs the same scripts as the one of the start.
2. Start the same `run` command, with the same options.
3. Look at the table. `pass (continued: 1)` shows how many times the attempt continued. In its evidence, `scale.continued` and `scale.continued_in` have the count and the steps of the drill. An interruption before the first step counts only in the table.

The run keeps its folder, its number, and its cost. The load does not start again.

| End of the command | A run of `restore-size` | All other runs |
|---|---|---|
| SIGTERM or SIGHUP, for example at the end of the computer | Keeps its resources | Stops, and cleans up |
| SIGKILL, or no power | Keeps its resources | The next start cleans up |
| Ctrl-C | Stops, and cleans up | Stops, and cleans up |

**Before it continues,** the command proves that the image, the commit, the registry, and the profile are the ones of the attempt. For 80 GB, the answer must still be `yes`. If one is different, it only cleans up the old attempt. Then the drill proves [the run, the image, and each resource](../manualrestore/host/README.md#continue-a-run).

**If the drill refuses,** the command cleans up, and the attempt gets the result `interrupted`. The reason is in the log of the attempt. Read it first: only the next start makes a new attempt, with a new cost.

### Certificates

`certificate` has five runs: `staging`, `domain`, `production`, `no-port-80`, and `renewal`. No extra option is necessary. `production` starts only after `staging` passed. It also proves the access without `ALLOWED_IPS`, so its port is open to everybody with the password for some minutes. The case `production-renewal` of the tool takes 4 days, and is not in the list. See [tls](tls/README.md#automatic-certificate).

### By hand

Today, no run is by hand. If you add one, the table shows its exact steps. Save the result with its files:

```sh
/tmp/live record "${options[@]}" -only TEST/RUN -result pass \
  -evidence FILE -gone FILE
```

`-gone` is the proof that all resources are gone. If the run has values, add `-value NAME=NUMBER` for each one. A value above its limit makes the result a failure.

The table also shows what a command for the run still needs.

### Add a test

1. Write `live/tests/NAME.json`. `name` in the file must be `NAME`. Take a different file as the example, and read the fields in [`live/list.go`](live/list.go).
2. The stand-in of a tool gives the evidence in `live/testdata/TOOL-WORD`, or in `live/testdata/TOOL`. `WORD` is an option or a value of the command, for example `sidecar`. If your command needs new evidence, save the file of a good run there. Replace the image with `IMAGE`, the registry with `REGISTRY`, the size of `drill` with `SIZE`, the previous one with `PREVIOUS`, the sum of the README with `README_SUM`, and the value of an option with `{-option}`. Remove IDs and secrets.
3. Run `go test ./test/platform/live/...`. It does the complete list with stand-ins. It needs no network and no Docker.

No other file needs a change. To remove or rename a run, change `TestList` too. These rules apply:

- A run has a command, or steps by hand and the reason in `missing`. A command also needs a cleanup, and evidence with the digest.
- `expect` must also show that the tool did the correct case, for example its `track`.
- `needs` has the runs that must pass first. All others can run at the same time.
- **Set `max` for a time only if a longer time breaks a promise:** 30 seconds for a stop, one minute of lost writes, 60 seconds for the archive, and 900 seconds for the first certificate.
- Make a run as short as its check permits.
- **`regions` has the regions that the run permits,** always with `DE`. If one is missing, `region_limit` has the reason. With more than one, the command has `{common}`, `{start}`, or `{region}`, and `region_in` has each path in the evidence that names the region of an app.
- Write no profile, no ID, and no other data of an account. `{common}` and `{start}` have the options of the command.

## Tools

| Folder | Runs of the list |
|---|---|
| [reliability](reliability/README.md) | Restart, sidecar, outage of S3, missing volume, volume in a wrong folder, events, extensions, data moves, and soak |
| [recoveryguard](recoveryguard/README.md) | Guard of an empty volume |
| [nativestart](recoveryguard/NATIVE.md) | The same guard at the start by the platform, the restore by the image, the write load, and the deletion of old backups |
| [update](update/README.md) | Update and rollback, also after a crash and during an outage of S3 |
| [rpo](rpo/README.md) | Crash |
| [tls](tls/README.md) | Access from outside, and the automatic certificate |
| [retention](retention/README.md) | Deletion of old backups |
| [quickstart](quickstart/README.md) | Quick start from the text of the README, also from the own computer, the sidecar from the guide, and the default days of the backups |
| [drill](../manualrestore/host/README.md) | Backup and restore with the test helper |

All use the image rule of this package. Each has a small limit for its own run, and a limit for the time. The time limits stop a run that hangs, so its resources do not stay. Their READMEs show what passed live. A pass counts only for its own image.

## Bunny CLI

The tools accept only the CLI 0.25.1. `HelpVersion` in `command.go` has the version, and a test compares it with the README of the repository. All commands in a container use `apps console`.

Checked in region DE, with one small app:

| Subject | `apps console` of 0.25.1 | Difference from 0.22.0 with `apps exec` |
|---|---|---|
| Length | **1024 bytes at most,** with about 87 bytes for `bash -c`, the quotes, and the marks of the CLI. A longer command ends at once with the code 1. | The limit was 4096. The CLI waited for minutes. |
| Line break | A command with a control character ends at once with the code 1 | Not known |
| Exit code | The one of the command: 1, 7, 127 for an unknown program, 137 after SIGKILL | None known |
| Output | Complete, with the marks of the tools. The errors of the command are in it too. One line can have 60,000 characters. | None known |
| Fast output | **Can be cut above about 300 kB.** This happened in 5 of 6 tries with 0.5 to 1.3 MB. The code is then 1, and the marks are missing. 2 MB in 23 seconds arrived complete. | Not known |
| Terminal | The command has a terminal, also if the computer has none. So `psql` without `-P pager=off` waits for a key. After 123 seconds the session ends with the code 1. | None |
| Input | None | None |
| Answers | Deploy, list, show, undeploy, delete, and the 404 of a deleted app have the known form | None |

**A long script goes in parts.** The [common base](base/README.md) packs it, writes the parts into a folder in `/tmp` of the container, compares the sum, and starts it. The log and the rules of a tool see only the complete script. Each part needs 1 to 4 seconds.

# The tool `platform`

This older tool plans a run, records what a person sees, and proves the cleanup. **It only plans, records, and simulates.** It never uses the network, and never starts a program. A test checks this. The live tests above do not use it.

Its code is in [`plan`](plan), and its stand-in in [`fake`](fake). The folder of this file has only the form of the CLI, for all tools.

```sh
go test -race ./test/platform/...
go run ./test/platform/cmd/platform simulate -dir /tmp/simulation
```

`simulate` does a complete run with a stand-in in memory. Its evidence always has the verdict `simulated`. Other templates: `-template standalone` and `-template scale`. `-measured` uses prices and a bill, and not `"allowance"`.

## Rules

| Subject | Rule |
|---|---|
| Profile | Explicit in the specification. Each command contains it. |
| Image | Only `bunnyway/magic-postgres:TAG@sha256:DIGEST` from Docker Hub. The tool calculates the digest from the manifest. A reader without a login must get the image. An unclear answer stops the run. |
| Cost | The estimate of a run must fit into `limit_usd`. `dry-run` refuses a limit that is too high, and shows the highest one. An unknown cost refuses. Other runs do not count. |
| Size | One volume for each app, with 1 to 100 whole GB, like in the folder `templates` |
| Time | No creation after `work_hours`. `cleanup_hours` is reserved, and is part of the cost. The cleanup also works later. |
| Names | The name is on the disk before the creation starts. Each name is for one creation only. |
| Other resources | The tool never deletes a resource without a plan, or one that existed before. It saves their IDs, but not their names. |
| Deletion | Needs a list from the last 10 minutes with the same ID **and** name |
| End | Needs complete lists, 15 minutes after the last deletion |
| Commands | A fixed list in `command.go`. No text from a person becomes a command. |
| Secrets | The specification has no field for them. The run saves only the sum of an output. Errors never contain the text of another program. |

## Cost

The evidence keeps an estimate apart from a bill.

**`"allowance"`** is a careful guess for the whole run, with the cleanup. The examples use it. It is enough, and exact prices are not necessary:

```json
"limit_usd": 10, "allowance": {"usd": 8, "source": "Twice the cost of a similar app."}
```

It replaces only prices, and never a size or a time limit. If you know some prices, add them: `"allowance"` cannot be below them.

**Without `"allowance"`,** all five prices are necessary in `prices_usd`, from the same day. The estimate is then the worst case until the end of the cleanup:

- 2 instances, 2 volumes, and 2 public addresses at the same time;
- S3 stores 4 times the data, and 8 times the data goes to S3 and back;
- each size and time is rounded up, and one hour is added.

**A bill is optional.** Start with the bill of the account, and record it again with `spend`. Only its growth counts for this run. `status` and `evidence` show it as measured. A creation then needs a bill from the last hour. The cleanup never needs a cost.

## Record a run by hand

`platform` is `go run ./test/platform/cmd/platform`, always with `-dir D`. D must be outside of a repository.

| Step | Command |
|---|---|
| Copy `plan/examples/sidecar.json`, and complete it. Then check it. | `dry-run -spec F` |
| Start. With a bill, add `-usd N -at T -source "..."`. | `start -spec F` |
| Verify the image | `image -manifest F -anonymous-status 200 -source "..."` |
| Record what exists: apps, then zones | `list -file F` |
| Save a name | `plan -kind app -role db` |
| Complete a file from the folder `templates`, and compare it with the plan | `config -name NAME -file bunny.jsonc` |
| Directly before the creation | `begin -kind app -name NAME` |
| After it: apps, then the volumes of the app | `list -file F` |
| Record the limits and the image | `facts -file F` |
| Record a case | `case -name NAME -app ID -result pass -at T -source "..." -output F` |
| A new bill, only if the run started with one | `spend -usd 12 -at T -source "..."` |
| Before each deletion: volume, app, zone | `delete -kind volume -id ID`, then `list -file F` |
| End. `spend` only for a run that started with a bill. | `close`, `spend`, and `evidence` |

`status` shows the run at any time.

`config` needs the zone of the run first, because `S3_BUCKET` must be this zone. It compares the name, the region, the image, one instance, the volume, and the public ports. It refuses each field that the templates do not use. `sidecar` is for `sidecar/app.template.jsonc`, `standalone` for `standalone/external.template.jsonc`, and `scale` for `standalone/app.template.jsonc`.

The files are in our own format, because the format of the CLI is unknown:

```json
{"kind": "volume", "app": "APP_ID", "at": "2025-01-31T10:00:00Z", "complete": true, "source": "dashboard",
 "resources": [{"id": "VOLUME_ID", "name": "NAME"}]}
```

```json
{"app": "APP_ID", "at": "2025-01-31T10:00:00Z", "source": "dashboard", "image": "", "region": "", "runtime": "", "cpu": "", "memory": "", "volume": ""}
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

`pause` stops new creations. **The resources, the cost, and the time limit continue.** `resume` needs a new image check, complete lists, and a new bill if the run started with one. It refuses after the time limit.

## Scale test

The template `scale` also starts a run of `test/scale`, in the same folder and with the same names and IDs. So skip `preflight`, `plan`, and `own` there. `handoff` shows the other steps. The evidence takes the result from the report of the scale test.

The largest database is 66 GB: a volume has 100 GB at most, and `test/scale` keeps a third of it free. **So a run with 80 GB is not possible with these templates.** `drill` has its own rule for 80 GB.

That report shows deleted resources too. Use `status` of this tool for the cleanup.

## Read a real app

The package `bunny` can read one exact app from the real CLI. **No command uses it.** The live tools have their own checks. It cannot change anything.

| Function | Proves |
|---|---|
| `Live` | Exactly this app is active: ID, name, containers with digest and registry, one instance, one attached volume, and no public endpoint. The result has the IDs of the volume and the instance. |
| `Absent` | The app of a `Live` is gone. It needs three answers: the exact app is not found, no app in the list has its ID or name, and the list of its volumes is empty. |

- A failed command is never a proof. The only exception is the exact read, with the code 1 and the 404 of the API as JSON.
- `Absent` needs the result of `Live`. Without it, a wrong account also answers "not found".
- An empty list of volumes alone proves nothing: the CLI also shows it for an answer without volumes.
- `Absent` is one look. Repeat it 15 minutes after the last deletion.
- An app with a public endpoint is refused, because nobody recorded the form of an endpoint.
- A run does not use these results yet. Its cleanup still needs complete lists.

`testdata/answers/README.md` shows which fields a real run recorded.

## Before a real run

These gaps are only in the tool `platform`. The live tools do not have them.

The commands come from the help of the Bunny CLI 0.25.1, in `testdata/help`. A test compares each option. The help does not say how the CLI answers. So no command counts as ready. The complete list is in `Gaps` in `command.go`.

The most important parts:

1. **Answers:** the answers of the changes have no parser. A deletion only starts with its answer, so `Absent` must prove the end.
2. **Complete lists:** find out if a list has pages. Without this, no cleanup has a proof.
3. **`bunny.jsonc`:** the first two templates work on the platform, but this tool did not deploy them. An earlier run used a smaller file. The live wiring must run `config` and `templates/check.sh` before `begin`.
4. **Name of the volume:** the platform keeps `postgres-data`, but the plan of a run expects the name of the app with `-data`. So a real volume counts as not planned.
5. **Cost:** nothing, for a run without a bill. For a bill, implement `Meter`, because the CLI has no command for it.
6. **Cases:** implement `Checker`.

The waiting time of 15 minutes for lists is an assumption.

After an update of the CLI, run `testdata/record-help.sh`, change `HelpVersion`, and run the tests.

The cases are only a first check. Encryption, a selected moment, cloning, updates, alerts, gVisor measurements, and the soak are not part of it.
