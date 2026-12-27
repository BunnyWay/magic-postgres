# Connect from outside

**An app with the public port 5432 is open to everybody who has the password.** Without this port and without your own list, only containers in the same app can connect.

## Who can connect

`ALLOWED_IPS` has the default `0.0.0.0/0`. An empty value is the default too, also from `ALLOWED_IPS_FILE`.

| Your app | `ALLOWED_IPS` | Clients outside | Containers of the app |
|---|---|---|---|
| Anycast endpoint with public port 5432 | Default | Everybody, with TLS and the password | With TLS and the password |
| Anycast endpoint with public port 5432 | Your list | Only addresses on the list, with TLS and the password | With TLS and the password |
| No public port 5432, or a different public port | Default, also if you write `0.0.0.0/0` | Nobody | With the password. TLS is not necessary. |
| No public port 5432, or a different public port | Your list | Only addresses on the list, with TLS and the password | With TLS and the password |

`MP605` in the log says if everybody can connect, or only your list.

**An open database changes your app too.** Its containers also need TLS: add `sslmode=require` to the connection text. The list does not apply to them.

**With the default, the password is the only protection of an open app.** Everybody on the internet can try to guess it. The generated password is strong. For your own one, use `openssl rand -hex 24`. This is also true for the password of each other user in the database.

With the password of the administrator, a person controls the container and can read the S3 key. So restrict the access if you know the addresses of your clients.

### Restrict the access

1. Find the public IPv4 address of your client.
2. Set `ALLOWED_IPS`, for example with the [CLI](magic-containers.md#a-setting-that-is-not-a-secret):

   | You permit | Value |
   |---|---|
   | One address | `203.0.113.7` |
   | One range | `198.51.100.0/24` |
   | More than one | `203.0.113.7, 198.51.100.0/24` |

   ```sh
   bunny apps env set ALLOWED_IPS 203.0.113.7 --container db
   ```

   The app starts again. Write the value into `bunny.jsonc` too.

   **Do you use `ALLOWED_IPS_FILE`?** Change the file, and start the container again. Do not set `ALLOWED_IPS` too: with both, the image refuses to start.
3. Look for `MP605` in the log: `Only computers in ALLOWED_IPS can connect from outside.`
4. Connect from an address that is not on the list. Postgres must refuse it.

**To close the app,** remove its public port 5432. Without a list, the containers of the app can then connect without TLS after the next new container.

### Limits

- **An update can open an app.** In `19.0-v1`, an app with the public port 5432 and without `ALLOWED_IPS` was closed. After the update, everybody with the password can connect. Its own containers then need TLS. Before the update, set a list or remove the port.
- **Without the public port 5432, `0.0.0.0/0` opens nothing.** The image cannot tell your value from the default. This is so for a published port of Docker, and for a different public port. To permit everybody there, set `0.0.0.0/1, 128.0.0.0/1`.

### What the tests showed

**The default has only local tests.** Nobody tested it on Magic Containers yet.

**A list, tested from the internet:** one run on Magic Containers with an Anycast address and an own certificate. The client on the list logged in with TLS and `sslmode=verify-full`. The server saw its real address. It refused the same client without TLS and with a wrong password, and refused a second address that was not on the list.

The certificate was in files, with a chain of 2 certificates. A client that had only the root certificate logged in. New files replaced the certificate without a stop of Postgres, and an open connection continued. A wrong pair changed nothing. **Not tested:** a chain directly in `TLS_CERTIFICATE`.

The run had one region (DE), no load, and no domain in DNS. The first login worked about 20 seconds after the platform gave the address.

## Certificate

You set nothing for the certificate. The image gets one from Let's Encrypt for the public address of your app, and renews it without a stop of Postgres.

**The image uses Let's Encrypt, and accepts its [terms](https://letsencrypt.org/repository/) for you.** It sends no email address. If you do not want this, leave port 80 out, or use your own certificate.

| Your app | Certificate |
|---|---|
| Anycast endpoint with the public ports 5432 and 80 | From Let's Encrypt, for the address |
| Also `TLS_DOMAIN` | From Let's Encrypt, for the domain. Its A record must have the address. |
| `TLS_CERTIFICATE` and `TLS_KEY` | Yours. The image asks no authority. Put the certificates of the authority after your own. The key must not have a passphrase. |
| None of these, but public port 5432 or your list in `ALLOWED_IPS` | Self-signed. The image creates it one time, and keeps it on the volume next to the database folder. |
| Nothing of all this | None. Only the containers of the app can connect, without TLS. |

`MP605` in the log shows how your client checks the server. `sslmode=require` encrypts, but does not check it.

**Tested on Magic Containers,** with one run for each row:

| Case | Authority | Result |
|---|---|---|
| The address, without a setting | Let's Encrypt, production | Certificate 144 seconds after the deploy, with the second request |
| The address | Let's Encrypt, test directory ("staging") | Certificate after 55 seconds |
| A domain | Let's Encrypt, test directory | Certificate after 166 seconds, with the second request |
| Renewal, and a failed renewal | **Only a test authority**, with certificates for 5 minutes | See [Without a valid certificate](#without-a-valid-certificate) |
| No port 80 | None | `MP614`, and no request |

**Not tested:** a renewal with Let's Encrypt, and a domain with its production directory.

### What the certificate needs

- **Both ports in one Anycast endpoint.** Let's Encrypt checks the address on port 80. An app can have only one Anycast endpoint, and `apps endpoints add` knows only one port. So put this into the container in `bunny.jsonc` before the first deploy, as the [template](magic-containers.md#open-the-database-standalone) does:

  ```json
  "endpoints": [{"type": "anycast",
    "ports": [{"public": 5432, "container": 5432}, {"public": 80, "container": 80}]}]
  ```

- **A volume at `/var/lib/postgresql`.** It keeps the certificate, the account key, and the time of the next request.
- **Port 80 of the app.** All containers of the app share it. The image opens it only during a request, and no other container can use it. Public port 80 must lead to it, and not to a different port, for example 8080.
- **Public port 5432.** The platform does not tell the image where a port leads. So only an Anycast address with this port is for Postgres. With a different public port, the image asks nobody and never opens port 80, as without an Anycast endpoint. Then set your list in `ALLOWED_IPS`, and your own certificate.

**Limit: a web app on the same Anycast endpoint.** If the endpoint has the ports 5432 and 80, and your web app uses port 80, the image cannot see this. During a request, it takes port 80 of the app, and the web app can fail to start. If the web app has the port first, the request fails with `MP612`. The data and the access to Postgres are safe. There are two solutions:

- a CDN endpoint for the web app, as in the [guide](magic-containers.md#a-public-endpoint-for-your-app);
- your own certificate.

If something is missing, the log shows `MP614` with the reason. The image then asks nobody:

- **Without port 80, or with a `TLS_DOMAIN` that does not exist on the internet,** for example `db.local`, Postgres uses the self-signed certificate after the next start. The one from the authority stays on the volume, and comes back after the correction.
- **After a problem with the volume or the account folder,** Postgres keeps its last certificate, or uses the self-signed one.

With the self-signed certificate, `MP605` has a copy of it, and the steps to check the server with `sslmode=verify-ca`.

The platform tells the address only when it creates the container. After a new address, the next start gets a new certificate.

**Do your clients have a copy of the self-signed certificate?** The certificate from Let's Encrypt replaces it. These clients must then use the certificates of the system.

### Without a valid certificate

**A failure of the authority never closes the access.** `ALLOWED_IPS` applies immediately, and each connection needs TLS and the password:

| State | Certificate | `sslmode=require` | `sslmode=verify-full` |
|---|---|---|---|
| Before the first certificate | Self-signed | Connects | Refuses |
| Valid certificate | From the authority | Connects | Connects |
| After its end, if no renewal worked | The old one, also after a restart | Connects | Refuses until a new certificate arrives |

Each failed request gives `MP612`, also to the [webhook](webhook.md).

A run with the test authority showed the last two rows, also after a restart. The new certificate came 13 minutes after the authority was back, and Postgres did not stop.

- **The certificate is valid for about 6 days.** The image renews it after about half of this time.
- **The first certificate can be late.** The address can lead to the new container too late. Then the log shows `it cannot connect to port 80 of the app`, and the image tries again after about 2 minutes. This occurred in two of three runs with Let's Encrypt, and the second request got the certificate. After a second failure, the image waits 30 minutes or more.
- After any other failure, the image waits 15 minutes, then longer, up to 6 hours. It waits up to 60 hours if the authority asks for it, or if nobody can use the certificate.
- **Do not restart the container to get a certificate sooner.** The pause stays. Only a different address, domain, or authority has its own pause.

The account key is in the folder `.acme` next to the database folder. No key goes into a backup or into the log. The administrator of the database can read the key that Postgres uses.

**For a test with staging,** set `ACME_DIRECTORY` to `https://acme-staging-v02.api.letsencrypt.org/directory`. Put the staging root certificates of Let's Encrypt into a folder on the volume, and set `SSL_CERT_DIR` to it. Without them, the image refuses the certificate, and waits at least 34 hours.

If the volume is directly at `PGDATA`, the image gets no certificate from an authority, and each new container creates a new self-signed one.

## Change your certificate

Use `TLS_CERTIFICATE_FILE` and `TLS_KEY_FILE`. Replace both files. The image looks at them every 10 seconds, and Postgres does not stop.

1. Wait for `MP608`. The image shows it only after Postgres gave the new certificate to a client.
2. Compare the fingerprint:

   ```sh
   openssl s_client -starttls postgres -connect HOST:5432 </dev/null | openssl x509 -noout -fingerprint -sha256
   ```

If the new pair is wrong, the old one stays, with `MP607`.

## The certificate is wrong or expired

This is for your own certificate, from `TLS_CERTIFICATE`. The image never replaces it for clients outside. It closes the access instead, with `MP606`:

- **At the start:** Postgres listens only on `localhost`. Your app can connect with or without TLS. With TLS, it gets a self-signed certificate.
- **While the database runs:** new connections from outside are refused. Open connections continue. Your app still needs TLS.

New files open the access again without a restart, but only if it was open at the start.

## Messages

| Code | Level | Meaning | What to do |
|---|---|---|---|
| `MP605` | INFO | Computers outside the app can connect. The log says if this is everybody, or only your list. | Follow the steps in the log. |
| `MP606` | WARNING | No usable certificate. New connections from outside are not possible. | Correct the problem in the log. Start the container again. |
| `MP607` | WARNING | The new certificate is wrong. The old one stays in use. | Correct the files before the old one ends. |
| `MP608` | INFO | Postgres uses a new certificate. | Replace copies of the old one. |
| `MP609` | WARNING | Your own certificate has no effect, because [nobody outside can connect](#who-can-connect). | Add the public port 5432, or set a list in `ALLOWED_IPS`. If not, remove the certificate. |
| `MP610` | WARNING | The self-signed certificate on the volume has a problem. | Correct it. Compare the fingerprint after the next start. |
| `MP611` | INFO | The image gets a certificate from the authority. Until then, Postgres uses a self-signed one. | Wait for `MP608` before you use `sslmode=verify-full`. |
| `MP612` | WARNING | The authority gave no new certificate that works. Postgres keeps its certificate, also after its end. | Correct the problem in the log. The image tries again. |
| `MP613` | WARNING | The volume does not keep the certificate of the authority. After a restart, Postgres can use a self-signed one for some time. | Correct the volume before the next start. |
| `MP614` | WARNING | The image cannot get a certificate from an authority, and asks for none. The access stays the same. | Read the reason in the log: port 80, the domain, the volume, or a folder on it. Correct it, then start the container again. |
