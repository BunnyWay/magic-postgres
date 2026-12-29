# Database firewall and allowed IP addresses

Use `ALLOWED_IPS` to restrict which IPv4 clients can connect to PostgreSQL.
Magic Postgres applies the list through PostgreSQL access rules. The setting controls database connections only.

## Who can connect

| Public Anycast port 5432 | `ALLOWED_IPS` | External clients | Containers in the same app |
|---|---|---|---|
| Present | Default | Any IPv4 address | Password and TLS |
| Present | Specific addresses or networks | Listed addresses only | Password and TLS |
| Absent | Default | No external connections | Password |
| Absent | Specific addresses or networks | Listed addresses through a reachable endpoint | Password and TLS |

Every external connection requires TLS and a database password.
The list does not filter connections through `localhost` inside the app.
The default is `0.0.0.0/0`. An empty value also selects the default.

## Restrict the access

1. Find the public IPv4 address of each client.
2. Set `ALLOWED_IPS` to one address, one CIDR range, or a comma-separated list. For example:

   ```sh
   bunny apps env set ALLOWED_IPS '203.0.113.7,198.51.100.0/24' --container db
   ```

   The app restarts. Save the same value in `bunny.jsonc` for future deployments.
   To use `ALLOWED_IPS_FILE` instead, update the file and restart the container.
   Setting both variables prevents startup.

3. Check the log for `MP605`. It reports the active access policy.
4. Connect with TLS and valid credentials from a listed address. Repeat from an unlisted address. PostgreSQL must refuse the second connection.

Use a strong password for each database user. The database administrator can read the S3 credentials.
See [TLS certificate verification](lets-encrypt-certificates.md#verify-the-server) for client settings.

## Clients without TLS

To restrict access to the app, remove public port 5432 and clear any custom list.
After restart, the default configuration accepts connections only through `localhost`.
If the database has TLS disabled, remove TLS requirements from local clients or set `sslmode=disable`.

## Limits

Without Anycast port 5432, an explicit `0.0.0.0/0` has the same effect as the default.
This also applies to a published Docker port or a different public port.
To permit all IPv4 addresses on such a port, set `0.0.0.0/1,128.0.0.0/1`.

[Magic Containers tests](test-results.md#access-from-outside) cover port 5432 with the default policy and a restricted list.
A [Docker test](test-results.md#platform-and-local-tests-by-feature) simulates port 6432. The platform tests did not cover that port.
