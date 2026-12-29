# Common base of the live test tools

Read this page, and not the code, if you change a tool.

**The base knows no tool.** It has no list of commands, no SQL, no test case, and no field of a result. It needs no tool, no shared check, and not `test/scale`, also not through a different package. `tools_test.go` in [`test/imports`](../../imports) checks this, and also that no tool imports a different one.

## Runner

`Runner` starts the Bunny CLI for one run. Make one for each run, with the CLI, the folder of the run, the question `Permit`, and the log.

| Offers | What it does |
|---|---|
| `Call` | Starts a command with a time limit, and returns its output and its code. The tool looks at the code. The end of the run stops the command. |
| `Change` | The same for a command that changes something. It drops the output. The end of the run does not cut it. A code other than 0 is an error. |
| `Start` | Starts a command without a wait for its end. The output arrives live. |
| `Hide`, `Leaks` | `Hide` adds a secret. `Leaks` looks for all of them in a text, for example before you save evidence. |
| `Process` | The real CLI. It sends a script above 1024 bytes in parts, and starts it only if its sum is right. |
| `Marks` | `Frame` puts the word of the tool around a script. `Read` returns the output between the marks, and the exit code. `Partial` returns the output of a script that did not end normally. |
| `Inside`, `Console` | `Inside` runs a script in a container with its marks, and returns its output. It also tells if the end of the script is proven. `Console` is the command before the script, for `Permit`. |
| `ReadLog`, `LogArgs` | `ReadLog` returns the answer for the log of an app. The tool gives the search, and decides what the lines mean. `LogArgs` is the command, for `Permit`. |
| `Stop`, `Fatal` | An error that a new look cannot change |
| `Typed`, `Packed`, `RandomHex` | Length of a command in a container, content for `base64 -d \| gzip -d`, random text |

| Refuses | Result |
|---|---|
| A command without arguments, or with a secret | `Fatal`. Nothing starts. |
| A command that `Permit` refuses | The error of `Permit`. Nothing starts. Without `Permit`, nothing starts at all. |
| A new command after the end of the run | The error of the context. For the cleanup, use a context without this end. |
| A program or a folder without an absolute path | Error. Nothing starts. |
| A script with a lost part | Error, or the code 97. The script does not start. |
| More than 8 MB of output, or an end by a signal | Error without the output |
| An output without both marks, or with the code 0 only in the marks | `Read` returns `false`. The script can still run. |

The CLI gets only `HOME`, `NO_COLOR`, and `PATH`, so it sees no API key of the caller. Its error output is dropped. An error of the runner never has text of the CLI.

**The runner does not decide what an answer means.** If `Call` ends with an error after the start, nobody knows what the command did.

## Record of a run

`Ledger` has the names and the IDs of all resources of a run. `Setup` is the configuration of the tool. It answers three questions: is it complete, which account, and which resources (`Parts`). `Session` is one run: its `Runner`, its `Ledger`, and its time limits (`Timing`, `Normal`).

| Offers | What it does |
|---|---|
| `Reserve` | Makes the folder of a new run, and its ledger with a random name for each resource |
| `ReserveAll` | The same for a test with several apps. Each app has its own folder and ledger, and counts as one run. |
| `Runs` | Reads the ledgers of all runs in one root folder. After a damaged one, the others are still in the result. |
| `Lock` | Permits one process for a folder |
| `LockFile` | The same with a different file, for one more rule of a tool |
| `Load` | Reads a ledger. Runs of an older build must stay readable, so the names and the form never change. The only exception is [a different image](#runs-from-before-docker-hub). |
| `Frame` | Does the test with a time limit. Then it always does the cleanup, and saves the evidence of the tool. |
| `Step`, `Until` | One part of the test with its facts, and looks that repeat until a limit |
| `Several` | Looks that repeat until some in a row pass. A failed one starts the count again. |
| `Version` | Proves the version of the CLI. Each tool calls it before its first command. |
| `Own` | For a tool with its own form of the ledger, or with several apps and zones: it saves and lists the resources itself. The [quick start](../quickstart/README.md), the [retention tool](../retention/README.md), and the [drill](../../manualrestore/host/README.md) use it. |
| `Valid`, `IsRun` | Two checks of `Load`, for a tool that reads its own form: the values of a resource, and the name of a run |
| `Apart`, `Above` | `Apart` proves that a folder is not in a repository, or below settings of the CLI. `Above` looks for other names. |
| `WriteFile`, `WriteJSON` | Replaces a file. A crash leaves the old or the new one. |
| `Private` | Writes `bunny.jsonc` and `.env` in the private folder. A secret without a value gets a random one. |

| Refuses | Result |
|---|---|
| A root folder with a mode other than 700, in a repository, or below settings of the CLI, also behind a link | Error. No run starts. |
| A fourth open run in one root folder, of all tools together, or a folder without a readable ledger | Error. No run starts. The configuration of a different tool can have any fields. |
| A second process for the same run | Error |
| A ledger with an unknown field, or with a name, a kind, or an ID that the run cannot have | Error. Nothing is deleted. |
| A ledger with [an image from before Docker Hub](#runs-from-before-docker-hub) | Error with this cause. Nothing is deleted. |
| A secret in the evidence | The run fails, and the evidence is not saved. |
| A secret for `.env` that not each reader reads as the same text | `Fatal`. Nothing starts. |
| A panic, or a cleanup without a proof | The run fails. |

## Resources

| Offers | What it does |
|---|---|
| `Place` | The region of all apps of a run. It is in the `Setup`, so it stays the same until the cleanup. A new run needs one of the [shared setting](../README.md#regions), which also has the region of the zone. Only an old record has none, and is in `DE`. `Proves` compares it with the answer of the platform for an app, also without a volume. `Holds` compares it with a volume. |
| `Find` | Looks for one resource in the complete account, and learns its ID. `ErrTwice` and `ErrOther` are its refusals, for a tool with its own words. |
| `Create` | Proves that the name is free, saves the ledger, and creates. Then it waits for the ID. It never creates two times. |
| `Begin` | Only the first part of `Create`: proves that the name is free, and saves the ledger. It is for a tool that creates with a different command. |
| `Live` | Proves the exact private app. The tool gives the plan. |
| `Exact` | The part of `Live` after the endpoints, for a tool with a public app. The tool proves its endpoint itself. |
| `NoEndpoint`, `Volumes` | Two proofs of `Live`, also for an app that does not start |
| `StopApp` | Stops the app. Several looks prove that no instance runs, and that the volume is there but not attached. |
| `Stopped` | Only the proof of `StopApp`, for a tool that sends the stop itself |
| `StartApp` | Deploys the stopped app again. The ledger has the time before the command. |
| `Redeploy` | Only the deployment of `StartApp`. It sends the command one time, also without an answer. |
| `Isolated` | Proves that a zone is in the region of its record, and that it has no pull zone |
| `NewZone` | Creates the zone, proves that it is not public, and returns its password. The file with the password goes away at once. |
| `CreateZone`, `Credentials` | The two parts of `NewZone`, for a tool that saves its progress between them, or needs a read-only password |
| `Command` | The arguments of a command for one resource |

| Refuses | Result |
|---|---|
| A name that is not free | `Fatal`. Nothing is created. |
| The end of the run directly before a creation | Error. The ledger has no intent, so the cleanup does not wait for the resource. |
| Two resources with the name of the run, before its ID is known | `Fatal`. Nobody knows which one is from the run, so the cleanup deletes none. |
| An ID and a name that do not belong together, for example a second app with the name of a known one | `Fatal` |
| A volume that is not planned | `Fatal`. The app stays. |
| A second start, if the field `id` in the file of the CLI does not name the app | `Fatal`, because the CLI could create a second app, or change a different one |
| A second app after the second start | `Fatal`. The cleanup removes both. |
| A file with the password that has a different value, one more line, or a name two times | Error |

## Cleanup

`Frame` calls the cleanup. `Session.Cleanup` does it for a run that did not end, and needs only its folder. You can repeat it. Ctrl-C does not stop it.

1. It deletes the private folder.
2. It waits for each resource that a command without an answer can still create.
3. It looks before each deletion, and deletes only an exact ID from the ledger. `Permit` must accept the command.
4. Several looks prove the end. For an app, the CLI must also answer 404 for this ID, and show no volume. `Absent` of the resource keeps the times of these looks.

With `Own`, the tool can read an app directly before its deletion, and gives one more proof of its end. The cleanup then sends only the deletion, and no stop before it. `CleanupWith` is `Cleanup` for such a tool.

The drill has its own cleanup. It stops each app before the deletion, reads the exact app before each change, and saves the time of each look. It takes the rule for the 404 from `Missing`.

**A deletion without an answer is no failure** if the looks prove the end.

A resource without this proof keeps the run open, and the error has its name. A run of the stand-in never uses the real CLI.

### Runs from before Docker Hub

The cleanup reads only a ledger with an image of `bunnyway/magic-postgres` on Docker Hub. It refuses an older run with an image from a different place, and the error names this cause. It sends no command, and changes no record.

**No resource can be open there.** Each of these ledgers has `"closed": true`: an earlier cleanup proved that nothing is left. No new run can start with such an image. So the folder needs no cleanup. Keep it as evidence.

A tool with its own form of the ledger does not use this check. See `Own`.

## Test account

[`standin`](standin) is the account of the CLI in memory, for the tests of the tools. `Account` answers each command in the recorded form. **Only `_test.go` files can import it.** `offline_test.go` checks this. It proves nothing about the platform.

| The account has | The tool adds |
|---|---|
| Version, lists, creation, deletion, the 404 answers, volumes, the stop, the restart, new settings, a new endpoint and its removal, and the file with the ID of the app | `Deployed`: what starts in the containers after a deployment, a restart, or a new setting. It also gives a new endpoint its address. `Ended`: what stops before it, or at a stop. |
| One foreign app and one foreign zone. `Left` finds them if they are gone. | `Console` and `Logs`: the answers of the containers |
| `Faults`: the list of the common faults | Its own faults, with `Fault`, `At`, and `Broken` |
| Fields in `App` for an app that is not usual: its status, no instance, other regions, and endpoints | Their values, in `Deployed` |
| `Calls`: all commands. `Hook` gets each one before its effect. `Lose` drops one answer. | The expected results |

**Each tool with this account gives the complete list to its good run, with `Each`.** A table of the tool has the expected result of each row, or the reason why the row does not apply. A missing row fails the test, so a new row reaches all tools. A passed run must also show the fault, for example with one more command. `TestCommonFaults` of [`update`](../update) is an example. The ones of [`recoveryguard`](../recoveryguard), [`reliability`](../reliability), and [`tls`](../tls) have several kinds of runs.

A test of the tool plants the rows with `Own`: the stop at each command, the end like SIGKILL, and too many open runs.

## What a session loads

This counts the lines of Go code, without tests, of all packages below `test/` that a tool uses, with its own. Run it at the top of the repository:

```sh
for tool in platform/{quickstart,rpo,retention,reliability,update,tls,recoveryguard} manualrestore/host; do
  go list -deps -f '{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}' ./test/$tool/... |
    grep "^$PWD/test/" | xargs cat | wc -l | xargs echo $tool
done
```

| Tool | Before the base | With the runner | Without the planning tool | With the record and the cleanup | With `quickstart` on the base | With `retention` on the base | With `update` on the base | With `recoveryguard` on the base | With `reliability` on the base | With the drill on the base | With `tls` on the base |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `quickstart` | 8,304 | 8,304 | 2,325 | 2,341 | 4,042 | 4,062 | 4,194 | 4,176 | 4,228 | 4,287 | 4,323 |
| `rpo` | 11,586 | 11,680 | 9,113 | 10,212 | 11,014 | 11,037 | 11,188 | 11,155 | 11,207 | 10,926 | 10,960 |
| `manualrestore/host` | 12,767 | 12,861 | 10,294 | 11,405 | 12,236 | 12,259 | 12,409 | 12,381 | 12,433 | 12,152 | 12,197 |
| `retention` | 14,571 | 14,665 | 12,098 | 13,197 | 13,999 | 5,371 | 5,495 | 5,468 | 5,520 | 5,579 | 5,596 |
| `reliability` | 16,911 | 17,005 | 14,438 | 10,336 | 10,402 | 10,422 | 10,507 | 10,454 | 10,488 | 10,547 | 10,559 |
| `update` | 18,655 | 18,749 | 16,173 | 16,623 | 17,425 | 17,448 | 4,406 | 4,335 | 4,387 | 4,446 | 4,461 |
| `tls` | 21,689 | 21,783 | 19,216 | 19,666 | 20,468 | 20,695 | 20,813 | 20,790 | 20,824 | 20,542 | 7,278 |
| `recoveryguard` | 24,638 | 24,732 | 22,156 | 22,606 | 23,408 | 23,490 | 23,600 | 11,440 | 11,481 | 11,540 | 11,578 |

The base is now larger, so a tool with its own copy of these parts loads more. The numbers get smaller when a tool drops its copy, or stops the import of a different tool. `quickstart` never used a different tool, so for it the base only adds lines. Its own code is smaller. `retention` no longer loads the drill. `update` no longer loads the drill, `reliability`, and `rpo`. `recoveryguard` no longer loads the drill, `reliability`, `retention`, and `update`. `tls` no longer loads the drill and `reliability`.

`reliability` no longer needs the drill. Only its tests imported it, and this table counts no tests. So the number of the tool does not get smaller.

The drill and the [crash test](../rpo/README.md) are one tool. It keeps its jobs, its gate, its form of the ledger, and its stand-in, so most of its lines stay.
