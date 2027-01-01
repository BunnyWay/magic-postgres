# Test a read-only replica on Magic Containers

Use this tool to check replication between two apps with separate volumes.
See the [live results](../../../docs/test-results.md#tested-on-magic-containers).

## Local checks

Run these commands from the repository root.
The first command uses the [test account](../base/README.md#test-account) in memory.
It checks all commands, the common faults and cleanup after an interruption.

```sh
go test -short ./test/platform/replica/...
```

The Docker test builds the image and runs all commands with a primary and its replicas.
It uses a local network and an S3 stand-in.
It checks the SQL, logs, status, TLS, address rules and faults.
It cannot prove routing or copy time on Magic Containers.

```sh
go test -run '^TestRealImage$' ./test/platform/replica
```

## Live checks

**All runs cost money and open public port 5432 on each app.**
Use the [live list](../README.md#live-tests-of-a-release) with a pinned image and a private root folder.
Select one run with `-only replica/setup`, `-only replica/address` or `-only replica/faults`.

- **Setup.** The primary uses Bunny Storage. The tool sends `REPLICA_PASSWORD` with `apps env push` from a private file.
  The replica needs the password at its first start. Its deployment reads the same secret from `.env`.
  The tool waits for the copy and the ready message, then checks both status reports.
  The tool creates a reader without administrator rights in the test database, `postgres`.
  The reader command uses `sslmode=verify-ca` and `sslrootcert=$HOME/server.crt` from the guide.
  The tool replaces `$HOME/server.crt` with `/tmp/server.crt` in the client container.
  It reads the certificate with the console command of the guide, and mounts it there for read-only access.
  For a database below 100 MB, the first query must succeed within 300 seconds of deployment.
  The primary must complete a new backup with `MP308` on the same streaming connection.
- **Address.** The tool tests one replica at a time, first in the primary region, then in the next region.
  It needs two regions in the [setting](../README.md#regions).
  After `MP513`, a TLS connection from the replica without a password gives the PostgreSQL address refusal.
  This refusal shows the actual source address, which can differ from the public node address.
  The tool adds only this address to `ALLOWED_IPS` on the primary.
  The same replica must copy and receive new orders.
  PostgreSQL must refuse a replication login with the correct password from the computer that runs the test.
- **Faults.** One run does these steps in this order. All apps are in the primary region.

  | Step | Check |
  |---|---|
  | First copy | The replica streams over TLS and has each confirmed order. |
  | Disconnection shorter than the WAL limit | The tool removes the endpoint of the primary. Both status reports show no connection. The primary confirms new orders, and its lag grows. |
  | Catch-up | The tool adds the endpoint again. The replica continues with the same copy. |
  | Restart of the replica | PostgreSQL has a new start time. The primary confirms orders after the restart command, and the replica receives them. The replica keeps its copy. |
  | Restart of the primary | PostgreSQL has a new start time. The replica keeps its copy. |
  | Replica behind the WAL limit | The tool waits until the primary ends the old sender. Then it writes WAL during the cut until `MP506`. The retained WAL stays within its limit, and the primary confirms new orders. The primary log has no `MP314` and no `MP507`. After the cut, the replica shows `MP527` and keeps its old rows. |
  | New copy | A third app with an empty volume becomes the replica. The old replica still asks for a new copy. |

  After each catch-up and the new copy, the replica must replay the current position of the primary.
  Then the tool compares the orders with its own list, and all rows of its tables with the primary.
  Each step records the free space of the primary. More than 75 percent of used space fails the run.
  The run does not test writes during a restart, because the restart can be complete before the first order.
  It does not test the WAL limit while the old sender is still active after a silent cut.
  The cut depends on the platform: the endpoint must get the same address again. A different address fails the run.

The primary folder contains `evidence/replica.json`. It records the case, image with digest, regions, checks and cleanup.
Each app has its own ledger. The tool checks removal of each app, volume and storage zone, also after failure.
After an interruption, repeat the live command. The list calls `replica cleanup` before a new attempt.

## Commands from the guide

Before the first CLI call, `setup` and `address` read the [replica guide](../../../docs/read-only-replica.md) from the checkout.
They compare its commands with [the command table](commands.go) in order.
They also compare `bunny.jsonc` with the deployment settings.
A difference stops the run before it creates any resource.
The field `text_sha256` identifies the guide in the evidence.

The tool uses private folders, generated names, the selected regions and the image digest from the live list.
It supplies the public registry and replaces the example addresses with the addresses of the run.
The reader gets access to the orders of the test.
The tool also checks the app, volume and endpoint after each change.
