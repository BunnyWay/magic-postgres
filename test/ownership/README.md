# S3 checks for the owner record

This package checks how an S3 server handles conditional writes, fresh reads, and lists. The owner record of stage 5 needs these answers.

**State:** tested only with a local test double. Nobody ran it with Bunny S3. It has no command, reads no environment variable, and refuses each endpoint that is not `http://<loopback IP>:<port>`.

```sh
go test -race ./test/ownership/
```

## What a result means

`Observed()` is true if one run saw all behaviours below and removed its objects. That is **one observation**. It is not:

- **a guarantee of Bunny S3.** A race can stay hidden in each run.
- **a lock.** One failure proves that S3 is no lock. No number of good runs proves that it is one.
- **a fence.** An old owner can continue to write to its own volume. S3 cannot stop it.

## Checks

| Check | Passes if |
|---|---|
| `create` | A second `If-None-Match: *` gets 412, and the object stays the same |
| `create-race` | Exactly one of several parallel creates wins, in each round |
| `update` | The current ETag works. An old ETag gets 412, and the object stays the same. An update creates no object. |
| `update-race` | Exactly one of several parallel updates with the same ETag wins, in each round |
| `read` | A new client immediately reads each write and overwrite |
| `list` | New clients immediately list five objects once and in order, two for each page |

| Verdict | Meaning |
|---|---|
| `pass` | Seen in this run |
| `FAIL` | A definite wrong answer |
| `NOT SUPPORTED` | 501, or the code `NotImplemented` |
| `INCONCLUSIVE` | No proof, for example an unknown outcome, or a race without overlap |

Only `pass` is good. A missing check, or a cleanup that is not `clean`, also makes `Observed()` false.

**Unknown outcome:** a timeout, a cut answer, a 5xx, or an unexpected status is never a success and never a refusal. S3 can store the object now or later. The run does not repeat the request.

**Overlap:** the report shows how many requests were on their way together with the winner. The client measures this. It does not prove that the server handled them together.

## Expected result with Bunny S3

The repository already records two facts, in `test/s3` and in the plan:

- Several parallel creates all succeed. So we expect `create-race: FAIL`.
- The documentation lists `If-Match` only for reads. So we expect `NOT SUPPORTED` for both updates.

`TestRecordedBunnyBehaviour` has this case. If a live run differs, find the reason before you change the design.

## Limits

| Limit | Fixed maximum |
|---|---|
| Requests, with cleanup | 250 |
| Time for the checks, and again for the cleanup | 2 minutes |
| Parallel writers | 16 |
| Rounds of each race | 10 |
| Object size | 1024 bytes. The run writes 38. |
| List answer | 64 KiB |

Options can only be stricter. `Planned()` gives the most requests of a run. `Run` refuses a smaller limit before the first request. Eight writers and five rounds need at most 150.

## Cleanup

- The prefix has a random part. The run starts only if a list proves that the prefix is empty.
- It deletes only objects that it wrote, one by one. It counts other objects under the prefix, and never deletes them.
- The cleanup has its own requests and time. It also runs after a cancel.
- `UNCERTAIN`: a write with an unknown outcome can still arrive. Check the named objects again later.
- `INCOMPLETE`: objects are left, or the list did not work.
- A killed process does not clean up. `Options.Started` gives the prefix before the first write.

## Before a live run

This is separate work, with its own review. All of it is necessary:

1. **Approval.** A person approves the zone, the number of runs, and a cost limit. Get the current prices first. This package does not know them.
2. **Zone.** An empty test zone with its own key. Never a zone with customer data or backups.
3. **Command.** It is off by default, and needs an explicit flag. `go test ./...` must never start it.
4. **Endpoint.** Change the check in `NewClient` to a fixed list of approved endpoints, with verified HTTPS. Keep the refusal of redirects.
5. **Client.** This client uses the signer of `test/s3`. For a second opinion, implement `Store` with the official S3 library. This needs a change in `go.mod`. Turn off its repeats, and prove one request for each call. Fill `Sent` and `Answered`, or each race is inconclusive. `Store` does not pass through the check in `NewClient`, so the command must check the endpoint itself.
6. **Secrets.** Read the key from a file or the environment, and never from an argument. Print only `Report`. Never print an error of a client library.
7. **Stop.** SIGINT and SIGTERM cancel the context, so that the cleanup runs. Print the prefix first.
8. **Exit code.** Zero only if `Observed()` is true.
9. **After the run.** List the prefix again later, and after each `UNCERTAIN`.

One run from one computer says nothing about other regions. The image needs the answers from Magic Containers, in several regions, with many rounds over several days.

`test/s3` has its own live tests, which start if `BUNNY_S3_ENDPOINT` is set. They do not have the limits of this package.

## Rules for the owner record

These rules apply with each result:

- **No lock.** Without `create-race` and `update-race`, S3 cannot select an owner in one step. The plan uses claim, wait, and read again. Keep it.
- **Missing or strange answers refuse.** An instance without proof of its claim does not start.
- **Unknown is not mine.** After a timeout, read the claim again. The own claim in S3 proves the write. An absent or other claim does not prove that the write is gone.
- **Each write is unique.** An ETag can be a hash of the content. The same content then gives the same ETag, and hides a change. Put a new random value and a higher number into each claim.
- **Late writes.** A write can arrive after its timeout. The wait must be longer than the longest delay that we accept.
- **Time.** Measure silence with the local monotonic clock, and never with times from S3 or from another computer.
