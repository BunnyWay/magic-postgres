# Backups

The image makes the backups with pgBackRest. It restores them only [with your approval](restore.md).

**Tested on Magic Containers with Bunny Storage:** backups, and writes while the container could not reach the storage. See the [test evidence](release-gates.md#evidence-ledger). All other tests use a local S3 stand-in, also the ones for a full volume and for the deletion.

## Is my data safe now?

```sh
docker exec db magic-postgres status
```

Read the line `Protection`:

| Text | Meaning |
|---|---|
| `Protected` | The image has evidence for each part. Only a restore proves a backup. |
| `AT RISK` | There is a known problem. Read the other lines, and the log. |
| `not known` | A part of the evidence is missing, for example after a start. This is not a good state. |
| `Backups are off` | There is no protection. |

The status does not look at S3. The line `S3` shows the time of the last look.

### Make a backup now

```sh
docker exec db magic-postgres backup now
```

`MP706` means that the image accepted the request, and not that a backup exists. Run `status` until the line `Your request` says `done`.

A request uses the normal schedule, so two backups never run at the same time. After a backup, the next request must wait 10 minutes. After a failure, it must wait 1 minute. The status can stay `AT RISK` until a new backup is complete, so ask again.

### The same in the log

```sh
docker logs db 2>&1 | grep -F '[magic]'
```

**The newest line alone is not the answer.** For example, `MP308` can come after `MP314` while the gap is still open. Answer these questions in this order:

| Question | If yes |
|---|---|
| Is there an `MP314` without a later `MP315`? | There is a gap. **If you lose the volume now, you lose all changes since the start of the gap.** |
| Is there an `MP313` without a later `MP308`? | The image cannot prove that S3 has all changes. It makes a new full backup. |
| Is there an `MP311` without a later `MP312`? | Changes wait on the volume. If you lose the volume, you lose them. |
| Is there an `MP309` without a later `MP308` or `MP315`? | The image could not make or confirm a backup. Read the reason in the log. |
| Is there an `MP308`? | A backup is complete, and its files are in S3. |

`MP316` and `MP320` are about space and cost. They do not answer this question.

## S3 does not answer

The database continues to work, and the changes wait on the volume.

A full volume stops Postgres. So the image gives up changes before that, but only if all of this is true:

1. An upload of the oldest change failed, or took too long.
2. The free space is under the limit. The limit is a tenth of the volume, but 256 MB or more, and 4 GB or less. For a volume under 1 GB, it is a quarter.
3. The changes that wait use a quarter of the limit or more. If other data fills the volume, the image keeps the changes.

Then it does this:

1. It writes the gap to its record on the volume. 1 MB of reserved space makes this possible on a full volume. **If it cannot write the record, it keeps all changes**, and Postgres can stop.
2. It gives up all changes that wait. After the first missing change, no restore can use the others.
3. It asks Postgres for a checkpoint, which makes space.

The log shows `MP314`, also after each restart. The backups from before the gap stay.

**When S3 returns**, the image makes a new full backup. It looks at S3 each minute, and starts earlier if a change arrives. Then the backup tool downloads this backup, and checks each file. Only after that, the log shows `MP315`.

You can never restore to a moment inside the gap.

### When the gap begins and ends

- **`since` is a limit, and not the time of a commit.** It is when Postgres completed the last change file before the gap. The missing changes come after about this time.
- `since` is `unknown` if the image has no proof. For example, no file arrived before, or an earlier file is gone in S3.
- `found` is when the image found the gap. This can be hours after `since`.
- **Many outages make one range.** It begins at the first open gap, also after a restart. S3 can have files between two gaps, but no restore can use them.
- The range ends at the end of the checked full backup. `MP315` shows this moment as `until`.
- If a new gap begins during the check, all gaps stay open. The image then makes one more full backup.

**S3 must answer when the container starts.** Do not restart the container during an outage. If you do, the database waits for S3.

## Old backups

**This version does not delete old backups.** `BACKUP_DAYS` has no effect.

- **The storage grows without a limit**, and its cost too. Each week adds a full backup, and all changes of the week.
- `MP320` shows the number of backups and their size. It comes after each start, and after each full backup.
- **Do not delete single files, and do not run `pgbackrest expire`.** You can lose the last good backup.
- **The image does not download old backups to check them.** It looks for their files and sizes in S3. Only the new full backup after a gap gets a check of its content.

### When the deletion comes

The code exists, and passed tests with the local S3 stand-in. No setting turns it on. It needs its own release gate, separate from the backups:

1. A person approves a test with a real Bunny Storage sandbox, and its cost. The deletion first downloads all backups, about one time each week.
2. The test deletes old backups there. All kept backups stay, and a restore works from the oldest and the newest moment.
3. An interrupted deletion there loses no kept backup.

4. **Only one container deletes.** No test has two containers that use the same place in S3. Nothing in S3 stops the second one.
5. **More than one timeline.** The code deletes nothing if the backups have more than one timeline. No test shows which change files the backup tool deletes there.
6. **A restart after a deletion.** If the image cannot read S3 after a deletion, it checks the result later. A restart forgets this check.

Above 100 GB of backups, the code does not check, and so it does not delete. The storage then still grows.

## The place in S3 is not clear (MP307)

The place has files, but no complete backup. This can happen when the first start of the backups was interrupted. The image cannot prove who owns these files. It never repairs or deletes them.

1. Do not delete anything yet.
2. **You have the volume with the data:** set `BACKUP_NAME` to a new name, and deploy again. The first full backup starts immediately. Wait for `MP308`.
3. **The volume is empty, and you expected data:** attach the volume with the data. Do not continue with a new name.
4. **The database is new, and there is no data to lose:** set `BACKUP_NAME` to a new name.
5. Look at the files in the old place later. Delete them only if you know what they are.

## Events for programs

Each message about the backups of a running database is also one line of JSON:

```
[magic] {"time":"2026-12-24T17:30:00Z","event":"changes_dropped","code":"MP314","level":"WARNING","message":"...","facts":{"found":"2026-12-24T17:29:58Z","from":"000000010000000000000023","since":"2026-12-24T14:02:11Z","to":"00000001000000000000009C"}}
```

| Event | Code | Facts |
|---|---|---|
| `backup_done` | `MP308` | `backup`, `type` |
| `backup_failed` | `MP309` | `reason`, `next`. One of them can be absent. |
| `changes_wait` | `MP311` | `files`, `bytes`, `oldest` |
| `changes_arrive` | `MP312` | |
| `changes_missing` | `MP313` | |
| `changes_dropped` | `MP314` | `from`, `to`, `since`, `found`. `to` is the last missing file until now. |
| `gap_closed` | `MP315` | `backup`, `from`, `to`, `since`, `until`. `to` is the last file of the backup. |
| `volume_almost_full` | `MP316` | `free`, `total`, `waiting` |
| `deletion_off` | `MP320` | `backups`, `bytes`, `oldest` |

A [webhook](webhook.md) can receive the events. Other messages are events too, without facts: see [the list](webhook.md#events).
