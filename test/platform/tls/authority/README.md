# A test authority on Magic Containers

`authority` is Pebble, the test authority of Let's Encrypt, as a program for an app. Its certificates live some minutes, so a test can see a renewal. It checks port 80 of the public address, and no option skips this.

The case [`renewal`](../README.md#renewal) of the live tests uses it. The program also receives the webhook of the database.

**State:** the tool started this app on Magic Containers in DE, read the directory, closed and opened it, and removed the app. The complete case passed on Magic Containers with the image `19.0-v3.rc1`. The facts below are from runs by hand with an earlier candidate.

## Facts

| Question | Answer |
|---|---|
| The way to the authority | **An Anycast endpoint.** The private address of an instance (`BUNNYNET_MC_PODIP`) works only if both instances are on the same computer. From another one in DE: `No route to host`. From UK: no answer. |
| Trust | The certificates of `-trust` go to a folder on the volume, and `SSL_CERT_DIR` names it. The image reads the folder at its start. |
| The check | The app of the authority reaches port 80 of the Anycast address of the database. With `ACME_LISTEN` on port 8080, it refuses: `it cannot connect to port 80 of the app`. |
| The first request | **It failed after 3 of 17 new starts:** the address did not lead to the new container yet, 3 to 5 seconds after the start of the database. That candidate then waits 15 minutes or more. The current source waits 90 seconds after this first failure. A test must expect both cases. |
| A look from outside | Not reliable. In 2 runs, the test computer got no answer from the public address of the authority for minutes. In the same minute, the app of the database reached it. So the case also looks from the app of the database. |
| Time of the renewal | After half of the life, plus up to a tenth of the rest. With 5 minutes: after 151 seconds, two times. With 3 minutes: after 91 to 97 seconds, in each complete run. |
| Not explained | In one run, the authority gave a certificate, but no client saw it and no renewal followed. It did not happen again in 6 complete runs. The case `renewal` shows the reasons from the log of the image after such a failure. |
| Shortest life | The image has no lower limit. 10 and 4 seconds worked. From the code: if less than half of the life is left when the certificate arrives, the image refuses it, and waits 34 hours. Use 3 minutes or more. |

## Rules

- **The trust must be on the volume before the first request.** After a failure, the image waits 15 minutes or more, also after a restart.
- **The pause is for one setup.** A different `ACME_DIRECTORY` has no pause. So an image that asks at its first start can get a directory that does not answer first, and the real one after the trust. This worked with a closed port of the authority.
- **Do not start the authority again during a test.** Each start has new certificates, and the running image does not trust them. To make it unreachable, send `SIGUSR1`: this closes only the directory. `SIGUSR2` opens it again with the same certificates.
- Pebble keeps a valid check in 1 of 100 renewals. Then its log has no `Attempting to validate` for this order.
- **The endpoint of the authority is public, so `-only` is necessary.** The program connects only to port 80 of this one address, and refuses each other challenge. Without this limit, anybody could make it ask private services. The address must belong to the database of the test, because Pebble follows a redirect from there.
- **The port of the webhook is public too.** It accepts only an event with a code, and only on a random path. So no stranger can send an event. The program makes the path and writes it to the file `-path`, so no command shows it. `-events` gets the event, the code, and the time.

## Test

```sh
go test ./test/platform/tls/authority    # 1 second, no Docker, no network
```

It gets a certificate with a life of 5 minutes, and none if port 80 gives a wrong answer. For a different address or a different port, the program connects to nobody. `TestAway` closes and opens the directory, and sends events.
