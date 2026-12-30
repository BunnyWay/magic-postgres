# Refusal and restore in the own start of the platform

Does the image refuse an empty volume with an existing backup when Magic Containers starts it itself? Does it restore this volume after the approval? The [other run](README.md) starts the image with `apps console` in an idle container.

| Run | State |
|---|---|
| [Refusal](#refusal) | Passed on Magic Containers |
| [Restore with an approval](#restore-with-an-approval) | Passed on Magic Containers |
| [Write load](#write-load) | Passed only with local containers |
| Old volume, and backups without a passphrase | Passed on Magic Containers |
| [Deletion of old backups](#deletion-of-old-backups) | **Failed** on Magic Containers with an earlier image: it deleted the first old full backup, and refused the second one with `MP318`. The image is corrected now. No live run has the correction yet. |
| [Ambiguous backup location](#ambiguous-backup-location) | Passed on Magic Containers |

The live runs used earlier builds of the image. A new image needs its own runs.

## Refusal

**State: passed on Magic Containers in DE with real Bunny Storage.** The source made a backup, and stopped. The platform started the second app on a new volume. Its log had `MP420`, and no sign of a new database, a start, or a restore in 6 looks. Both apps, their volumes, and the zone were verified removed.

### Steps

1. The source starts in an empty zone, and makes one backup.
2. The log of the source must show `MP202` and `MP201`. This proves that the search finds a creation and a start.
3. The source stops. 3 looks prove it.
4. The second app starts with a new volume and the settings of the source. It has no `command`, no endpoint, and no approval.
5. The log of exactly this app must show `MP420`, or `MP401` from an image that cannot restore. It must not show `MP202`, `MP201`, or `MP406`. 6 looks one after the other must agree.
6. The cleanup removes both apps with their volumes, and then the zone. It proves each absence.

Each wait has 10 minutes at most. The run saves no line of a log.

### Run

Start it in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability
go build -o "$up/nativestart" ./test/platform/recoveryguard/cmd/nativestart
image=bunnyway/magic-postgres:TAG@sha256:DIGEST

"$up/nativestart" plan -profile default -registry REGISTRY_ID -region REGION -image $image -allowance-usd 2    # starts nothing

# This creates resources that cost money.
"$up/nativestart" run -profile default -registry REGISTRY_ID -region REGION -image $image -allowance-usd 2 \
  -minutes 30 -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with an incomplete cleanup. This removes what all dead runs in the root folder left.
"$up/nativestart" cleanup -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"
```

- `-region` is necessary, and is one of the [shared setting](../README.md#regions). The setting also has the region of the zone.
- The run needs two of the three places for open runs. One run of [tls](../tls/README.md) fits beside it.
- Exit code 0 is a pass, 1 a failure, and 2 a wrong option.
- The result is `evidence/nativestart.json` in the folder of the source.

### Not proven by a pass

- The state of the volume and of S3 after the refusal. The other run compares both.
- Automatic takeover, or fencing

## Restore with an approval

The run does the steps of [docs/restore.md](../../../docs/restore.md). Only the app of the group `deletion` has a command. In `lost`, `copy`, `interrupted` and `load`, the source uses its app ID as the backup name. Six groups run at the same time. Each group uses a separate zone.

| Group | Apps | Cases |
|---|---|---|
| `lost` | 3 | **Lost volume:** refusal, approval, restore, new full backup. **Same approval again:** a restart is a normal start, and a second empty volume refuses with `MP417`. |
| `copy` | 3 | **Copy** into a new backup name: the files of the original do not change, and the jobs are off. **Moment:** only the rows before `RESTORE_TO` are there. |
| `interrupted` | 2 | **Interrupted restore:** a stop after `MP406`, then the same approval on the same volume. **Old volume:** the source starts again while the restore is open, and after it. **No passphrase:** a backup, and a restore from it. |
| `load` | 2 | **Write load:** writes, a restart during writes, and a restore. No confirmed row is missing. |
| `deletion` | 1 | **Old backups:** the normal program of the image deletes them. See [below](#deletion-of-old-backups). |
| `unclear` | 1 | The image refuses an [ambiguous backup location](#ambiguous-backup-location) with `MP307`. |

`lost`, `copy`, and `load` have a passphrase. The other groups have none.

### Proofs

- **Source:** 500 rows before the backup, 500 after it, and 500 after the moment. It also has 5 extensions with data, and a job that writes each second. It stops before a different app starts.
- **Data:** the sum of all rows, a known answer of each extension, a check of all B-tree indexes, and the system ID of the source.
- **Approval:** the run reads only the setting from the log of the exact app. It must have the ID of this app and its backup name. The run sends it one time, with `apps env set`.
- **The container has the setting:** `magic-postgres status` shows `Approval used at this start`. After a restart it shows `without an effect`.
- **One restore:** the log has `MP407` one time. The interrupted restore has two or more `MP406`.
- **Old volume:** the new log lines of the source have `MP409` with the correct reason: first the open restore, then the older volume. They never have `MP201`, `MP202`, or `MP406`. S3 does not change. Only one of the two apps runs at a time.
- **Passphrase:** The first bytes of `backup.info` show if pgBackRest encrypts the backup.
  In `lost`, the source uses a passphrase and must not log `MP324`.
  In `interrupted`, the source references `SECRET_BACKUP_PASSPHRASE` in `bunny.jsonc` but omits the secret from `.env`.
  Its log must show `MP324` and name the missing secret.
  The second app restores without `BACKUP_PASSPHRASE` and must also log `MP324`.
- **S3:** the run lists the zone from this computer. It compares the name, size, time, and sum of each file.
- **Times:** from the deploy, and from the approval, to the first query. The run looks each 5 seconds, so they are upper limits. The time from the deploy includes the looks before the approval.

### Run the restore cases

Use an image that can restore. Start this in the root of the repository:

```sh
up=$HOME/.local/state/magic-postgres-reliability
go build -o "$up/nativestart" ./test/platform/recoveryguard/cmd/nativestart
mkdir -m 700 "$up/restore"    # only one time. For the group deletion, it must be outside of a repository.
image=bunnyway/magic-postgres:TAG@sha256:DIGEST
options=(-profile default -registry REGISTRY_ID -region REGION -image "$image" -allowance-usd 2)

"$up/nativestart" restore-plan "${options[@]}"    # starts nothing

# This command creates 6 zones and 12 apps. These resources cost money.
"$up/nativestart" restore "${options[@]}" -minutes 45 -root "$up/restore" -cli "$(command -v bunny)" -home "$HOME"

# Only if it died, or ended with an incomplete cleanup. This removes what all dead runs below the folder left.
"$up/nativestart" cleanup -root "$up/restore" -cli "$(command -v bunny)" -home "$HOME"
```

- Use a separate root folder: the program `reliability` cannot read a folder with groups.
- `-allowance-usd` is for each group.
- `-region` is necessary, and is one of the [shared setting](../README.md#regions). The setting also has the region of the zone.
- `-group lost` runs only one group. Two commands with different groups can run at the same time.
- `-files 900` is the number of change files for the interrupted restore. It must be long enough for the stop, which comes up to 23 seconds after the command. If the restore ends before the stop, the run fails, and asks for more.
- Ctrl-C starts the cleanup. After SIGKILL, use the command `cleanup`. Both also remove the local containers and volumes of the group `deletion`.
- Exit code 0 is a pass of all selected groups, 1 a failure, and 2 a wrong option.
- The result of a group is `evidence/restore.json` in the folder of its source.

### Write load

`-group load` runs only this group:

1. Two sessions write at the same time: one writes orders, and one writes about 150 MB of bulk rows. The database must confirm one order or more between the first and the last bulk transaction. The transaction numbers show it.
2. It restarts the source during a batch of orders. If the batch was complete, did not start, or ended before the restart, the run fails. It also fails if the numbers of the batch have a gap, or end before the newest order that a look saw.
3. It writes more orders, waits until all changes are in S3, and compares all rows.
4. It stops the source, restores the backup into the new volume of a second app, and compares all rows again.

Each order is in `evidence/orders.jsonl` before it goes out. A confirmed order must be there after the restart and after the restore. An order without an answer is unknown. After the restore, the number of all orders must be the same as in the source.

| Fact | Meaning | Limit in the [live list](../README.md) |
|---|---|---|
| `archive_seconds` | The longest time from a complete change file to its upload, for each of the three writes. It is an upper limit, and includes the restart. | 60 |
| `stop_seconds` | From the stop request to the end of the server that had the writes, from its log. The private server of each start does not count. | 30 |
| `orders_missing` | Confirmed orders that are not in the database | 0 |

The tool only measures the two times. The live list compares them with the limits.

**Not proven, on purpose:**

- That an order commits while one bulk transaction is open
- The length of a pause
- The speed of the replay

### Not proven by a pass

- A sudden loss of the source: it stops cleanly
- A clone of an old volume. The old volume is that of the source.
- A used approval on a new volume of the **same** app. `TestApproval` in `test/image` has this case.
- Automatic takeover, fencing, or large data

## Deletion of old backups

The backups must be older than 14 days, but no app is that old. So a local container makes them with a wrong clock, together with their database. After a restore, the image keeps all backups from before it. So the app gets the database itself, and not a restored one.

1. `TestHistory` in [retention](../retention/README.md) makes 13 backups from 34 days, and packs the volume. This needs Docker.
2. The run uploads the backups and the volume into a new zone.
3. The app starts with a `command` that only waits for a database. The run gives it the volume, and the command becomes the normal program of the image.
4. The log must show `MP201`, and one `MP317` for each old full backup. `MP318` fails the run, and its reason is in the result. `MP319` fails it too.
5. The app stops. The run reads all files of the zone. Exactly the files that the guide names must be gone, and all others must have the same content. New files of the image are fine.
6. `TestMoments` restores the oldest, the first kept, and the newest moment in local containers.

`-repo` is this repository. The default is the current folder. The logs of the two tests are in `evidence`.

Not proven: the age of the backups, a deletion after 14 real days, an interrupted deletion, and a restore by the image. The command [retention run](../retention/README.md) interrupts the deletion.

## Ambiguous backup location

Use `nativestart restore` with `-group unclear` to run only `basic/unclear-place`. The test simulates an incomplete backup.

1. The tool writes one data file without backup metadata to a new zone. It switches to read-only access and verifies the listing.
2. Magic Containers starts one app with an empty volume and the same backup name. The app has no `command` or restore approval.
3. Six consecutive log checks must find `MP307`. Each check fails if it finds `MP202`, `MP201` or `MP406`.
4. The tool stops the app and compares the entire zone, including other backup locations.
   Each entry must keep its name, size, modification time and ETag. No entry can appear or disappear.

The live gate requires `MP307` and `files_unchanged` equal to 8. The listing includes one file and seven folder markers.
The test does not inspect the volume after the refusal or interrupt a real backup.

## What the interrupted restore needs from the platform

The live runs had all three. A different answer fails the run:

1. **Lines of an earlier container.** The log must have the `MP406` of both containers.
2. **`MP406` in time.** If it arrives very late, the restore can end before the stop.
3. **The upload of 900 change files.** A batch of 100 has 2 minutes.

## Tests

```sh
go test -race -short ./test/platform/recoveryguard/...    # 1 minute, no Docker, no network

# With Docker, 3 minutes. Without the variable, it builds the project.
GUARD_TEST_IMAGE=IMAGE go test -count=1 -run TestRealRestore -v ./test/platform/recoveryguard/
```
