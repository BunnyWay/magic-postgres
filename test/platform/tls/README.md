# Public TLS and ALLOWED_IPS on Magic Containers

One disposable app gets a public Anycast address for a short time. The run proves who can connect, and removes everything.

**State: tested only with stand-ins on a local computer.** Nobody ran it with bunny.net or with the real image.
A separate preflight with the CLI 0.22.0 created and removed one Anycast endpoint on an unused port. It gave the form below, and tested no client.

**Blocked:** see [Missing inputs](#missing-inputs).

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

| Field | Accepted | Evidence for the form |
|---|---|---|
| `id` | A text that stays the same | Preflight |
| `container` | `db` | Preflight |
| `name` | Not empty | Preflight |
| `type` | `anycast` | **The case is not confirmed** |
| `host` | One plain public IPv4 address. Empty means: wait | **The form is not confirmed** |
| `ssl` | `null` | Preflight, with `--no-ssl` |
| `ports` | The text `5432→5432` | Source of the CLI, commit `a3eca21b8e5a`, `packages/cli/src/commands/apps/endpoints/list.ts` |

- The run refuses all else, then cleans up. One error names each unknown value.
- **Refused until somebody records it:** a type such as `Anycast`, and a host that is a name, has a port, or is IPv6.
- After a refused host, the cleanup stays `incomplete`: nobody can test an unknown address.
- `ssl: null` is no proof of raw TCP. The login is: the client sees the exact certificate of the run.
- `apps endpoints add` returns only `type`, `containerPort`, and `publicPort`. The ID comes from the list.

## Missing inputs

`plan` and `run` refuse without the first four:

1. **Help of the CLI 0.22.0** for `apps endpoints add` and `apps endpoints remove`, in two files, from `--help`. The run compares its options with them.
2. **Public IPv4 address of the first computer.** It must stay the same during the run, and no other person should share it. The tool does not look for it.
3. **Result of a passed `persistence` run** with the same image, registry, and profile. See [reliability](../reliability/README.md).
4. **Your decision to open the port:** `"publish": "anycast"`.

For the second computer:

5. **A different public IPv4 address.** Without it, set `witness_minutes` to 0. The result is then `partial`.
6. **The program `tls`**, built for its system.
7. **A way to copy two files** in both directions, inside `witness_minutes` (30 at most).
8. **A clock** with an error below 5 minutes.

Both computers need a direct way out to TCP port 5432, without a proxy. A blocked port gives `unreachable`, and that is no proof.

From the platform, one recorded answer with the exact `type` and the form of `host`.

## Run

Save this file outside of the repository:

```json
{
  "profile": "default", "registry": "1249", "minutes": 45, "allowance_usd": 2, "outside_usd": 60,
  "image": "ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST",
  "canary": "/ROOT/RUN/evidence/summary.json",
  "allow": "ADDRESS_OF_THIS_COMPUTER",
  "publish": "anycast",
  "witness_minutes": 20,
  "help": {"add": "/PATH/add.txt", "remove": "/PATH/remove.txt"}
}
```

`outside_usd` is the sum for all runs outside of the root folder.

```sh
go build -o "$up/tls" ./test/platform/tls/cmd/tls    # $up is the folder from the guide of reliability
"$up/tls" plan -spec FILE                            # starts nothing
"$up/tls" run -spec FILE -root "$up/runs" -cli "$(command -v bunny)" -home "$HOME"
```

The run then waits, and shows the paths of two files. On the second computer:

```sh
tls witness -request request.json -out answer.json
```

Copy `answer.json` back to the path from the log. Neither file has a password, a key, or the address of a client.

After a dead run, or an incomplete cleanup:

```sh
"$up/tls" cleanup -dir "$up/runs/RUN" -cli "$(command -v bunny)" -home "$HOME"
```

**After SIGKILL the port stays open until you do this.** It still needs the list, TLS, and the password.

If the run never read the public address, the cleanup stays incomplete, also without an app. Then look at the endpoints in the dashboard.

The result is `evidence/tls.json` in the folder of the run.

## Rules

- The app starts private. The only command that opens a port has a fixed form, and starts one time.
- The list has exactly one address, and never changes. A refused correct client ends the run.
- The client has no weaker mode. Without the exact certificate, it sends no password.
- The certificate is from an authority that exists only in the run, for one name with `.test`. The run never contacts an ACME authority.
- `permitted` in `driver.go` has every command. All others stop the run.
- The endpoint goes first, then the app and the volume. If the first part fails, the deletion of the app follows anyway.
- An app is gone only after the 404 of the API for its exact ID. A failed list proves nothing.
- Secrets are only in `private`, with mode 600, until the deployment ends.
- The result has only numbers from the log, and they never decide. They mean something only if `state` is `counted`.

## Live preflight: no public address returned

A disposable app in DE with canary `e8159a0` and Bunny CLI 0.22.0 created an `anycast` endpoint with `ssl: null` and `5432→15432`. The target port was not listening; PostgreSQL was never exposed. For app `fMY0fQBfiv7k1YB`, the official endpoint API returned the exact endpoint and TCP mapping but reported `publicIpAddresses: null` and a non-address `publicHost` throughout the bounded sample. The endpoint list was empty after removal; the app then returned 404 and its volume list was empty.

This confirms endpoint creation and cleanup, not external access. The runner requires a public address from the platform for the exact endpoint. Confirm with the Magic Containers team what triggers address assignment on this account before opening another endpoint. Do not relax the runner's address check to accept a placeholder.

## Unknown on the platform

1. If a new endpoint starts a new pod. The run accepts one.
2. If a certificate with many lines arrives unchanged. The private step finds this.
3. If the platform hides the address of a client. The run then fails, and says so.
4. How long an address needs to open and to close. The limits are 10 minutes.

## What a pass does not prove

ACME and public authorities, a domain in DNS, IPv6, CDN endpoints, other regions, load, and attacks.

## Tests

```sh
go test -race -short ./test/platform/tls/...    # 15 seconds, no Docker, no network
```

The stand-in for Postgres has real TLS and a real login, but its rules and its log are invented.
The stand-in for the list has the confirmed fields, but its `type` and `host` are assumptions.
The test `old simulated form` keeps the form from before the preflight, and the run refuses it.
