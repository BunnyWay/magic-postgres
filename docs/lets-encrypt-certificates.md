# Automatic TLS certificates from Let's Encrypt

By default, Magic Postgres requests a short-lived certificate for the public Anycast IPv4 address. A domain name is optional.
The image renews the certificate and loads it into PostgreSQL without a database restart.

## Endpoint and volume

- Publish ports 5432 and 80 on the same Anycast endpoint. Map them to container ports 5432 and 80 respectively.
- Add both ports before deployment. The [standalone template](magic-containers.md#open-the-database-standalone) includes both mappings.
- Mount a persistent volume at `/var/lib/postgresql`. It stores the certificate, ACME account key, and retry schedule.
- For a domain certificate, point its public DNS A record to the Anycast address and set `TLS_DOMAIN`.

The image identifies the database endpoint by public port 5432.
Let's Encrypt checks control of the address or domain through an HTTP-01 challenge on port 80.
The image listens on port 80 only during issuance or renewal.
All containers in the app share that port. If a web server occupies it, the challenge fails with `MP612`.
If your web server needs port 80, [turn off automatic certificates](#turn-off-automatic-certificates).

When the image registers its ACME account, it accepts the [Let's Encrypt terms](https://letsencrypt.org/repository/) without an email address.

## Turn off automatic certificates

**Check your clients first.** PostgreSQL stops serving the automatic certificate, even if the volume has one.
External connections still require TLS. The rules for `ALLOWED_IPS` stay the same.

- To keep `sslmode=verify-full`, [supply a certificate](#use-your-own-certificate) for the address or domain your clients use.
  Set `sslrootcert` to your authority's root certificate if the system does not trust it.
- Without a supplied certificate, PostgreSQL uses its self-signed certificate.
  It lacks the public address and domain, so `sslmode=verify-full` fails.
  After startup, [save this certificate](#save-the-self-signed-certificate) as `server.crt` on each client.
  Use `sslmode=verify-ca sslrootcert=server.crt` to trust that certificate without a hostname check.

Set `TLS_AUTO_CERTIFICATE=off` on the database container. At the next start, `MP615` confirms the change.
The image leaves port 80 free. It creates no account and sends no requests to the authority.
The image still checks `TLS_DOMAIN` and `ACME_DIRECTORY` for valid values, but ignores them for issuance.
The volume keeps the automatic certificate, account key and retry schedule.

To resume, free port 80 for the database and remove any supplied certificate and key.
Remove `TLS_AUTO_CERTIFICATE` and start the container again. The image reuses a matching stored certificate and resumes renewal.
Check `MP605` or `MP608` before you restore the [client settings](#verify-the-server).

In a [Magic Containers test](test-results.md#access-from-outside), NGINX kept port 80 through restarts.
PostgreSQL accepted TLS and refused plaintext with both self-signed and supplied certificates.

## Verify the server

Wait for `MP608` after the first issuance. On restart, `MP605` reports the certificate already on the volume.
Use the Anycast address as the client host, or the domain name if you set `TLS_DOMAIN`.
With psql 16 or later, use `sslmode=verify-full sslrootcert=system` to verify the identity against system roots.
See the [standalone connection example](magic-containers.md#open-the-database-standalone).

Before issuance, PostgreSQL serves a self-signed certificate. `sslmode=require` encrypts the connection without requiring server identity verification.
To trust that certificate explicitly, [save it](#save-the-self-signed-certificate) and use `sslmode=verify-ca sslrootcert=server.crt`.
Switch clients to the system roots when Let's Encrypt replaces it. [Client address restrictions](firewall-allowed-ips.md) apply throughout.

### Save the self-signed certificate

Wait for `MP201` in the log, or for `MP520` on a read-only replica. Then run this command in the folder of your app:

```sh
bunny apps console --container db -- openssl x509 -in /run/magic-postgres/tls/server.pem > server.crt
```

**Do not copy the certificate from the log.** The dashboard can show its lines in a wrong order, and the client then refuses the file.
The command prints only the certificate. The file in the container also has the private key, so do not copy that file.
If `server.crt` is empty, wait until the app runs, and then repeat the command.

## Renewal and failed requests

IP certificates last about six days. The image schedules renewal about halfway through the certificate lifetime.
Platform tests cover production IP issuance and staging domain issuance.
Only a test authority covers failed renewal and expiry.

In one Magic Containers test, `19.0-v1` automatically renews a Let's Encrypt certificate for a public IPv4 address.
The test measures 79.8 hours from the first certificate to renewal. PostgreSQL keeps the same start time.
Neither `19.0-v2` nor `19.0-v3` has a production renewal result.
See [certificate test results](test-results.md#access-from-outside).

| Condition | Server behavior | Client effect |
|---|---|---|
| First request pending | Serves the self-signed certificate | System trust rejects it |
| Issuance succeeds | Loads the new certificate | Full verification succeeds for its address or domain |
| Renewal fails | Keeps serving the last certificate, including after restart | Full verification fails after expiry |

A failed request logs `MP612` and can trigger a [webhook alert](webhook.md).
If routing to port 80 takes time, the image retries after about two minutes, then waits at least 30 minutes.
Other failures start with a 15-minute delay, increasing to six hours. Some authority or certificate errors require up to 60 hours.
Restarting preserves the retry schedule. Each address, domain, and authority has its own schedule.

If an issuance requirement is missing, `MP614` gives the reason.
Without port 80 or with a private domain, PostgreSQL uses its self-signed certificate at startup.
Correct the configuration to use the stored certificate again.
For volume or account directory errors, PostgreSQL keeps its last certificate or uses the self-signed one.
After an address change, restart with the new endpoint configuration to request its certificate.

The image stores ACME account keys in `.acme` beside the database directory. Backups and logs exclude the private keys.
The database administrator can read the server key. Mounting the volume directly at `PGDATA` disables automatic issuance.
In that configuration, each replacement container creates a new self-signed certificate when it needs TLS.

For staging, set `ACME_DIRECTORY` to `https://acme-staging-v02.api.letsencrypt.org/directory`.
Install the staging root certificates on the volume and set `SSL_CERT_DIR` to that directory.
Without those roots, the image rejects the staging certificate and waits at least 34 hours.

## Use your own certificate

Set `TLS_CERTIFICATE` to the PEM certificate followed by its issuer chain. Set `TLS_KEY` to the matching unencrypted private key.
For an existing app, [send secrets in a file](magic-containers.md#a-secret). You manage renewal for this certificate.

For file-based rotation, set `TLS_CERTIFICATE_FILE` and `TLS_KEY_FILE`. Replace both files.
The image checks them every ten seconds. `MP608` confirms that PostgreSQL served the replacement.
To check its fingerprint, replace `HOST` with the database address:

```sh
openssl s_client -starttls postgres -connect HOST:5432 </dev/null | openssl x509 -noout -fingerprint -sha256
```

If a replacement pair is invalid, `MP607` reports the error and the previous pair stays active.
With an unusable certificate at startup, `MP606` restricts PostgreSQL to local clients. Local TLS uses a self-signed certificate.
If the active certificate expires during operation, PostgreSQL refuses new external connections. Existing connections continue, and local clients still require TLS.
Valid replacement files reopen external access without a restart only if external access was open at startup.
