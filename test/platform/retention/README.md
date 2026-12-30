# Deletion of old backups on Bunny Storage

Real backups from past days, one isolated place, and a deletion that dies in the middle.

**State: tested with the S3 stand-in, and in a real zone in DE.** The containers run on a local computer. The product deletes old backups always, but some proofs are [missing](#missing).

## How it works

1. **Fixture.** A local container makes backups with a wrong clock, from past days until now. The archive and the schedule are those of the product. Two old full backups must go. In a live run, there are 13 backups from 34 days, 14 days stay, and the second old full backup has no incremental one.
2. **Upload.** Only into a zone without files. All files are read back and compared.
3. **Deletion.** The code of the product runs in a local container with the correct clock. S3 can refuse requests with a wrong clock, so only step 1 has one.
4. **Gate.** It is between the backup tool and S3. It permits only the deletion of the selected files. The first other request closes it. In a live run, it signs again with the real password, and sends the request to Bunny with TLS. The containers know only an invented zone and password.
5. **End.** All files of the run go. If there is one other file, nothing goes.

The test selects the old files with the rule of the documentation, and not with the code of the product.

## What the rehearsal proves

| Subject | Proof |
|---|---|
| Death of the container at two points | All kept files have the same content. The oldest and the newest moment restore. |
| Next deletion, after a death with a new `backup.info` | All old files are gone, and all kept files are the same. Both moments restore. |
| Next deletion, after a death without it | **The product refuses with `MP318`, and deletes nothing.** Both moments restore. This is not a repair: see [below](#death-before-the-new-backupinfo). |
| Next deletion, after a restore in the past | `TestRestoredHistory` makes these backups, with two timelines. The live case below deletes them. |
| Permission | A wrong phrase deletes nothing |
| Encryption | The backups of `TestRehearsal` have a passphrase, and those of the other tests have none |
| Normal program of the image, 14 days, only with the stand-in | `TestProduct`: it deletes the old files, also after a death and the next backup. The kept files stay the same, and three moments restore. |
| Cleanup | The zone is empty |

## Death before the new `backup.info`

`TestNextBackup` stops the container at each change. The oldest full backup F has one incremental backup I. The tool deletes the manifests of I first.

| Last change before the death | Next deletion | Deletion after the next backup |
|---|---|---|
| A manifest file of I or F | Refuses, 0 changes | Works. All old files are gone. |
| New `backup.info`, old `backup.info.copy` | Works | Not necessary |

- In each state, all kept files have the same content, and both moments restore.
- The next backup removes each backup without a manifest from `backup.info`. It deletes no old file.
- After the death at a manifest of I, F stays in the list alone. `TestFullBackupAlone` has such a backup without a death.
- If no other full backup is too old, the rest of F and I stays, and no message tells it. The next deletion of a different backup removes it.

## Run

```sh
go test -short -race ./test/platform/retention/...    # some seconds, no Docker, no network

# With Docker, 1 minute. It needs the network for the package faketime.
RETENTION_TEST_IMAGE=IMAGE go test -count=1 -run TestRehearsal -v ./test/platform/retention/

# With Docker, some minutes
RETENTION_TEST_IMAGE=IMAGE go test -count=1 -run 'TestNextBackup|TestFullBackupAlone|TestProduct' -v ./test/platform/retention/
```

- Without `RETENTION_TEST_IMAGE`, it builds the project.
- `RETENTION_FIXTURE_OUT=/NEW/FOLDER` keeps the fixture. It is usable for 23 hours, because then the product wants a new backup.

## Live run

About 10 minutes, some MB of storage, and no manual step. It needs Docker and the network.

```sh
go run ./test/platform/retention/cmd/retention run -dir /NEW/FOLDER -cli /PATH/bunny -home /HOME \
  -profile default -region REGION -image NAME@sha256:DIGEST
```

- `-passphrase` encrypts the backups. Do one run with it, and one without. They can run at the same time.
- After each death and each next deletion, three moments must restore: the oldest, the first kept hour, and the newest.
- It creates one zone `mpg-ret-*`, and stops if this zone has a pull zone. The ID is in `zone.json` before the first file. At the end, three lists must have neither the ID nor the name.
- The folder must be new, and outside of a repository. The result is in `evidence/summary.json`, without a secret.
- The deletion is the code of this folder, not of the image. The image has only the backup tool, the archive command, and Postgres. So use the revision of the image.
- After a signal, the zone, the local containers, and their volumes go too.
- If the process dies: `retention cleanup -dir FOLDER -cli /PATH/bunny -home /HOME -profile default`.

What this run does not prove: the TLS connection of the backup tool itself to Bunny, a run on Magic Containers, the normal program of the image with Bunny, and R6 to R9. The group `deletion` of [nativestart](../recoveryguard/NATIVE.md#deletion-of-old-backups) proves the first three with the same backups.

What Bunny does differently from the stand-in:

- A new zone does not exist for S3 for some seconds. The run waits for it.
- The list also has the markers of folders that still have files.
- The list has no XML namespace, and conditional writes sometimes have one winner. The behaviour tests accept both.
- A folder that is the prefix of a list is not in it, also if it is empty.
- The check before a deletion is slow: one check of 15 MB took 1 minute 53 seconds with one process. The product now uses two.

**Open:** in one run, the product refused with "did not confirm the backups that stay", and not with the usual reason. It deleted nothing. The cause is not known, and nobody knows how often this occurs. A later run repeated only the check in the same state: up to 17 more checks showed no difference, and only the first one is in the log. `MP318` now also names the cause, so read it if this occurs again. It did not occur in four later runs with two processes.

`trouble` in the evidence has error answers of Bunny, cut answers, and each 404 for an uploaded file that nobody asked to delete. It does not have a wrong list or a wrong content with the status 200. So an empty `trouble` does not exclude Bunny as the cause.

## Deletion by the image on Magic Containers

These runs use the backups of this folder. The image on the platform does the deletion.

| Run of the live list | Test that makes the backups | Expected |
|---|---|---|
| `retention/image` | `TestHistory` | All old files are gone |
| `retention/after-restore` | `TestRestoredHistory`: loss of the volume, and a restore with an approval | `MP317`, and all old files are gone |
| `retention/after-interruption` | `TestInterruptedHistory`: death of the container before the new `backup.info` | `MP318` and `backups_kept`, and all files stay |
| `events/deletion-wrong` | `TestHistory` | `MP319` and `deletion_wrong`, after the loss of a kept file |

The first one is in [nativestart](../recoveryguard/NATIVE.md#deletion-of-old-backups), and the others are in [reliability](../reliability/README.md#deletion-of-old-backups). **The last three passed on Magic Containers with the image `19.0-v3.rc1`,** one time each. The restore and the interruption before the deletion were on a local computer.

## Dry run

```json
{
  "fixture": "/NEW/FOLDER",
  "zone": "mpg-ret-abcdefghijkl",
  "inventory": {"at": "2025-01-31T12:00:00Z", "zones": ["NAMES", "OF", "ALL", "ZONES"]}
}
```

```sh
go run ./test/platform/retention/cmd/retention plan -spec FILE    # connects to nothing, and writes nothing
```

- The zone must not exist yet. The inventory can be 15 minutes old. The tool cannot check that it is complete.
- Do not save the answer of `bunny storage zones list`: it has passwords. Save only the names.

## Missing

| ID | What |
|---|---|
| R6 | The product itself deletes on Magic Containers after BACKUP_DAYS real days, with its real clock. The fixture cannot prove this. |
| R7 | A deletion while Postgres sends change files, and a restart directly after a deletion. |
| R8 | Two containers with the same place in S3. Nothing stops the second deletion. |
| R9 | More than 1000 files, more than one timeline, and the size of a real customer. |

The live run closed R1 to R5. The product closed R10.
