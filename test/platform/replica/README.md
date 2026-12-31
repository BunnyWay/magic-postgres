# Test a read-only replica on Magic Containers

Use this tool to check replication between two apps with separate volumes.
No live result exists yet.

## Local checks

Run these commands from the repository root.
The first command uses the [test account](../base/README.md#test-account) in memory.
It checks both commands, the common faults and cleanup after an interruption.

```sh
go test -short ./test/platform/replica/...
```

The Docker test builds the image and runs both commands with a primary and a replica.
It uses a local network and an S3 stand-in.
It checks the SQL, logs, status, TLS and address rules.
It cannot prove routing or copy time on Magic Containers.

```sh
go test -run '^TestRealImage$' ./test/platform/replica
```

## Live checks

**Both runs cost money and open public port 5432 on each app.**
Use the [live list](../README.md#live-tests-of-a-release) with a pinned image and a private root folder.
Select one run with `-only replica/setup` or `-only replica/address`.

- **Setup.** The primary uses Bunny Storage. The tool sends `REPLICA_PASSWORD` with `apps env push` from a private file.
  The replica needs the password at its first start. Its deployment reads the same secret from `.env`.
  The tool waits for the copy and the ready message, then checks both status reports.
  A reader without administrator rights checks new orders over TLS.
  For a database below 100 MB, the first query must succeed within 300 seconds of deployment.
  The primary must complete a new backup with `MP308` on the same streaming connection.
- **Address.** The tool tests one replica at a time, first in the primary region, then in the next region.
  It needs two regions in the [setting](../README.md#regions).
  After `MP513`, a TLS connection from the replica without a password gives the PostgreSQL address refusal.
  This refusal shows the actual source address, which can differ from the public node address.
  The tool adds only this address to `ALLOWED_IPS` on the primary.
  The same replica must copy and receive new orders.
  PostgreSQL must refuse a replication login with the correct password from the computer that runs the test.

The primary folder contains `evidence/replica.json`. It records the case, image with digest, regions, checks and cleanup.
Each app has its own ledger. The tool checks removal of each app, volume and storage zone, also after failure.
After an interruption, repeat the live command. The list calls `replica cleanup` before a new attempt.

[commands.go](commands.go) has the table of operator commands.
A later change compares this table with the replica guide.
A separate change adds the `faults` run.
