# Image versioning

Magic Postgres has one base OS and one supported PostgreSQL major at launch. Use the Debian-based official PostgreSQL image; the current base is Debian 13 (`trixie`). We do not publish Alpine or other distro variants. Start with the latest stable, generally available PostgreSQL major and its current minor release at the time of publication, after the release gates pass. Do not ship a beta or release candidate as the default.

## Tags

| Kind | Example | Meaning |
|---|---|---|
| Fixed release | `19.0-20261225T1114Z` | PostgreSQL **19.0**, built on December 25, 2026 at 11:14 UTC. Never reuse this tag. |
| Rebuild on the same PostgreSQL version | `19.0-20270108T0930Z` | A new image for changes such as base OS security fixes, extensions, pgBackRest, or our startup code. Only the build timestamp changes in the tag. |
| New PostgreSQL minor | `19.1-20270218T1400Z` | A new verified PostgreSQL minor within major 19. Both version and build timestamp change. |
| Optional moving major alias | `19` | The newest promoted release in the PostgreSQL 19 line. It never advances to major 20 and is not the default for production templates. |
| Internal test candidate | `canary-…` or `candidate-…` | An image that has not been promoted. Use its pinned digest on disposable apps to check that the platform pulls and runs the image and to run acceptance tests. No customer rollout is implied. |

The examples illustrate the scheme, not announced release versions. Use `<postgres-version>-<YYYYMMDDTHHMMZ>` with the UTC **build** time, not the approval or publish time. If distinct builds collide within a minute, use seconds for the new tag rather than overwriting a tag. Verify the actual PostgreSQL version **inside the image** against the tag. Record the base image digest, Debian release, PostgreSQL and extension versions, pgBackRest version, Git revision, and GHCR digest in release evidence. An exact release tag is stable by policy; the digest is the content identity. Templates and rollbacks should use a fixed release tag plus its verified digest. Do not publish an unqualified `latest` tag.

The first disposable deployment of a candidate is its canary. If the same artifact later passes the release gates, give **that exact digest** the fixed release tag; do not rebuild it to promote it.

## Upgrade and rollback

- **Same PostgreSQL major and same distro release:** validate the existing-volume upgrade, supported extensions and backup compatibility, and rollback to the prior known-good digest. Do not update installed database extensions automatically if doing so would break rollback. A security rebuild gets a new timestamped tag and still runs the applicable release gates.
- **New PostgreSQL major:** use a new major series. Do not update an existing app to it in place through a floating tag. Require an explicit, separately validated migration path; reject an incompatible existing volume without changing its database data. Retaining prior image digests for recovery does not imply parallel maintenance of all old majors.
- **New Debian release:** treat a distro transition as a separate migration with its own notes and collation, existing-volume, restore and rollback checks. Do not fold it invisibly into an ordinary security rebuild or move the major alias across it automatically.

Promotion is separate from source merges and private candidate pushes. The [private release gates](release-gates.md) apply before any release tag is assigned or major alias moves. To give a private image its fixed tag, see [Give a release tag](private-release.md#give-a-release-tag).
