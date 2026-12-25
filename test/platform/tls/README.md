# Public TLS and ALLOWED_IPS on Magic Containers

One disposable app gets a public Anycast address for a short time. The run proves who can connect, and removes everything.

**State: tested only with stand-ins on a local computer.** Nobody ran it with bunny.net or with the real image.

**Blocked:** see [Missing inputs](#missing-inputs).

## What it proves

| Step | Proof |
|---|---|
| Private app | Exact app, image, and volume. No endpoint. Postgres shows the certificate of the run. Its rules have only the pod and one address. |
| Open the port | Exactly one endpoint: Anycast, port 5432, one public IPv4 address |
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

## Missing inputs

`plan` and `run` refuse without the first five:

1. **Help of the CLI 0.22.0** for `apps endpoints add` and `apps endpoints remove`, in two files, from `--help`. The run compares its options with them.
2. **Form of an Anycast endpoint** in the answer of `apps endpoints list`. Nobody recorded it. Write the places as JSON Pointers into `form`.
3. **Public IPv4 address of the first computer.** It must stay the same during the run, and no other person should share it. The tool does not look for it.
4. **Result of a passed `persistence` run** with the same image, registry, and profile. See [reliability](../reliability/README.md).
5. **Your decision to open the port:** `"publish": "anycast"`.
6. **A second computer** with a different public IPv4 address. Without it, set `witness_minutes` to 0. The result is then `partial`.

## Run

Save this file outside of the repository. The values in `form` are only an example:

```json
{
  "profile": "default", "registry": "1249", "minutes": 45, "allowance_usd": 2, "outside_usd": 60,
  "image": "ghcr.io/bunnyway/magic-postgres-candidate:TAG@sha256:DIGEST",
  "canary": "/ROOT/RUN/evidence/summary.json",
  "allow": "ADDRESS_OF_THIS_COMPUTER",
  "publish": "anycast",
  "witness_minutes": 20,
  "help": {"add": "/PATH/add.txt", "remove": "/PATH/remove.txt"},
  "form": {"id": "/PLACE", "type": "/PLACE", "anycast": "VALUE", "address": "/PLACE/0/PLACE",
           "ports": "/PLACE", "public": "/PLACE", "container": "/PLACE"}
}
```

- `public` and `container` start at one entry of `ports`. The others start at the endpoint.
- `outside_usd` is the sum for all runs outside of the root folder.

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
- Secrets are only in `private`, with mode 600, until the deployment ends.
- The result has only numbers from the log, and they never decide. They mean something only if `state` is `counted`.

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
