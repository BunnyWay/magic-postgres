# Webhook alerts

Configure an HTTPS endpoint to receive backup, recovery, and TLS certificate events.
[Magic Containers tests](test-results.md#platform-and-local-tests-by-feature) verified delivery of all 23 events of `19.0-v3.rc1`, including `backups_kept` and `deletion_wrong`.
Only local Docker tests cover the events of a [read-only replica](read-only-replica.md), for example those that start with `replica_`.

## Set it up

1. Set `WEBHOOK_URL`, or `WEBHOOK_URL_FILE` for a file. For an existing app, [send the change with a file](magic-containers.md#a-secret). `bunny apps deploy` ignores it.
2. Send a test call:

   ```sh
   bunny apps console --container db -- magic-postgres test webhook
   ```

   With local Docker, use `docker exec db magic-postgres test webhook`. `db` is the name of your container.

3. `MP709` shows that the webhook accepted the call. Look for the event `webhook_test` there.

The address is a secret, so it is never in the log. It must follow these rules:

- It starts with `https://`, and the certificate is valid.
- It is on the public internet. A private address does not work, for example a container in the same app. No setting changes this.
- It has no user or password before the host name. A token in the path or after `?` is good.
- It answers with a status from 200 to 299. The image does not follow a redirect.

A wrong address stops the start with `MP101`. If the name leads to a private address, only the calls fail.

## The call

Each call is a `POST` with JSON:

```json
{
  "id": "5YJQ3K7N2VZ6XH4M8TBCWRDFGA",
  "time": "2025-01-31T17:30:00Z",
  "event": "changes_wait",
  "code": "MP311",
  "level": "WARNING",
  "message": "Some WAL segments wait too long for their upload to S3.",
  "facts": {"files": "12", "bytes": "12582912", "oldest": "2025-01-31T17:28:41Z"}
}
```

- The same call can arrive two times. It then has the same `id`.
- `facts` can be absent. New events and new facts can come later, so ignore what you do not know.
- The body has no password, key, or address. If the image is not sure about a reason, it writes `The reason is only in the log.`

**Your chat can need a different format.** Many chat tools accept only their own JSON. You then need a small service between them.

## Events

| Event | Code | Meaning |
|---|---|---|
| `start_refused` | Each `REFUSED` code, including `MP501`, `MP502`, `MP508` to `MP511`, `MP514`, `MP525`, and `MP531` | The database does not start. The existing data did not change. |
| `start_failed` | `MP211`, `MP214`, `MP310`, `MP518`, `MP521`, `MP529`, `MP530`, `MP602` | The database does not start. |
| `start_waits` | `MP305`, `MP513` | S3 does not answer, or a replica has no connection to its primary. The database does not start yet. |
| `database_ready` | `MP201`, `MP520` | The database or the read-only replica runs. The webhook gets it only after `start_waits`. |
| `database_stopped` | `MP212` | Postgres stopped unexpectedly. |
| `restore_started`, `restore_done`, `restore_stopped` | `MP406`, `MP407`, `MP412` | See [Restore](restore.md). |
| `restore_failed` | `MP408`, `MP409`, `MP415` | The restore gave no open database. |
| `backup_failed` | `MP309` | See [the message](log-codes.md#backups-and-restore). |
| `backup_done` | `MP308` | The webhook gets it only after `backup_failed` or `changes_missing`. |
| `changes_wait`, `changes_arrive` | `MP311`, `MP312` | WAL segments wait for their upload to S3 for more than 1 minute, or reach S3 again. |
| `changes_missing`, `changes_dropped`, `gap_closed` | `MP313`, `MP314`, `MP315` | `MP313`: the image cannot prove that S3 has all WAL segments. `MP314`: the image dropped WAL segments without an upload. `MP315`: a checked full backup closes the gap. See [Backups](backups.md#s3-does-not-answer). |
| `replica_wal_limit` | `MP506` | The replication slot loses WAL at the limit. The replica needs a new copy. |
| `replica_low_space` | `MP507` | The primary drops the replication slot to free space. The replica needs a new copy. |
| `replica_stopped` | `MP522` | The image cannot confirm standby mode and stops PostgreSQL on the replica. You lose any rows that clients write after promotion. Create a new replica app with an empty volume. |
| `replica_disconnected` | `MP524`, `MP526` | The replica starts without its primary, or has no connection for more than 1 minute. It gives old data. |
| `replica_outdated` | `MP527` | The replica cannot continue from the primary. It needs a new copy. |
| `replica_setting` | `MP528` | A PostgreSQL setting of the replica is smaller than on the primary. The replica applies no more changes. |
| `volume_almost_full` | `MP316` | The volume is almost full. |
| `backups_kept`, `deletion_wrong` | `MP318`, `MP319` | Old backups stay, or S3 is not as expected after a deletion. See [Old backups](backups.md#old-backups). |
| `certificate_failed` | `MP607`, `MP612` | Your new certificate is wrong, or the image could not get and load an automatic one. The old one stays in use. |
| `outside_closed` | `MP606` | There is no usable certificate, so nobody outside can connect. |
| `certificate_new` | `MP608` | The webhook gets it only after `certificate_failed` or `outside_closed`. |

### Events in the log

The log has all events too. Each message about the backups of a running database is also one line of JSON:

```
[magic] {"time":"2025-01-31T17:30:00Z","event":"changes_dropped","code":"MP314","level":"WARNING","message":"...","facts":{"found":"2025-01-31T17:29:58Z","from":"000000010000000000000023","since":"2025-01-31T14:02:11Z","to":"00000001000000000000009C"}}
```

| Event | Facts |
|---|---|
| `backup_done` | `backup`, `type` |
| `backup_failed` | `reason`, `next`. One of them can be absent. |
| `changes_wait` | `files`, `bytes`, `oldest` |
| `changes_arrive` | None |
| `changes_missing` | None |
| `changes_dropped` | `from`, `to`, `since`, `found`. `to` is the last missing WAL segment until now. |
| `gap_closed` | `backup`, `from`, `to`, `since`, `until`. `to` is the last WAL segment of the backup. |
| `volume_almost_full` | `free`, `total`, `waiting` |
| `backups_deleted`, only in the log, with `MP317` | `backups`, `base`. `base` is the oldest full backup that stays. |
| `backups_kept` | `reason` |
| `deletion_wrong` | `reason` |

Other messages are events too, without facts.

## What you must know

- **No call is not a proof that the database works.** If the container or its network fails, nobody sends a call. Monitor the database from outside too.
- **A failure that continues** comes again after 6 hours. A new reason comes immediately.
- **If your webhook does not answer**, the image tries again for about 13 minutes. Then the event is only in the log, with `MP703`.
- **A webhook never delays the database.** At a stop, Postgres stops first. Then the last events have 5 seconds.
- **The image forgets everything at a restart.** Each start that fails sends a new call.

See [console and webhook log codes](log-codes.md#console-and-webhook).
