# Common base of the live test tools

Read this page, and not the code, if you change a tool.

**The base knows no tool.** It has no list of commands, no SQL, no test case, and no field of a result. It needs no tool, no shared check, and not `test/scale`, also not through a different package. `offline_test.go` in [`cmd/platform`](../cmd/platform) checks this, and also that no tool imports a different one.

## Runner

`Runner` starts the Bunny CLI for one run. Make one for each run, with the CLI, the folder of the run, the question `Permit`, and the log.

| Offers | What it does |
|---|---|
| `Call` | Starts a command with a time limit, and returns its output and its code. The tool looks at the code. The end of the run stops the command. |
| `Change` | The same for a command that changes something. It drops the output. The end of the run does not cut it. A code other than 0 is an error. |
| `Start` | Starts a command without a wait for its end. The output arrives live. |
| `Hide`, `Leaks` | `Hide` adds a secret. `Leaks` looks for all of them in a text, for example before you save evidence. |
| `Process` | The real CLI. It sends a script above 1024 bytes in parts, and starts it only if its sum is right. |
| `Marks` | `Frame` puts the word of the tool around a script. `Read` returns the output between the marks, and the exit code. |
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

## What a session loads

This counts the lines of Go code, without tests, of all packages below `test/` that a tool uses, with its own. Run it at the top of the repository:

```sh
for tool in platform/{quickstart,rpo,retention,reliability,update,tls,recoveryguard} manualrestore/host; do
  go list -deps -f '{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}' ./test/$tool/... |
    grep "^$PWD/test/" | xargs cat | wc -l | xargs echo $tool
done
```

| Tool | Before the base | With the runner | Without the planning tool |
|---|---|---|---|
| `quickstart` | 8,304 | 8,304 | 2,325 |
| `rpo` | 11,586 | 11,680 | 9,113 |
| `manualrestore/host` | 12,767 | 12,861 | 10,294 |
| `retention` | 14,571 | 14,665 | 12,098 |
| `reliability` | 16,911 | 17,005 | 14,438 |
| `update` | 18,655 | 18,749 | 16,173 |
| `tls` | 21,689 | 21,783 | 19,216 |
| `recoveryguard` | 24,638 | 24,732 | 22,156 |

The numbers get smaller when a tool stops the import of a different tool.
