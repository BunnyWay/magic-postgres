# Changelog

Each release has the differences that you can see, and what to do before an update. See [Change something later](docs/magic-containers.md#change-something-later) for the steps of an update.

## 19.0-v2

### Before you update from 19.0-v1

- **An app with the public port 5432 and without `ALLOWED_IPS` opens.** In `19.0-v1`, it was closed. Set [your list](docs/outside.md#restrict-the-access), or remove the port. If the app stays open, its own containers need TLS too.
- **Look at the folder of the volume.** The path must be [`/var/lib/postgresql`](docs/magic-containers.md#the-volume). With `MP206` in the log, the database is only in the container, and the update deletes it. Copy the data first.
- **A password such as `SECRET_POSTGRES_PASSWORD` stops the start,** with [`MP105`](docs/messages.md#settings). It is the name of a secret, and not its value.

### Changes

- **Access:** `ALLOWED_IPS` has the default `0.0.0.0/0`. With the public port 5432, everybody can connect with TLS and the password. Your list still restricts it. See [Who can connect](docs/outside.md#who-can-connect).
- **`0.0.0.0/0` without the public port 5432 opens nothing,** also if you write it. Before, it permitted everybody. See [Limits](docs/outside.md#limits).
- **Your own certificate** works without `ALLOWED_IPS` if the app has the public port 5432.
- **Volume in a wrong folder:** on Magic Containers, the image refuses a new database with `MP207`, and names the folder. If it is not sure, it starts with `MP206`, and names the folder too.
- **Password:** the image refuses the name of a secret as `POSTGRES_PASSWORD`.
- **Log and webhook:** `MP605` says who can connect. The event `outside_closed` also comes without `ALLOWED_IPS`.

## 19.0-v1

The first release, with PostgreSQL 19.0. See [its README](https://github.com/BunnyWay/magic-postgres/blob/428cc99363f4b3a62cda588bc2052958f7fa480b/README.md).

The quick start of this README copies the newest files, so use `git clone https://github.com/BunnyWay/magic-postgres && git -C magic-postgres checkout 428cc99363f4b3a62cda588bc2052958f7fa480b` for the files of this release.
