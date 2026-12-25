# Deletion of old backups on Bunny Storage

Real backups from past days, one isolated place, and a deletion that dies in the middle. The product itself never deletes.

**State: tested only with the S3 stand-in on a local computer.** Nobody ran it with bunny.net.

**Blocked:** no command connects to bunny.net. See [Missing](#missing).

## How it works

1. **Fixture.** A local container makes 10 backups with a wrong clock, from 26 days ago until now. The archive and the schedule are those of the product. Two old full backups must go.
2. **Upload.** Only into a zone without files. All files are read back and compared.
3. **Deletion.** The code of the product runs in a local container with the correct clock. S3 can refuse requests with a wrong clock, so only step 1 has one.
4. **Gate.** It is between the backup tool and S3. It permits only the deletion of the selected files. The first other request closes it.
5. **End.** All files of the run go. If there is one other file, nothing goes.

The test selects the old files with the rule of the documentation, and not with the code of the product.

## What the rehearsal proves

| Subject | Proof |
|---|---|
| Death of the container at two points | All kept files have the same content. The oldest and the newest moment restore. |
| Next deletion, after a death with a new `backup.info` | All old files are gone, and all kept files are the same. Both moments restore. |
| Next deletion, after a death without it | **The product refuses with `MP318`, and deletes nothing.** Both moments restore. This is not a repair: see [below](#death-before-the-new-backupinfo). |
| Permission | A wrong phrase deletes nothing. No program of the image turns the deletion on. |
| Cleanup | The zone is empty |

## Death before the new `backup.info`

`TestNextBackup` stops the container at each change. The oldest full backup F has one incremental backup I. The tool deletes the manifests of I first.

| Last change before the death | Next deletion | Deletion after the next backup |
|---|---|---|
| First or second manifest file of I | Refuses, 0 changes | **Refuses again, also after one more full backup.** 0 changes. |
| First or second manifest file of F | Refuses, 0 changes | Works. All old files are gone. |
| New `backup.info`, old `backup.info.copy` | Works | Not necessary |

- In each state, all kept files have the same content, and both moments restore.
- The next backup removes each backup without a manifest from `backup.info`. It deletes no old file.
- In the first line, F then stays in the list alone. The tool writes `expire adhoc backup F`, and the product only knows `expire adhoc backup set F, I`.
- The death is not necessary: `TestFullBackupAlone` gets the same refusal without it.
- If no other full backup is too old, the rest of F and I stays, and no message tells it. The next deletion of a different backup removes it.

## Run

```sh
go test -short -race ./test/platform/retention/...    # some seconds, no Docker, no network

# With Docker, 1 minute. It needs the network for the package faketime.
RETENTION_TEST_IMAGE=IMAGE go test -count=1 -run TestRehearsal -v ./test/platform/retention/

# With Docker, 5 minutes
RETENTION_TEST_IMAGE=IMAGE go test -count=1 -run 'TestNextBackup|TestFullBackupAlone' -v ./test/platform/retention/
```

- Without `RETENTION_TEST_IMAGE`, it builds the project.
- `RETENTION_PATCHED=1` is for a product that can delete a full backup alone.
- `RETENTION_FIXTURE_OUT=/NEW/FOLDER` keeps the fixture. It is usable for 23 hours, because then the product wants a new backup.

## Dry run

```json
{
  "fixture": "/NEW/FOLDER",
  "zone": "mpg-ret-abcdefghijkl",
  "inventory": {"at": "2026-12-25T12:00:00Z", "zones": ["NAMES", "OF", "ALL", "ZONES"]}
}
```

```sh
go run ./test/platform/retention/cmd/retention plan -spec FILE    # connects to nothing, and writes nothing
go run ./test/platform/retention/cmd/retention run                # always refuses, and shows the list below
```

- The zone must not exist yet. The inventory can be 15 minutes old. The tool cannot check that it is complete.
- Do not save the answer of `bunny storage zones list`: it has passwords. Save only the names.

## Missing

| ID | What |
|---|---|
| R1 | A person approves the sandbox, its cost, and one complete download of all backups for each deletion. |
| R2 | The run creates its own zone, saves its ID before the first write, and proves at the end that this ID is gone. |
| R3 | The gate sends requests to the real address of Bunny S3 with TLS. Now it knows only the stand-in. |
| R4 | The behaviour tests of test/s3 pass in this zone: deletion of many files, markers of empty folders, and the list directly after a deletion. |
| R5 | A passed run with bunny.net: interruption, second deletion, both restores, and the empty zone. |
| R6 | The product itself deletes on Magic Containers after BACKUP_DAYS real days, with its real clock. The fixture cannot prove this. |
| R7 | A deletion while Postgres sends change files, and a restart directly after a deletion. |
| R8 | Two containers with the same place in S3. Nothing stops the second deletion. |
| R9 | Encrypted backups, more than 1000 files, more than one timeline, and the size of a real customer. |
| R10 | Change the product: it never deletes a full backup without incremental ones, and refuses with MP318 each time. A death after the first deleted manifest can make such a backup, and the next backup does not help. TestNextBackup and TestFullBackupAlone show it. |

R1 to R5 are the test with the sandbox. R6 to R10 stay open after it.
