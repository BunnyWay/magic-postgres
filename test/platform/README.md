# Tests on Magic Containers

One command does all live tests of a release on one image. It starts the tools of this folder.

## Live tests of a release

**All 49 required runs passed.** Each run started with `-only` and its own root folder. No single start ran the whole list.
The runs tested `19.0-v4.rc1` on Magic Containers with two exceptions.

- `retention/plain` and `retention/passphrase` ran the image in local containers, with a real zone of Bunny Storage.
- `update/persistence-previous` tested `19.0-v3`, the initial image of the updates. Only `update/legacy` started from `19.0-v2`.

Three runs used an app in ES and a second computer in IT.
In `tls/outside` and `tls/port-6432`, the list blocked the second computer on ports 5432 and 6432 respectively.
In `certificate/production`, both computers logged in with TLS and a password under the default policy.

A new image needs its own runs.

[`live/tests`](live/tests) is the list. Each test is one file, with its runs, gate, command, needs, usual time, and cost. The tests check the logic and specific time limits.

```sh
go build -o /tmp/live ./test/platform/live/cmd/live
options=(-image bunnyway/magic-postgres:TAG@sha256:DIGEST                     # the image of the release
  -previous bunnyway/magic-postgres:PREVIOUS_TAG@sha256:PREVIOUS_DIGEST        # the last release, for the update
  -commit COMMIT                                                               # 40 characters, from the summary of "Verify"
  -root "$HOME/.local/state/magic-postgres-live/RELEASE"                       # not in a repository, and not below a .env
  -profile PROFILE                                                             # of the CLI
  -registry REGISTRY_ID                                                        # Docker Hub without a login, from "bunny apps registries list"
  -public-registry REGISTRY_ID)                                                # the same ID
# options+=(-regions PL,ES)                                                    # only a part of the setting, see "Regions"

# update/legacy starts from 19.0-v2, and all other updates start from the last release. So it has its own folder.
rest=$(jq -rs '[.[] | .name as $test | .runs[] | select(.minutes <= 120) | $test + "/" + .name | select(. != "update/legacy")] | join(",")' test/platform/live/tests/*.json)
legacy=("${options[@]}" -only update/legacy -root "$HOME/.local/state/magic-postgres-live/RELEASE-legacy"
  -previous "$(sed -n 's/^const legacyImage = "\(.*\)"$/\1/p' test/platform/live/table.go)")    # 19.0-v2 with its digest

/tmp/live plan "${options[@]}" -only "$rest"     # shows order, time, cost, and region. Starts nothing.
/tmp/live plan "${legacy[@]}"
/tmp/live run "${options[@]}" -only "$rest"
/tmp/live run "${legacy[@]}"
/tmp/live table "${options[@]}"                  # shows the results. Starts nothing.
/tmp/live table "${legacy[@]}"
/tmp/live evidence "${options[@]}" -root "$HOME/.local/state/magic-postgres-live/RELEASE-legacy"    # all results together
```

**The verdict of each folder is `open`,** because each one has only a part of the list. `evidence` needs a pass of every run.

**`run` costs money, and opens public ports for a short time.** It gets certificates from Let's Encrypt, and accepts the terms. The repository needs a clean state, `bash`, `jq`, `curl`, Docker, and a CLI with a login.

**All runs need the CLI 0.25.1.** `-cli` selects it for all of them. The default is `bunny` in the `PATH`.

| Subject | Value |
|---|---|
| Order | The longest chain of runs starts first. A run waits for the runs that it needs. At most 4 runs at the same time, so the number of resources stays limited. |
| Time | The release includes runs with a usual time of at most 120 minutes each. See [Long tests](#long-tests). |
| Cost | `plan` shows it. It is a careful guess, and never a measured cost. |
| Limit | One round has a fixed cost limit. `plan` shows it. A round has all attempts with one image digest, also the failed ones. Earlier rounds do not count. A round above the limit does not start. |

**Both images come from Docker Hub, and need no login.** Before the first new run, `run` asks Docker Hub for the tag of each image without a login, and compares the answer with the digest. It also proves that the registry of the account has no login. A result counts only for the same registry.

**Only the runs with an update need `-previous`.** These are `update/persistence-previous`, `update/plain`, `update/backups`, `long-outage`, and `crash-restart`. All others start without it, for example with `-only quick-start`. Without `-only`, the option is necessary.

### Regions

**`Regions` in [`region.go`](region.go) is the one setting for all live tools.** `plan` shows its regions. No tool, no test, and no run has its own list, default, or exception.

| Value of an entry | Meaning |
|---|---|
| `Apps` | The region of all apps and volumes of a run |
| `Zone` | The region of its storage zone, of the S3 address, and of the signature. An entry without it is refused. Today it is `DE` for each entry: the SSD tier with S3 exists only there. |

**To add, remove, or replace a region,** change only this list. The region must have the runtime and an Anycast address. The region of its zone must have the SSD tier with S3.

**The command gives the regions of the setting to the runs in turn.** `plan` shows the region of each run, and the region of its zone. `-regions PL,ES` selects a part of the setting, and cannot add a region.

- **One run keeps its region** from its first deploy to its cleanup. See the exceptions below. A run that uses the evidence of a different run has its region.
- **All regions have the same steps and the same pass criteria.** The evidence must name the region of the run.
- **A new attempt starts only in a region of the setting.** All else is refused before the first cost.
- **The second computer** of `tls/outside`, `tls/port-6432` and `certificate/production` is in the next region of the setting. With only one region, both are in the same one. The platform must show it there, or the run fails.
- **`replica/address`** tests one replica in the region of the primary, then one in the next region. It needs two regions in the setting. See [Test a read-only replica](replica/README.md).
- **`quick-start/readme` and `retention/default-days`** put the region of the run in the place of the region in the text. All else of the text stays the same.
- **`retention/plain` and `retention/passphrase` have only a zone.** Their containers run on your computer. The region of the run selects the region of the zone.
- **The root folder keeps the regions.** A later start needs no option. It refuses a different list: use a new root folder.
- **An older run keeps its recorded region,** also if the setting does not have it. So it can continue, and its checks and its cleanup work. A record without a region is in `DE`. A new attempt uses the setting.

Earlier tests covered short runs and a 100 GB volume in each region.
With `19.0-v2.rc1`, the 10 GB restore passed in ES and the 24-hour soak passed in PL.
With `19.0-v3.rc1`, the 10 GB restore and quick start with an external login passed in PL.
No test has restored 80 GB in PL, ES or IT.

**If the platform refuses a deploy,** no tool waits or changes the region. Start a new attempt of this run in a different region:

```sh
/tmp/live run "${options[@]}" -only basic/guard -regions PL
```

- `-only` needs `TEST/RUN`, and `-regions` exactly one region. This value replaces the one in `options`.
- The folder of the earlier attempt stays. The table shows the region and the result of each attempt.
- **A pass counts only for its own region.** After a failure in one region and a pass in a different one, the verdict stays `open`. The run must pass in the region of the failure, or the setting must lose this region. An interrupted attempt does not remove the failure.
- The runs that give the evidence start again in this region too, also after a pass. `plan` shows them with their cost.
- **A run that can still have resources refuses a different region.** After a dead start, use the command one time without `-regions`: it cleans up, and starts again in the old region. A run of `restore-size` [continues](#after-a-restart-of-the-computer) in the old region instead: Ctrl-C ends it, and cleans up. After a failed cleanup, no new attempt starts before the cleanup works.
- Later starts keep this region for the run. All other runs keep theirs. So a run can have a different region than the evidence that it uses. Then it refuses to start: use `-only` with this run and one region.
- If the new attempt does not start, this command never reports `pass`. The earlier result stays in the table.

### Long tests

Use the latest published candidate from `main`. Skip commits without a candidate and images from release branches.
Each test runs independently. When it finishes, check for a newer candidate and run only the newest one.
Keep one root per test and image. Record the digest, commit, results and cleanup.
The release verdict excludes these runs, even if they fail.

Use the same options for `plan`, `run` and `table`. Give the full run name with `-only`.
For example, set `options` as above and use a separate folder for the soak.

```sh
soak=("${options[@]}" -root "$HOME/.local/state/magic-postgres-live/RELEASE-soak" -only soak/24h)
/tmp/live plan "${soak[@]}"
/tmp/live run "${soak[@]}"
/tmp/live table "${soak[@]}"
```

- **Soak.** Run `soak/24h` with test writes for 24 hours. Check the samples, logs and cleanup.
- **Restore.** Run `restore-size/10gb`. Select `restore-size/80gb` separately under the rule below.
- **Certificate renewal.** Use the [TLS tool](tls/README.md) for `production-renewal`. The release still checks renewal with a test authority.

### Sizes of the restore

`restore-size` removes a volume and checks that the image restores the data.
Each release checks 2 GB. Each larger test runs its own 2 GB check first.
For 80 GB, give `-only restore-size/80gb -restore-80gb "yes: REASON"`. Record the reason even if you skip the test.
Keep account names and IDs out of the reason.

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
- If you cannot complete the comparison, record the gap. Resolve it before you start the 80 GB test.
- Compare each candidate with the last image that passed the 80 GB test.

### Verdict

| Verdict | Code | Meaning |
|---|---|---|
| `pass` | 0 | Each selected test of the list passed with exactly this digest, the runs with the commands of the README also with the same test inputs, and all resources are gone |
| `fail` | 1 | The last result of a test is a failure |
| `open` | 3 | A result is missing, a run failed in one region and passed only in a different one, a run did not start in its new region, or resources can be left. The table names each one. `not selected` is no missing result. |

The code 1 also means that the command refused to start. The table is in `ROOT/table-DIGEST.md`. The log of each attempt is in `ROOT/TEST-RUN/NUMBER/log.txt`.

### Release record

Repeat `-root FOLDER` to combine results from several root folders.
`live evidence` reads the complete release list and refuses `-only`. It starts nothing.
It writes tab-separated values only when every required run passes and all attempts have cleanup proof.
A run can have results in several folders, for example `update/persistence`. Then it must pass in each of them.
The tool cannot order retries across folders, so keep all attempts of one run in one folder.

For `evidence`, give the last release with `-previous`. The tool accepts `update/legacy` only from the published `19.0-v2` digest.
The folder of `update/legacy` also has a run of `update/persistence-previous` with `19.0-v2`.
Its pass does not count for the last release. Its failure refuses the record.

The column `gone` names the source of the cleanup proof.
`evidence` means the tool confirms cleanup in its result. `cleanup` means its separate cleanup command succeeds.

### Continue

- **After an interruption,** use the same command. A test that passed for this digest does not run again. A run of `restore-size` [continues](#after-a-restart-of-the-computer). For each other run, the command first cleans up, and then starts it again.
- **After a change to the instructions or templates,** use the table to identify runs with different inputs.
  Repeat `quick-start/readme`, `quick-start/secret-name` and `retention/default-days` when their inputs change.
  Keep test results in the results guide. Editorial changes outside the tested instructions can reuse matching results.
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

The six `certificate` runs are `staging`, `domain`, `production`, `no-port-80`, `web` and `renewal`.
They need no extra option. `production` starts only after `staging` passes.
It checks default access without `ALLOWED_IPS`. Anyone with the password can connect over TLS for a few minutes.
The separate [`production-renewal` test](tls/README.md#automatic-certificate) takes four days.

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
2. Put a small synthetic example in `live/testdata/TOOL-WORD` or `live/testdata/TOOL`.
   Use the command option or value for `WORD`. Keep only expected fields, measurements and required step names.
   Use `IMAGE`, `PREVIOUS`, `SIZE`, `README_SUM` and `{-option}` for values from the command.
   Compare the field names with a real result. Keep the complete result in the private run directory.
   Only the verified [release record](#release-record) supplies release evidence.
3. Run `go test ./test/platform/live/...`. It does the complete list with stand-ins. It needs no network and no Docker.

No other file needs a change. To remove or rename a run, change `TestList` too. These rules apply:

- A run has a command, or steps by hand and the reason in `missing`. A command also needs a cleanup, and evidence with the digest.
- `expect` must also show that the tool did the correct case, for example its `track`.
- `needs` has the runs that must pass first. All others can run at the same time.
- **Set `max` for a time only if a longer time breaks a promise:** 30 seconds for a stop, one minute of lost writes, 60 seconds for the archive, and 900 seconds for the first certificate.
- Make a run as short as its check permits.
- **A run names no region, and has no limit for one.** Its command has `{common}`, `{start}`, `{readme}`, or `{region}`. `region_in` has each path in the evidence that names the region of an app.
- Write no profile, no ID, and no other data of an account. `{common}` and `{start}` have the options of the command.

## Tools

The [map of the test tools](../../AGENTS.md#test-tools) shows what each tool tests, and its first file to read.

All use the image rule of this package. Each has a small limit for its own run, and a limit for the time. The time limits stop a run that hangs, so its resources do not stay. Their READMEs show what passed live. A pass counts only for its own image.

## Bunny CLI

The tools accept only the CLI 0.25.1. `HelpVersion` in `command.go` has the version, and a test compares it with the README of the repository. All commands in a container use `apps console`.

### Check an Anycast endpoint

Read the address and public port from `host` in `bunny apps endpoints list` or `publicHost` in the API.
The address can appear before the first connection succeeds.
Check both the address and the connection with a time limit.
For an endpoint check alone, use a temporary listener. Keep PostgreSQL private.
Delete the test resources and verify their removal.

### Check the CLI after an update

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

After an update of the CLI, run `testdata/record-help.sh`, change `HelpVersion`, and run the tests. `testdata/answers/README.md` shows which fields a real run recorded.
