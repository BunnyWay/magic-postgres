# acmecert

Gets and renews the certificate of a public authority. `tlsconfig` checks, stores, and publishes it. `internal/supervisor/renewal.go` connects it with the database. No setting is necessary:

1. The platform sets `BUNNYNET_MC_PUBLIC_ENDPOINTS` when it creates the container. `internal/settings/acme.go` finds the Anycast address there. It skips the address of the computer, and IPv6. The platform does not tell where a port leads, so only an address with public port 5432 is for Postgres.
2. If the address has port 80, the image orders a certificate with the profile `shortlived` from Let's Encrypt. It accepts the terms for the customer. `TLS_DOMAIN` replaces the address, and `ACME_DIRECTORY` the authority.
3. Port 80 of the container is open only during an order.

With `TLS_AUTO_CERTIFICATE=off`, the supervisor skips this controller. PostgreSQL uses the supplied certificate or a self-signed one for TLS.
The stored certificate, account key and retry schedule stay on the volume.

With `TLS_CERTIFICATE`, without the variable, without public port 5432, without port 80, with a private domain, or without a volume, nobody asks an authority. Without port 80 or with a private domain, Postgres uses the self-signed certificate, also if the volume has one of the authority. Without public port 5432, the start is the same as without the variable: the self-signed certificate with a list in `ALLOWED_IPS`, and no TLS with its default.

**Tested on Magic Containers:** the first certificate for the address, from the production and the staging directory, and for a domain, only from staging. A renewal, and a failed one, passed only with a test authority. A renewal with Let's Encrypt has no proof. See [the results](../../docs/lets-encrypt-certificates.md).

| Part | Responsibility |
|---|---|
| `Endpoint` | The names that an authority can check, and the address to listen on. The zero value opens no port. |
| `Challenge` | The answers for HTTP-01. The port is open only during an order. |
| `Issuer` | The guard: names, time limit, and a first check of the answer. |
| `Controller` | The pace, the proof that Postgres uses the certificate, and the way back. |
| `Authority` | The seam for the ACME library. |
| `ACME` | Connects [acmez](https://github.com/mholt/acmez) to the seam. |
| `Account` | The account keys, on the volume and outside the database folder. |
| `Plan` | The time of the next request and the last failed checks, next to the account keys. |

## Rules

- Only the controller can cause a request. A different caller of `Refresh` gets `ReasonPace`.
- A failure of the authority never closes the access from outside. This package has no part in the access: `Outside` in `internal/settings` decides at the start if it is open.
- Before the first certificate, Postgres uses the self-signed one.
- After a failed renewal, Postgres keeps the old certificate, also after its end and after a restart. It does not go back to the self-signed one.
- A certificate for other names, or from an unknown authority, does not stay. After a start with such a file, the self-signed one is in use until the next certificate.
- The controller reports a new certificate only after Postgres shows it to a client.

| Event | Next request |
|---|---|
| Good certificate | At `RenewAt`, plus a random part: a tenth of the time that is left, 12 hours at most |
| First failure, because the authority cannot connect to port 80 | 90 seconds. The next failure counts as the second one: 30 minutes |
| Any other failure | 15 minutes, then double, up to 6 hours |
| Certificate that nobody can use | 34 hours |
| `Later` from the authority | Its time, up to 48 hours |

Each pause after a failure also gets a random part of up to a quarter. The `Plan` is on the volume before each request, so a crash or a restart does not make the pause shorter. If the volume does not accept it, nobody asks the authority.

Each name has its own plan for each authority, because Let's Encrypt counts in this way: 5 failed checks of a name in one hour. After 5 failures, the next request waits until the first of them is one hour old. A success does not remove them from the plan. A change of a setting never makes the pause of a name shorter.

## The ACME library

`acmez` does the protocol. The bridge adds these rules:

- `NewACME` needs the address of the authority. The default is in the settings.
- Each authority has its own account key. The key is on the volume before the authority gets it.
- An unsafe or damaged key file stops the requests. The image does not replace it.
- The only check is HTTP-01. A profile that the authority does not have is a failure.
- All requests go to the host of the directory, over HTTPS, without a redirect or a proxy.
- `Retry-After` becomes `Later`. The library alone drops it.
- An error never has a text of the authority or of the library.

## Tests

| Test | Authority | Proves |
|---|---|---|
| `TestPebble…` | Pebble, in the test process | A real order with HTTP-01 and a profile |
| `TestPebbleContainer` | The same, in a container without a network | The same for one and for two public IPv4 addresses. Needs Docker. |
| `TestRefusals`, `TestRetryAfter` | Pebble with changed answers | The rules above |
| All others | A fake in memory | The guard and the controller, with the clock of `testing/synctest` |

No test in this table connects to a different computer. In each container of the tests, the names of Let's Encrypt lead to `127.0.0.1`.
