# Public TLS and ALLOWED_IPS on Magic Containers

One disposable app gets a public Anycast address for a short time. The run proves who can connect, and removes everything.

- `tls/outside` tests `ALLOWED_IPS` on port 5432 with two computers. It also checks [certificate changes](#change-of-the-own-certificate).
  `19.0-v3.rc1` passed this test on Magic Containers. Each new image needs its own run.
- `tls/port-6432` checks the [default policy and a restricted list](#public-port-6432).
  `19.0-v2` and `19.0-v3.rc1` passed this test on Magic Containers. Each new image needs its own run.
- `tls acme` checks [automatic certificates](#automatic-certificate) and [port 80 with automatic certificates off](#web-server-on-port-80).
  The `production` case also checks [default access](#default-access) without `ALLOWED_IPS`.
  Stand-ins test all cases. Docker also tests `renewal` and `web`.
  All cases except `production-renewal` passed on Magic Containers with `19.0-v3.rc1`.
  Only `19.0-v1` has a passing result there for `production-renewal`.

## What it proves

For `tls/outside`, the app has its list from the first deployment.

| Step | Proof |
|---|---|
| Private app | Exact app, image, and volume. No endpoint. Postgres shows the certificate of the run. Its rules have only the instance and one address. |
| Files | Two good pairs and a wrong one are on the volume. Nothing uses them yet. |
| Open the port | Exactly one endpoint of the container `db`: Anycast, `ssl` null, only `5432→5432`, one public IPv4 address |
| First computer | Login with TLS, `verify-full`, the exact certificate, and the password. Same database as inside the app. The server sees exactly the address on the list. |
| Check of the server | The client refuses a different authority and a different name |
| No TLS | The server refuses before the password |
| Wrong password | The server refuses |
| Second computer | The exact server refuses its public address, with and without TLS |
| Certificate from files | The complete chain arrives outside. A client that knows only the root logs in with `verify-full`. |
| Change of both files | `MP608` with the new fingerprint. A new client gets the new certificate. Postgres did not stop. |
| Wrong pair | `MP607` with the reason. The certificate from before stays, and a client logs in. |
| End | No endpoint, no app, no volume. The public address does not show the server of the run. |

### Change of the own certificate

The last three steps use the same app. `certificate_change` in the result is `proven` only after all three.

- **The chain** has two certificates: the one of the server, and the one of an authority between it and the root. The run compares both fingerprints. The client knows only the root.
- **The settings:** the app starts with `TLS_CERTIFICATE` and `TLS_KEY`. One change of the settings replaces them with `TLS_CERTIFICATE_FILE` and `TLS_KEY_FILE`. This starts a new container. The later changes of the files do not.
- **Without a stop:** a connection from before the change still answers, also after the wrong pair. It and each new login show the same start time of Postgres.
- **The wrong pair** is a new certificate with the key of a different one.
- **The keys** are made in the container, and never leave it. The run reads only their public parts.

### Public port 6432

`tls/port-6432` uses one Anycast endpoint. It maps public port 6432 to container port 5432.

1. With `ALLOWED_IPS=0.0.0.0/0` (the default), PostgreSQL must listen only on `localhost`.
   The first computer checks for refusal with and without TLS. A timeout gives no proof.
2. The run sets `ALLOWED_IPS` to the first computer's address. It checks the same endpoint, volume and database.
   The first computer must log in with TLS and verify the certificate.
3. PostgreSQL must refuse the second computer before it asks for a password.

For a pass, `default_closed`, `listed_tls_login` and `denial_from_second_computer` must each show `proven`.

## Results

| Result | Code | Meaning |
|---|---|---|
| `pass` | 0 | All steps passed |
| `partial` | 3 | The second computer gave no proof. **ALLOWED_IPS is not proven.** |
| `fail` | 1 | A step or the cleanup failed |

`source_ip_preserved` is `not-claimed`, except after a `pass` on the platform. One client alone proves nothing: a proxy could show the same address for everybody.

## Form of the endpoint

`apps endpoints list` gives a list of objects with exactly these fields:

| Field | Accepted |
|---|---|
| `id` | A text that stays the same |
| `container` | `db` |
| `name` | Not empty |
| `type` | `anycast` |
| `host` | One public IPv4 address with the public port, for example `192.0.2.1:5432` |
| `ssl` | `null`, from `--no-ssl` |
| `ports` | `5432→5432` for `tls/outside`, `6432→5432` for `tls/port-6432` |

- Live runs passed with both mappings. The tool rejects an unexpected mapping and starts cleanup.
- **The host can be late.** While it is empty or has a different form, the run looks again, for 10 minutes at most. It never connects to such a value. An early preflight saw a text that was no address.
- If no address comes, the cleanup stays `incomplete`: nobody can test an unknown address.
- After the first address, a different host ends the run.
- The API field `publicIpAddresses` was always null, also while the address answered. Do not use it.
- `ssl: null` is no proof of raw TCP. The login is: the client sees the exact certificate of the run.
- `apps endpoints add` returns only `type`, `containerPort`, and `publicPort`. The ID comes from the list.

## Inputs

`plan` and `run` refuse without the first four:

1. **Help of the CLI 0.25.1** for `apps endpoints add` and `apps endpoints remove`, in two files. The run compares its options with them.
2. **Public IPv4 address of the first computer.** It must stay the same during the run, and no other person should share it.
3. **Result of a passed `persistence` run** with the same image, registry, and profile. See [reliability](../reliability/README.md).
4. **Your decision to open the port:** `"publish": "anycast"`.
5. **A second computer** with the program `witness` (`go build ./test/platform/tls/cmd/witness`), a different public IPv4 address, and a clock with an error below 5 minutes. Without it, set `witness_minutes` to 0. The result is then `partial`.

`region` is necessary, and is one of the [shared setting](../README.md#regions). The setting also has the region of the zone. A run that continues keeps its region.

Both computers need direct TCP access to the public port without a proxy. A blocked port gives `unreachable`, and that is no proof.

## Run

**These runs cost money and open public ports.** Use the [live test options](../README.md#live-tests-of-a-release).
Select `tls/outside` or `tls/port-6432` for one run. This command starts both.

```sh
/tmp/live run "${options[@]}" -only tls
```

[`start.sh`](../live/start.sh) does these steps:

1. It makes a disposable app without an endpoint, for the second computer. The live command selects its region: the next one of the [shared setting](../README.md#regions). This app builds the small program `witness` from the source. The source goes there in about 35 parts, because a command of `apps console` has 1024 bytes at most. The upload and the build take about a minute, before the port opens.
2. It writes the specification and starts `tls run`. For port 6432, the live list sets `MAGIC_POSTGRES_TLS_CASE=port-6432`.
3. It brings the request to the second computer, and the answer back, in about 10 seconds. Neither file has a readable password, a key, or the address of a client. Only for the [default access](#default-access), the request has the password, sealed for the second computer.
4. It removes the second computer, and proves this with the list and a 404. It deletes the specification, because this has the address of the first computer.

The result is `evidence/tls.json` in the folder of the run.

After a dead run, or an incomplete cleanup, use the same command again. It cleans up first. `ROOT/tls-outside/NUMBER/witness/name` or `ROOT/tls-port-6432/NUMBER/witness/name` has the name of the second computer.

**After SIGKILL the port stays open until you do this.** With the restricted list, only the first computer can connect with TLS and the password.

If the run never read the public address, the cleanup stays incomplete, also without an app. Then look at the endpoints in the dashboard.

## Automatic certificate

`tls acme -case NAME` deploys one disposable app with its Anycast endpoint, and removes both. Only `production` needs a second computer, and only `renewal` has a second app. Each case is one run of the list, with its own evidence. Only `production-renewal` is not in the list.

| Case | Settings for TLS | Proof |
|---|---|---|
| `staging` | `ACME_DIRECTORY`, and the staging roots | Before the certificate, a client logs in with the self-signed one. Then the one of the authority replaces it, and Postgres does not stop. A restart keeps it, and asks for nothing. |
| `domain` | The same, and `TLS_DOMAIN` | A client gets the certificate for the domain, and Postgres does not stop. |
| `production` | None, and no `ALLOWED_IPS` | The app of a customer gets a certificate from the production directory. The client uses the root certificates of its system. Then the [default access](#default-access). |
| `no-port-80` | None, and only port 5432 | Postgres uses the self-signed certificate. The log says how to add port 80. The volume shows no request to an authority. |
| `web` | `TLS_AUTO_CERTIFICATE=off` | See [Web server on port 80](#web-server-on-port-80) |
| `renewal` | `ACME_DIRECTORY` of a test authority, and `WEBHOOK_URL` | See [Renewal](#renewal) |
| `production-renewal` | None | See [Renewal with Let's Encrypt](#renewal-with-lets-encrypt) |

**Each case except `production` has a list with only this computer, from the first deploy on.** The image opens a public port 5432 to everybody without a list.

The first three cases also prove:

- **The time to the first certificate:** more than 15 minutes is a failure. It is `first_certificate_seconds` in the result. It counts from the settings, and in `production` from the start of the deploy.
- **The login:** `verify-full`, the exact certificate, and the password. The server sees exactly the address of this computer.
- **The check of the server:** the client refuses a different authority and a different name.
- **Port 80:** closed after the request, inside and outside. With staging, also before it.

```sh
/tmp/live run "${options[@]}" -only certificate
```

`production` starts only after `staging` passed. The tool itself refuses without this proof: `staging` in the specification is `evidence/acme.json` of a passed case `staging` with the same image, registry, and profile. One certificate for each image is sufficient, so a passed case does not run again.

The code is 0 for a pass, 3 if the second computer of `production` gave no proof, and 1 for a failure. The result is `evidence/acme.json`, and the public certificates are in `evidence/chain.pem`. `failed_requests` shows each reason of the image. After an interruption, the tool removes the endpoint and the app. After a dead run, use the same command again.

- **The image accepts the terms of Let's Encrypt.** `production` and `production-renewal` contact the production directory.
- **The start with staging:** `ACME_DIRECTORY` first leads to nobody. In this time, the run writes the staging roots to the volume, and a random answer proves the way from port 80 to this container. So `failed_requests` can have one reason from this time.
- **The roots:** the image checks a new certificate with the authorities of the system, and staging is not one of them. `SSL_CERT_DIR` adds the four staging roots. The [list of Let's Encrypt](https://letsencrypt.org/docs/staging-environment/) is the source of `staging/roots.pem`.
- **The domain** is from the public name service `sslip.io`: `192-0-2-1.sslip.io` leads to `192.0.2.1`. If this service has a problem, the case fails.
- **Without a stop:** the start time of Postgres is before the time of the certificate file. In `staging`, it is also the same as at the login with the self-signed certificate.
- **No request:** a request changes the time of the account folder. The run compares it after one minute, which is longer than the random delay of the image.
- **After a failure**, do not start a new run at once. Read the reason first. The production directory gives 5 certificates for one address in 7 days, and different apps can get the same address.

### Web server on port 80

`certificate/web` deploys NGINX and PostgreSQL in one app. One Anycast endpoint exposes ports 80 and 5432.
Only the test client appears in `ALLOWED_IPS`.

The test starts with a self-signed certificate. Then it sets `TLS_CERTIFICATE` and `TLS_KEY`.
For each certificate, it checks these conditions before and after one restart.

- PostgreSQL shows the expected certificate, accepts a TLS login and refuses plaintext.
- NGINX returns the app name for both `/` and the ACME challenge path for one minute.
- The log confirms `MP615` at each start. The log and volume show no automatic request or renewal.

The test checks each running instance. It cannot prove uninterrupted access during a restart.

### Default access

`production` has an Anycast endpoint with the ports 5432 and 80, and no `ALLOWED_IPS`. `default_access` in the result is `proven` only after all these steps:

| Step | Proof |
|---|---|
| Rules | Inside the app, Postgres has a rule for `0.0.0.0/0`, with TLS and the password. An image that is closed by default fails here with `THE IMAGE IS CLOSED BY DEFAULT`. |
| First computer | Login with TLS, `verify-full`, and the password |
| No TLS | The server refuses before the password |
| Wrong password | The server refuses |
| Second computer | It also logs in. The server sees a public address that is not the one of the first computer. |

- **This app is open to everybody.** It has a random password and only test data. The proof of the second computer is the last step, and the cleanup follows at once. The run waits 5 minutes at most for this computer.
- **The second computer gets the password** in its request, and sends it only to the server with the exact certificate. The request goes there in arguments of the CLI, which other programs of the first computer can read. So the password is sealed for a key that the second computer makes and keeps. `witness_key` in the specification is the public part: `./witness -key key` makes the key on the second computer, and shows this part. Without `witness_key`, the case starts only with `witness_minutes` 0, and the result is `partial`.
- **Different addresses:** the answer has a hash of the address that the server saw, and not the address.
- Without an answer of the second computer, the result is `partial`, and the run of the list fails.
- The restriction is the proof of `tls run`: there, the list refuses the second computer.

### Renewal

With Let's Encrypt, a renewal comes after about 80 hours, and no setting makes this shorter. So this case has a second app with a [test authority](authority/README.md). Its certificates live 5 minutes. The case takes about 30 minutes, or 50 after a failed first request.

| Step | Proof |
|---|---|
| Renewal | A client gets a new certificate. Postgres did not stop, and a connection from before continues. |
| Failed renewal | The directory of the authority closes. The event `certificate_failed` with `MP612` arrives at the webhook. |
| End of the certificate | Postgres shows the same certificate. A client that ignores only the end logs in, so `sslmode=require` works too. `verify-full` refuses. |
| Restart | The same |
| The authority comes back | The next request of the image gets a new certificate. After a failed renewal, the image waits 15 to 19 minutes. |

- **The database never asks a different authority.** `ACME_DIRECTORY` is in the first deploy, and leads to nobody until the test authority is ready.
- **The first request** can fail. The image then asks again after 2 minutes, or after 15 to 19 minutes. The case accepts both: its limit for the first certificate is 24 minutes, and not 15.
- **After a failure,** the tool saves three files before the cleanup: `evidence/plans.txt`, `evidence/image-log.json` with all lines of the image and of Postgres, and `evidence/authority-log.txt`. They have no key, no password, and no address of this computer.
- **Two apps, two ledgers:** `authority` in the result is the ledger of the second app. Its ports are 14000 and 14001. The cleanup removes both apps, and proves that nobody answers on these ports.

Only [`production-renewal`](#renewal-with-lets-encrypt) measures the time to renewal with Let's Encrypt.

### Renewal with Let's Encrypt

`production-renewal` starts as `production`, but with a list, and keeps the app until the image renews the certificate by itself. This takes about 4 days.

**It is not in the list of the live tests,** because the list repeats for each release. This run is necessary only for a release that changes the code for the certificate.

| Step | Proof |
|---|---|
| Before the wait | The same as `production`, without the default access |
| Wait | One look each 10 minutes, only with commands that read |
| New certificate | A client with `verify-full` and the root certificates of its system gets it. It has a different fingerprint and a later start. |
| Postgres | The same start time as before the wait. Port 80 is closed, inside and outside. |
| Login | `verify-full` and the password, with the same start time of Postgres |

Make the folder one time. Then use the same command for each start:

```sh
mkdir -p -m 700 FOLDER/runs
go build -o FOLDER/tls ./test/platform/tls/cmd/tls
test/platform/live/start.sh acme case=production-renewal folder=FOLDER bin=FOLDER \
  image=IMAGE registry=NUMBER public_registry=NUMBER profile=PROFILE usd=5 \
  canary=SUMMARY_OF_PERSISTENCE staging=RESULT_OF_STAGING cli="$(command -v bunny)" home="$HOME"
```

All paths are absolute. `FOLDER` is outside of each repository. `SUMMARY_OF_PERSISTENCE` is the file from [Inputs](#inputs), number 3. `RESULT_OF_STAGING` is `evidence/acme.json` of a passed case `staging` with the same image.

- **The expected time** is about 80 to 88 hours. The image adds a random delay to half the certificate lifetime. One test on Magic Containers with `19.0-v1` measures 79.8 hours from the first IPv4 certificate to renewal.
- **The limit** is about 148 hours after the first certificate. After a failed request, Let's Encrypt can ask for a pause, and the image accepts up to 60 hours with its random part. The certificate ends after 160 hours. A renewal after the limit is a failure. Give the command 152 hours.
- **A failed look is no failure.** The run logs it, and looks again after 10 minutes. This is also so after the renewal, where one try has about a minute. Only the limit or a wrong fact ends the run: a new start of Postgres, a different database, or no app in three looks.
- **If the tool stops,** also after Ctrl-C or SIGTERM, **the app stays, and its ports stay open.** The same command continues with the same app. A second process with the same folder refuses to start.
- **To end the run early,** stop the tool. Then remove the app, the volume, and the endpoint:

  ```sh
  FOLDER/tls cleanup -dir FOLDER/runs/RUN -cli "$(command -v bunny)" -home "$HOME"
  ```

- **The address of this computer must stay the same.** The list of the app has only this one, and a change of the list starts Postgres again. If the address changes, the log and `address_of_client_changed_at` show it. The looks continue, but the last login needs the old address.
- **The result** has `renewal`: the times of the first certificate and of the renewal, each failed request with its reason, and the number of failed looks. The certificates are in `evidence/chain-first.pem` and `evidence/chain.pem`.
- **After a failure,** the tool saves `evidence/plans.txt` and `evidence/image-log.json` before the cleanup. They have no public address except the one of the app.
- **If the tool stops during the first deploy,** there can be no app. The next start then fails, and cleans up.

## Rules

- The app of `tls/outside` starts private. The only command that opens its port has a fixed form, and starts one time. The other runs include the endpoint in the first deployment.
- The restricted list has exactly one address. Only `production` omits the list. A refused correct client ends the run.
- The client has no weaker mode. It sends the password only to a server with the exact certificate. Before the one of the authority, this is the self-signed one that the server shows.
- The certificates of `tls run` are from authorities that exist only in the run, for one name with `.test`.
- `permitted` in `driver.go` has every command. All others stop the run.
- The endpoint goes first, then the app and the volume. If the first part fails, the deletion of the app follows anyway.
- An app is gone only after the 404 of the API for its exact ID. A failed list proves nothing.
- Secrets are only in `private`, with mode 600, until the deployment ends. `production-renewal` keeps the password and the address of this computer there until its cleanup.
- `log_counts` has only numbers from the log, and they never decide. They mean something only if `state` is `counted`. The certificate tests check message codes separately.

## Facts of the platform

From earlier runs. The times are examples, and not limits.

| Question | Answer |
|---|---|
| Does a new endpoint start a new instance? | No. The instance was the same before and after. |
| Does a certificate with many lines arrive unchanged in a setting? | Yes, the certificate and its key. A chain is tested only from files, and not in `TLS_CERTIFICATE`. |
| Does the server see the real address of a client? | Yes, for IPv4 |
| How long does an address need to open? | It was in the list 2 seconds after the start of the command, and answered 1 second later. In a different run, the first login worked 20 seconds after the first look. **One time it did not answer in 10 minutes,** and the run failed. The same command then passed with a new app. |
| How long does it need to close? | 3 to 4 seconds after the start of the removal |
| Can one app have two Anycast endpoints? | No: `Only one Anycast endpoint is allowed per application.` One endpoint can have several ports, but only from `bunny.jsonc`. `apps endpoints add` knows one port. |
| Does the log have each line? | At a normal speed, yes: 2400 of 2400 in 48 seconds. From 2400 lines in one moment, 900 arrived. One answer has 1000 lines at most, and `offset` gives the next ones. |
| Does the address lead to a new instance at once? | No. After new settings, Postgres was ready more than 20 seconds before the address led to it. |

Three different apps got the same address, one after the other. So an address does not identify an app.

## What a pass does not prove

The `production-renewal` result applies only to `19.0-v1`. Neither `19.0-v2` nor `19.0-v3` has a result for this case.
The test checks port 80 after each request. It does not check the port immediately before either request.
Only the test authority covers failed renewal.

The tests do not cover a customer domain, CDN endpoints, other regions, load or attacks.

## Tests

```sh
go test -race -short ./test/platform/tls/...    # about 3 minutes, no Docker, no network
```

The stand-in for Postgres has real TLS and a real login, but its rules and its log are invented.
The stand-in for the list has the recorded form.
`TestPort6432` checks for an open default, a refusal of the listed client and access for an unlisted client.
`TestOwnFaults` breaks the change of the certificate, one fact at a time. The scripts for the files really run, with `bash` and `openssl` of this computer.
`TestACME` does each case, and breaks one fact at a time. For the default access, these are: closed by default, no TLS, a wrong password, and a refusal of the second computer. `TestDefaultPartial` breaks the proof of the second computer. `TestACMEStop` interrupts each case except `production-renewal`.
`TestLong…` interrupts that one, continues it, and ends it early. `TestLatestRenewal` compares its limit with the code of the image.
In both, the stand-in refuses an app with port 80 but without `ACME_DIRECTORY`, except for `production` and `production-renewal`. It also refuses an app without `ALLOWED_IPS`, except for `production`.
`TestCommonFaults` gives the [common faults](../base/README.md#test-account) of all tools to the run with an own certificate, and to each case. `TestKilled` ends a run directly before and after each command that changes something, and a new process cleans up. It does not have the cases `renewal` and `production-renewal`. `TestRenewalAfterKill` ends `renewal` at two selected steps, and a new process cleans up. `TestLongContinues` ends `production-renewal` at selected steps, and a new process continues it. `TestOpenRuns` refuses a run next to three open ones.
`TestShared…`, `TestChangedLedger`, and `TestLostAnswers` break the facts that the [base](../base/README.md) checks, and look at the end of the tool.

`TestRealWeb` runs the web case with a local PostgreSQL image and the public NGINX image.
Both containers share one network address. The test checks that cleanup removes both containers.

```sh
TLS_REAL_IMAGE=IMAGE go test -run TestRealWeb -v ./test/platform/tls
```

`TestRealRenewal` does the case `renewal` with real containers of one computer: complete, with a failed first request, and without a renewal. Only the CLI is a stand-in. It takes about 45 minutes, so it runs only with this variable:

```sh
TLS_REAL_IMAGE=IMAGE go test -run TestRealRenewal -timeout 80m -v ./test/platform/tls
```
The test `old simulated form` keeps the form from before the preflight, and the run refuses it.
