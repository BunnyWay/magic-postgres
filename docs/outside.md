# Connect from outside

By default, only containers in the same app can connect.

## Open the database

Set `ALLOWED_IPS` to the addresses of your clients, for example `203.0.113.7, 2001:db8::/32`. IPv4 and IPv6 are separate, so add both. `0.0.0.0/0, ::/0` is everybody.

Each connection then needs three things:

- an address on the list;
- TLS;
- the password.

| From the internet | Proof |
|---|---|
| **IPv4** | One run on Magic Containers with the private candidate image, an Anycast address, and an own certificate. The client on the list logged in with TLS and `sslmode=verify-full`. The server saw its real address. It refused the same client without TLS and with a wrong password, and refused a second address that was not on the list. |
| **IPv6** | **Not tested on Magic Containers.** The platform gave only an IPv4 address. The list and TLS passed local tests with IPv6. |

The run had one region (DE), no load, and no domain in DNS. The first login worked about 20 seconds after the platform gave the address.

**This changes your app too.** Its containers now also need TLS: add `sslmode=require` to the connection text. The list does not apply to them.

With the password of the administrator, a person controls the container and can read the S3 key. Keep the list short.

## Certificate

| Settings | Certificate |
|---|---|
| Only `ALLOWED_IPS` | Self-signed. The image creates it one time, and keeps it on the volume next to the database folder. |
| Also `TLS_CERTIFICATE` and `TLS_KEY` | Yours. Put the certificates of the authority after your own. The key must not have a passphrase. |

`MP605` in the log shows how your client checks the server. `sslmode=require` encrypts, but does not check it.

If the volume is directly at `PGDATA`, each new container creates a new self-signed certificate.

## Certificate from an authority

The image can get a certificate with ACME, and renew it without a stop of Postgres. This is off by default.

| State | What |
|---|---|
| **Proven** on Magic Containers, one run with the test directory ("staging") of Let's Encrypt | A certificate for the public IPv4 address. No access from outside before it. A login with `verify-full`. Port 80 is closed after the request. A restart keeps the certificate, without a new request. |
| **Not proven** with a real authority | The production directory, a renewal, a domain name, and IPv6 |

It needs `ALLOWED_IPS`, a volume at `/var/lib/postgresql`, and all of these:

| Setting | Your decision |
|---|---|
| `ACME_DIRECTORY` | Which authority gets the requests. There is no default. |
| `ACME_ACCEPT_TERMS=yes` | You read and accept its terms. |
| `ACME_LISTEN` | The address in the container for port 80 of the public address, for example `0.0.0.0:80`. The port is open only during a request. |
| `TLS_DOMAIN` or `ACME_PUBLIC_IPS` | The name in the certificate. The image never finds it on its own. |

`ACME_PROFILE` is optional. For an IP address, Let's Encrypt needs `shortlived`: the certificate is valid for about 6 days. The image sends no email address.

**One endpoint must have both ports.** An app can have only one Anycast endpoint, and `apps endpoints add` knows only one port. Put this into the container in `bunny.jsonc` before the first deploy:

```json
"endpoints": [{"type": "anycast", "name": "outside", "ssl": false,
  "ports": [{"public": 5432, "container": 5432}, {"public": 80, "container": 80}]}]
```

Then read the address with `bunny apps endpoints list`, and add the settings. Without them, nobody outside can connect.

- **The first certificate can be late.** In the test, it came 53 seconds after the settings. But the address can lead to the new container too late. Then the log shows `it cannot connect to port 80 of the app`, and the image tries again after about 2 minutes. Only local tests have this short pause. After a second failure, the image waits 30 minutes or more. Do not restart the container: that does not help.
- **For a test with staging**, put the staging root certificates of Let's Encrypt into a folder on the volume, and set `SSL_CERT_DIR` to it. Without them, the image refuses the certificate, and waits at least 34 hours.
- Before the first certificate, and after the end of the last one, only your app can connect. It needs TLS. The self-signed certificate never opens the database here.
- After any other failure, the image waits 15 minutes, then longer, up to 6 hours. It waits up to 60 hours if the authority asks for it, or if nobody can use the certificate.
- A restart does not make the pause shorter. A different authority, name, address, or profile does.
- The account key is in the folder `.acme` next to the database folder. It is not in a backup.

No key goes into a backup or into the log. The administrator of the database can read the key that Postgres uses.

## Change your certificate

Use `TLS_CERTIFICATE_FILE` and `TLS_KEY_FILE`. Replace both files. The image looks at them every 10 seconds, and Postgres does not stop.

1. Wait for `MP608`. The image shows it only after Postgres gave the new certificate to a client.
2. Compare the fingerprint:

   ```sh
   openssl s_client -starttls postgres -connect HOST:5432 </dev/null | openssl x509 -noout -fingerprint -sha256
   ```

If the new pair is wrong, the old one stays, with `MP607`.

## The certificate is wrong or expired

The image never replaces your certificate for clients outside. It closes the access instead, with `MP606`:

- **At the start:** Postgres listens only on `localhost`. Your app can connect with or without TLS. With TLS, it gets a self-signed certificate.
- **While the database runs:** new connections from outside are refused. Open connections continue. Your app still needs TLS.

New files open the access again without a restart, but only if it was open at the start.

## Messages

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP605` | INFO | Computers on the list can connect. | Follow the steps in the log. |
| `MP606` | WARNING | No usable certificate. New connections from outside are not possible. | Correct the problem in the log. Start the container again. |
| `MP607` | WARNING | The new certificate is wrong. The old one stays in use. | Correct the files before the old one ends. |
| `MP608` | INFO | Postgres uses a new certificate. | Replace copies of the old one. |
| `MP609` | WARNING | The certificate has no effect without `ALLOWED_IPS`. | Set `ALLOWED_IPS`, or remove the certificate. |
| `MP610` | WARNING | The self-signed certificate on the volume has a problem. | Correct it. Compare the fingerprint after the next start. |
| `MP611` | INFO | The image gets a certificate from the authority. Nobody outside can connect yet. | Wait for `MP605`. |
| `MP612` | WARNING | The authority gave no new certificate that works. | Correct the problem in the log. The image tries again. |
| `MP613` | WARNING | The volume does not keep the certificate of the authority. | Correct the volume before the next start. |
