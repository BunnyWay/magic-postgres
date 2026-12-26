# Public TLS and ALLOWED_IPS on Magic Containers

One disposable app gets a public Anycast address for a short time. The run proves who can connect, and removes everything.

**State: complete runs passed on Magic Containers** (DE, CLI 0.22.0, December 25, 2026, second computer in UK): two for the old image `e8159a0`, and `1470dd59` for the candidate `sha256:f9a7b161…`. A new digest needs its own run.

## What it proves

| Step | Proof |
|---|---|
| Private app | Exact app, image, and volume. No endpoint. Postgres shows the certificate of the run. Its rules have only the pod and one address. |
| Open the port | Exactly one endpoint of the container `db`: Anycast, `ssl` null, only `5432→5432`, one public IPv4 address |
| First computer | Login with TLS, `verify-full`, the exact certificate, and the password. Same database as inside the app. The server sees exactly the address on the list. |
| Check of the server | The client refuses a different authority and a different name |
| No TLS | The server refuses before the password |
| Wrong password | The server refuses |
| Second computer | The exact server refuses its public address, with and without TLS |
| End | No endpoint, no app, no volume. The public address does not show the server of the run. |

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
| `ports` | The text `5432→5432` |

- All forms are recorded from the platform. The run refuses all else, then cleans up. One error names each unknown value.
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
5. **A second computer** with a different public IPv4 address, and a clock with an error below 5 minutes. Without it, set `witness_minutes` to 0. The result is then `partial`.

Both computers need a direct way out to TCP port 5432, without a proxy. A blocked port gives `unreachable`, and that is no proof.

## Run

The [command for all live tests](../README.md#live-tests-of-a-release) also does this test alone:

```sh
/tmp/live run "${options[@]}" -only tls
```

[`start.sh`](../live/start.sh) does these steps:

1. It makes a disposable app in UK without an endpoint, for the second computer. This app builds `tls` from the source, in more than 300 parts, because a command of `apps console` has 1024 bytes at most. This takes 5 to 10 minutes, before the port opens.
2. It writes the specification, and starts `tls run`. The port is open for about 30 seconds.
3. It brings the request to the second computer, and the answer back, in about 10 seconds. Neither file has a password, a key, or the address of a client.
4. It removes the second computer, and proves this with the list and a 404. It deletes the specification, because this has the address of the first computer.

The result is `evidence/tls.json` in the folder of the run.

After a dead run, or an incomplete cleanup, use the same command again. It cleans up first. `ROOT/tls-outside/NUMBER/witness/name` has the name of the second computer.

**After SIGKILL the port stays open until you do this.** It still needs the list, TLS, and the password.

If the run never read the public address, the cleanup stays incomplete, also without an app. Then look at the endpoints in the dashboard.

## Certificate of an authority

**State: complete runs passed on Magic Containers** (DE, CLI 0.22.0, December 25, 2026): `c0d9e540` for the candidate `sha256:f9a7b161…`, and `d6813aad` for the old image `e8159a0`. In both, the first request got the certificate, after 53 and 52 seconds. These images refused each client before the certificate. The run now wants the opposite, and uses the settings of a newer image, so it does not pass with them. A new digest needs its own run.

`tls acme` is a separate case. The image gets a certificate for the Anycast address from the **staging** directory of Let's Encrypt. One app gets the public ports 80 and 5432 for the time of the run.

**The image accepts the terms of Let's Encrypt for staging.** It never contacts the production directory: until the proof of port 80, `ACME_DIRECTORY` leads to nobody.

| Step | Proof |
|---|---|
| Deploy | Exact app, image, and volume. Port 80 is closed, because the image cannot reach an authority yet. |
| Port 80 | A random answer comes from this container. If not, the run stops before an order. Port 5432 does not answer. |
| Settings | The computer on the list looks all the time. The server asks it for the password with the self-signed certificate, and then with the one of the authority. |
| Login | `verify-full` with the staging roots, the exact certificate, and the password. The server sees exactly the address on the list. |
| Check of the server | The client refuses a different authority and a different name |
| Port 80 again | Closed, inside and outside |
| Restart | The same certificate. The folder of the account did not change for one minute, so there was no request. |
| End | The same as above: the endpoint goes first |

No second computer is necessary. The run needs 6 minutes, or 25 if the first request of the image fails.

```sh
/tmp/live run "${options[@]}" -only staging-certificate -accept-staging-terms
```

The code is 0 for a pass, and 1 for a failure. The result is `evidence/acme.json`, and the public certificates are in `evidence/chain.pem`. `failed_requests` shows each reason of the image.

- **The roots:** the image checks a new certificate with the authorities of the system, and staging is not one of them. The run writes the four staging roots to the volume, and `SSL_CERT_DIR` adds them. The [list of Let's Encrypt](https://letsencrypt.org/docs/staging-environment/) is the source of `staging/roots.pem`.
- **The profile:** only `shortlived` permits an IP address. The certificate is valid for 160 hours.
- **A renewal is not proven.** The image renews after half of the life, so after 80 hours. No setting makes this shorter.
- **After a failure**, do not start a new run at once. Read the reason first.

| Earlier run, old image | Result |
|---|---|
| `1d91d8b5` | The first request failed with `it cannot connect to port 80 of the app`: the address did not lead to the new pod yet. The second request, 17 minutes later, worked. The process was paused during the wait, so the run has no pass. In two later runs, the first request worked. |
| `48a2a90a` | All steps passed until the restart. Then the volume was not attached exactly one time for 10 minutes, and **nobody knows why**. Three later restarts worked in less than 40 seconds. The log of the run now shows the state of the volume. |

## Rules

- The app starts private, and `tls acme` starts it without `ALLOWED_IPS`. The only command that opens a port has a fixed form, and starts one time.
- The list has exactly one address, and never changes. A refused correct client ends the run.
- The client has no weaker mode. Without the exact certificate, it sends no password.
- The certificate is from an authority that exists only in the run, for one name with `.test`. Only `tls acme` contacts an authority.
- `permitted` in `driver.go` has every command. All others stop the run.
- The endpoint goes first, then the app and the volume. If the first part fails, the deletion of the app follows anyway.
- An app is gone only after the 404 of the API for its exact ID. A failed list proves nothing.
- Secrets are only in `private`, with mode 600, until the deployment ends.
- The result has only numbers from the log, and they never decide. They mean something only if `state` is `counted`.

## Facts of the platform

From the runs `ea555dac` and `7912b9e0` with the old image. The times are from `ea555dac`.

| Question | Answer |
|---|---|
| Does a new endpoint start a new pod? | No. The pod was the same before and after. |
| Does a certificate with many lines arrive unchanged? | Yes, the certificate and its key. A chain of several certificates is not tested. |
| Does the server see the real address of a client? | Yes, for IPv4 |
| How long does an address need to open? | It was in the list 2 seconds after the start of the command, and answered 1 second later. In the run `1470dd59`, the first login worked only at the third look, 20 seconds after the first one. |
| How long does it need to close? | 3 to 4 seconds after the start of the removal |
| Can one app have two Anycast endpoints? | No: `Only one Anycast endpoint is allowed per application.` One endpoint can have several ports, but only from `bunny.jsonc`. `apps endpoints add` knows one port. |
| Does the address lead to a new pod at once? | No. After new settings, Postgres was ready more than 20 seconds before the address led to it. |

Three different apps got the same address, one after the other. So an address does not identify an app.

## What a pass does not prove

A production authority, a renewal, a domain in DNS, CDN endpoints, other regions, load, and attacks.

## Tests

```sh
go test -race -short ./test/platform/tls/...    # 15 seconds, no Docker, no network
```

The stand-in for Postgres has real TLS and a real login, but its rules and its log are invented.
The stand-in for the list has the recorded form.
The test `old simulated form` keeps the form from before the preflight, and the run refuses it.
