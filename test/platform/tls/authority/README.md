# A test authority on Magic Containers

`authority` is Pebble, the test authority of Let's Encrypt, as a program for an app. Its certificates live some minutes, so a test can see a renewal. It checks port 80 of the public address, and no option skips this.

**State: tested by hand on Magic Containers** in DE, with the CLI 0.25.1 and an earlier candidate that needs the `ACME_` settings below. The live list does not use it yet. An image that gets its certificate without these settings is not tested with it.

## Facts

| Question | Answer |
|---|---|
| The way to the authority | **An Anycast endpoint.** The private address of a pod (`BUNNYNET_MC_PODIP`) works only if both pods are on the same computer. From another one in DE: `No route to host`. From UK: no answer. |
| Trust | The certificates of `-trust` go to a folder on the volume, and `SSL_CERT_DIR` names it. The image reads the folder at its start. |
| The check | The app of the authority reaches port 80 of the Anycast address of the database. With `ACME_LISTEN` on port 8080, it refuses: `it cannot connect to port 80 of the app`. |
| The first request | **It failed after 3 of 17 new starts:** the address did not lead to the new container yet, 3 to 5 seconds after the start of the database. That candidate then waits 15 minutes or more. The current source waits 90 seconds after this first failure. A test must expect both cases. |
| A look from outside | Not reliable. In 2 runs, the test computer got no answer from the public address of the authority for minutes. In the same minute, the app of the database reached it. So `steps.sh` looks from the other app. |
| Renewal | After half of the life, plus up to a tenth of the rest. With 5 minutes: after 151 seconds, two times. With 3 minutes: after 91 to 97 seconds, in each complete run. |
| Not explained | In one run, the authority gave a certificate, but no client saw it and no renewal followed. `steps.sh` now shows the reasons from the log of the image after such a failure. It did not happen again in 6 complete runs. |
| Shortest life | The image has no lower limit. 10 and 4 seconds worked. From the code: if less than half of the life is left when the certificate arrives, the image refuses it, and waits 34 hours. Use 3 minutes or more. |

## Rules

- **The trust must be on the volume before the first request.** After a failure, the image waits 15 minutes or more, also after a restart.
- **The pause is for one setup.** A different `ACME_DIRECTORY` has no pause. So an image that asks at its first start can get a directory that does not answer first, and the real one after the trust. This worked with a closed port of the authority.
- **Do not start the authority again during a test.** Each start has new certificates, and the running image does not trust them. If this is necessary, use a different public port.
- Pebble keeps a valid check in 1 of 100 renewals. Then its log has no `Attempting to validate` for this order.
- **The endpoint of the authority is public, so `-only` is necessary.** The program connects only to port 80 of this one address, and refuses each other challenge. Without this limit, anybody could make it ask private services. The address must belong to the database of the test, because Pebble follows a redirect from there.

## Steps

[`steps.sh`](steps.sh) does one complete run: both apps, the trust, the first certificate, two renewals, and the cleanup. It needs `go`, `jq`, `curl`, and an empty folder outside of a repository.

```sh
export profile=PROFILE image=NAME:TAG@sha256:DIGEST registry=ID public_registry=ID   # the second ID is DockerHub Public
test/platform/tls/authority/steps.sh run /EMPTY/FOLDER        # about 10 minutes. It opens public ports.
test/platform/tls/authority/steps.sh cleanup /EMPTY/FOLDER    # after SIGKILL, or an incomplete cleanup
```

- **An image from Docker Hub does not work.** The cleanup accepts only the images that the live tests of `test/platform` use. The script asks it before the first deploy.
- **It stops at the first problem, and always cleans up.** Without the complete trust on the volume, it sets nothing, so there is no request.
- Each app has a ledger of [`tls`](../README.md) on the disk before its deploy, and `tls cleanup` removes it. So the cleanup also finds an app after a deploy without an answer. It proves the end of the endpoint, the app, and the volume. Then `steps.sh` looks three times at each port of the app: 14000, or 5432 and 80. A look from this computer is only an additional proof, because it can have no way to an address.
- The authority goes first, because a later app can get the address of the database.
- The password of the database is in the folder only during the deploy, with the mode 600.

## Test

```sh
go test ./test/platform/tls/authority    # 1 second, no Docker, no network
```

It gets a certificate with a life of 5 minutes, and none if port 80 gives a wrong answer. For a different address or a different port, the program connects to nobody.
