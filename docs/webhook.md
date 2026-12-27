# Webhook

The image sends its alerts to your address. On Magic Containers, `webhook_test` and 20 of the 22 [events](#events) below arrived at a public address. The test did not compare the `facts` in the calls. **`backups_kept` and `deletion_wrong` passed only local tests.**

## Set it up

1. Set `WEBHOOK_URL`, or `WEBHOOK_URL_FILE` for a file. For an existing app, [send the change with a file](magic-containers.md#a-secret). `bunny apps deploy` ignores it.
2. Send a test call:

   ```sh
   bunny apps console --container db -- magic-postgres test webhook
   ```

   With local Docker, use `docker exec db magic-postgres test webhook`.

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
  "message": "Some changes wait too long for S3.",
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
| `start_refused` | Each `REFUSED` code | The database does not start. The existing data did not change. |
| `start_failed` | `MP211`, `MP214`, `MP310`, `MP602` | The database does not start. |
| `start_waits` | `MP305` | S3 does not answer, so the database does not start yet. |
| `database_ready` | `MP201` | The database runs. The webhook gets it only after `start_waits`. |
| `database_stopped` | `MP212` | Postgres stopped on its own. |
| `restore_started`, `restore_done`, `restore_stopped` | `MP406`, `MP407`, `MP412` | See [Restore](restore.md). |
| `restore_failed` | `MP408`, `MP409`, `MP415` | The restore gave no open database. |
| `backup_failed` | `MP309` | The image could not make or confirm a backup. |
| `backup_done` | `MP308` | The webhook gets it only after `backup_failed` or `changes_missing`. |
| `changes_wait`, `changes_arrive` | `MP311`, `MP312` | Changes wait too long for S3, or reach it again. |
| `changes_missing`, `changes_dropped`, `gap_closed` | `MP313`, `MP314`, `MP315` | See [Backups](backups.md#s3-does-not-answer). |
| `volume_almost_full` | `MP316` | The volume is almost full. |
| `backups_kept`, `deletion_wrong` | `MP318`, `MP319` | Old backups stay, or S3 is not as expected after a deletion. See [Old backups](backups.md#old-backups). |
| `certificate_failed` | `MP607`, `MP612` | Your new certificate is wrong, or the authority gave none. The old one stays in use. |
| `outside_closed` | `MP606` | There is no usable certificate, so nobody outside can connect. |
| `certificate_new` | `MP608` | The webhook gets it only after `certificate_failed` or `outside_closed`. |

The log has all events, also as JSON. See [the facts of each event](backups.md#events-for-programs).

## What you must know

- **No call is not a proof that all is good.** If the container or its network is away, nobody sends a call. Watch the database from outside too.
- **A failure that continues** comes again after 6 hours. A new reason comes immediately.
- **If your webhook does not answer**, the image tries again for about 13 minutes. Then the event is only in the log, with `MP703`.
- **A webhook never delays the database.** At a stop, Postgres stops first. Then the last events have 5 seconds.
- **The image forgets everything at a restart.** Each start that fails sends a new call.

The codes are in [The database does not start](messages.md#console-and-webhook).
