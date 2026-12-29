# Image versioning

Magic Postgres has one base OS and one PostgreSQL major at launch. Use the Debian-based official PostgreSQL image; the current base is Debian 13 (`trixie`). We do not publish Alpine or other distro variants. Start with the latest stable, generally available PostgreSQL major and its current minor release at the time of publication, after the release gates pass. Do not ship a beta or release candidate as the default.

## Tags

The tag of an image is `<postgres version>-v<number>`.

| Kind | Example | Meaning |
|---|---|---|
| Release | `19.0-v1` | The first release, with PostgreSQL 19.0. |
| Next release, same PostgreSQL | `19.0-v2` | A new image, for example with security fixes of the base OS, a new extension, or a change of our program. |
| Next release, new PostgreSQL | `19.1-v3` | The number continues, also with a new major version: later for example `20.0-v4`. |
| Candidate | `19.0-v2.rc1`, `19.0-v2.rc2` | An image for the tests of the release `v2`. It is only for disposable apps. |
| Moving tag | `19` | The newest release with PostgreSQL 19. It never changes to major 20. Do not use it in a production template. |

The examples show the form. They are not a list of releases.

From v3, each [GitHub Release](publishing.md#github-release) uses the fixed image tag as its Git tag.
The Git tag identifies the source commit. The release notes give the digest and link to Docker Hub.

- **The number of a release increases by one for each release.** It does not depend on the version of PostgreSQL.
- **The number of a candidate starts at 1 for each release.** It continues if the version of PostgreSQL changes before the release.
- **A release is its last candidate, after all tests passed.** The same digest gets the tag without `.rc`. Nothing is built again.
- **A tag never moves, and is never used again.** Only the tag `19` moves. There is no `latest`. A wrong image gets a new version, and never a changed fixed tag.
- **An image comes from `main`, or from the branch of its release.** For `v1`, this is [`release/v1`](publishing.md#the-branch-of-a-release).
- **Older private images have no version tag.** They do not count for the numbers.
- **Docker Hub is the public registry for candidates and releases:** [`bunnyway/magic-postgres`](https://hub.docker.com/r/bunnyway/magic-postgres). Each pushed image is public immediately. **A candidate is not a release.**

The PostgreSQL version in the tag must be the version **inside the image**. The build time is not in the tag. It stays in the image and in the release evidence, together with the base image digest, the Debian release, the versions of PostgreSQL, the extensions and pgBackRest, the Git revision, and the digest of the image.

The digest is the identity of the content. The README and the templates use only the fixed release tag, without a digest: the tag of [the release that their commit is for](publishing.md#make-a-candidate). A rollback uses the complete old name of the image from `bunny.jsonc`.

## Upgrade and rollback

- **Same PostgreSQL major and same distro release:** validate the existing-volume upgrade, supported extensions and backup compatibility, and rollback to the prior known-good digest. Do not update installed database extensions automatically if doing so would break rollback. A security rebuild is a new release with the next number, and still runs the applicable release gates.
- **New PostgreSQL major.** Our goal is a safe upgrade between major versions, starting with PostgreSQL 19 to 20. Test upgrades only with stable PostgreSQL releases. Before publishing a new major series, verify the migration and rollback locally and on Magic Containers. Measure downtime and check old backups and extensions. Require the operator to start the migration. Never move a tag between major versions. Refuse an incompatible volume without changing its data. Keeping old images for recovery does not require ongoing maintenance of older major versions.
- **New Debian release:** treat a distro transition as a separate migration with its own notes and collation, existing-volume, restore and rollback checks. Do not fold it invisibly into an ordinary security rebuild or move the major alias across it automatically.

Promotion is separate from source merges and from the push of a candidate. The [release gates](release-gates.md) apply before a release tag exists or the moving tag changes. See [Make a release](publishing.md#make-a-release).
