# Refusal and restore in the own start of the platform

Does the image refuse an empty volume with an existing backup when Magic Containers starts it itself? Does it restore this volume after the approval? The [other run](README.md) starts the image with `apps exec` in an idle container.

| Run | State |
|---|---|
| [Refusal](#refusal) | Passed on Magic Containers, run `f76d9640` |
| [Restore with an approval](#restore-with-an-approval) | Passed on Magic Containers with the private candidate `10e3089` (`f9a7b1613b1c`), runs `f146be32`, `80a273dc`, and `ca1c6354` |

## Refusal

**State: passed on Magic Containers in DE with real Bunny Storage and private canary `e8159a0`.** The source backed up and stopped. Normal platform startup of the second app on a new volume logged `MP401` without any initialization, readiness, or restore marker in the bounded sample. Run `f76d9640`, `evidence/nativestart.json`; both apps, their volumes, and the test zone were verified removed.

### Steps

1. The source starts in an empty zone, and makes one backup.
2. The log of the source must show `MP202` and `MP201`. This proves that the search finds a creation and a start.
3. The source stops. 3 looks prove it.
4. The second app starts with a new volume and the settings of the source. It has no `command`, no endpoint, and no approval.
5. The log of exactly this app must show `MP401`, or `MP420` in an image that can restore. It must not show `MP202`, `MP201`, or `MP406`. 6 looks one after the other must agree.
6. The cleanup removes both apps with their volumes, and then the zone. It proves each absence.

Each wait has 10 minutes at most. The run saves no line of a log.

### Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability
go build -o "$up/nativestart" ./test/platform/recoveryguard/cmd/nativestart
image=ghcr.io/bunnyway/magic-postgres-candidate:canary-e8159a0-51665737636@sha256:21dd4f0cb9e0898df1d581646bfd10bd584c9658c3b557fdaf7d6ac5b08f3254

"$up/nativestart" plan -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 340    # starts nothing

# This creates resources that cost money.
"$up/nativestart" run -profile default -registry 1249 -image $image -allowance-usd 2 -outside-usd 340 \
  -minutes 30 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with an incomplete cleanup. This removes what all dead runs in the root folder left.
"$up/nativestart" cleanup -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"
```

- `-outside-usd` is the sum for all runs outside of the root folder. Add each later run.
- The run needs two of the three places for open runs. One run of [tls](../tls/README.md) fits beside it.
- Exit code 0 is a pass, 1 a failure, and 2 a wrong option.
- The result is `evidence/nativestart.json` in the folder of the source.

### Not proven by a pass

- The state of the volume and of S3 after the refusal. The other run compares both.
- Automatic takeover, or fencing

## Restore with an approval

The run does the steps of [docs/restore.md](../../../docs/restore.md) with encrypted backups. No app has a command, and the source has no `BACKUP_NAME`, so its app ID is the name. Three groups run at the same time, each one with its own zone:

| Group | Apps | Cases |
|---|---|---|
| `lost` | 3 | **Lost volume:** refusal, approval, restore, new full backup. **Same approval again:** a restart is a normal start, and a second empty volume refuses with `MP417`. |
| `copy` | 3 | **Copy** into a new backup name: the files of the original do not change, and the jobs are off. **Moment:** only the rows before `RESTORE_TO` are there. |
| `interrupted` | 2 | **Interrupted restore:** a stop after `MP406`, then the same approval on the same volume. |

### Proofs

- **Source:** 500 rows before the backup, 500 after it, and 500 after the moment. It also has 5 extensions with data, and a job that writes each second. It stops before a different app starts.
- **Data:** the sum of all rows, a known answer of each extension, a check of all B-tree indexes, and the system ID of the source.
- **Approval:** the run reads only the setting from the log of the exact app. It must have the ID of this app and its backup name. The run sends it one time, with `apps env set`.
- **The container has the setting:** `magic-postgres status` shows `Approval used at this start`. After a restart it shows `without an effect`.
- **One restore:** the log has `MP407` one time. The interrupted restore has two or more `MP406`.
- **S3:** the run lists the zone from this computer. It compares the name, size, time, and sum of each file.
- **Times:** from the deploy, and from the approval, to the first query. The run looks each 5 seconds, so they are upper limits. The time from the deploy includes the looks before the approval.

### Run the restore cases

Use an image that can restore. The canary `e8159a0` cannot. Start this in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability
go build -o "$up/nativestart" ./test/platform/recoveryguard/cmd/nativestart
mkdir -m 700 "$up/restore"    # only one time
image=ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST
options=(-profile default -registry 1249 -image "$image" -allowance-usd 2 -outside-usd 356)

"$up/nativestart" restore-plan "${options[@]}"    # starts nothing

# This creates resources that cost money: 3 zones and 8 apps.
"$up/nativestart" restore "${options[@]}" -minutes 45 -root "$up/restore" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with an incomplete cleanup. This removes what all dead runs below the folder left.
"$up/nativestart" cleanup -root "$up/restore" -cli "$(command -v bunny)" -home "$HOME"
```

- Use a separate root folder: the program `reliability` cannot read a folder with groups.
- `-outside-usd` is the sum for all runs outside of this folder. 356 is 346 for the earlier runs, and 10 for those in `$up/runs`. Add each later run.
- `-allowance-usd` is for each group. The groups count for each other.
- `-group lost` runs only one group. Two commands with different groups can run at the same time.
- `-files 900` is the number of change files for the interrupted restore. It must be long enough for the stop, which comes up to 23 seconds after the command. If the restore ends before the stop, the run fails, and asks for more.
- Ctrl-C starts the cleanup. After SIGKILL, use the command `cleanup`.
- Exit code 0 is a pass of all selected groups, 1 a failure, and 2 a wrong option.
- The result of a group is `evidence/restore.json` in the folder of its source.

### Not proven by a pass

- A sudden loss of the source: it stops cleanly
- A used approval on a new volume of the **same** app. `TestApproval` in `test/image` has this case.
- Automatic takeover, fencing, or large data

## Unknown on the platform

1. **Lines of an earlier container.** The interrupted restore needs the `MP406` of both containers. If the platform loses the first one, the run fails.
2. **How late a line is.** If `MP406` arrives very late, the restore can end before the stop.
3. **The upload of many change files.** Nobody measured 900 files. A batch of 100 has 2 minutes.

## Tests

```sh
go test -race -short ./test/platform/recoveryguard/...    # 20 seconds, no Docker, no network

# With Docker, 2 minutes. Without the variable, it builds the project.
GUARD_TEST_IMAGE=IMAGE go test -count=1 -run TestRealRestore -v ./test/platform/recoveryguard/
```
