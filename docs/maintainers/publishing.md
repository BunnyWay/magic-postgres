# Publish images

All images go to the public repository [`bunnyway/magic-postgres`](https://hub.docker.com/r/bunnyway/magic-postgres) on Docker Hub. A person starts each push, and only from `main`. The source of an image is a commit of `main`, or of [the branch of its release](#the-branch-of-a-release).

**A pushed image is public immediately, also a candidate.** A wrong image gets a new version. Nobody changes a fixed tag.

**A candidate is not a release.** See [Release gates](release-gates.md) for the tests before a release, and [Image versioning](versioning.md) for the tags.

## Workflows

| Workflow | Starts | What it writes to Docker Hub |
|---|---|---|
| CI | Each pull request, each update of it, and each push to `main` | Nothing |
| Docker Hub check | A person, from `main` | Nothing. It shows [the rights of the token](#check-the-token). |
| Candidate | A person, from `main` | With `publish`, one [candidate](#make-a-candidate). Without it, nothing. |
| Release | A person, from `main` | No new image. It gives [two tags](#make-a-release) to the digest of a candidate, and then writes [the page](#the-page-on-docker-hub). |
| [Weekly check](#weekly-check) | Each Tuesday on `main`, or a person | Nothing |

CI and the weekly check run the gates: the workflow tests, `go vet`, all tests of the repository, and the build of a candidate. "Candidate" runs no gates: the full suite runs before it, on the test host. Only the fast Go tests in the Dockerfile run again.

No workflow uses a bunny.net key or a real storage zone.
Only the job "GitHub Release" has `contents: write`. It has no Docker Hub secrets or environment.

### Who can read the token

The user name and the token of Docker Hub are in the environment `docker-hub`, which permits only `main`. Four jobs use this environment, and only their last step gets the token:

| Workflow, job | Why it needs the token |
|---|---|
| Candidate, "Publish" | To push the image |
| Release, "Tag" | To write the two tags |
| Release, "Page" | To write the text of the page |
| Docker Hub check, "Check" | To read the rights of the token |

The jobs that verify an image have no login, so they see what everybody sees.

### Pull requests from forks

A fork can change each file in its pull request, also the workflows. So the limits come from GitHub, and not only from our files: the token of such a run can only read, and it gets no secrets.

| Workflow | A fork can start it | Rights | Why it is safe |
|---|---|---|---|
| CI, with the gates | Yes, with a pull request | Read the code | No secret, environment, artifact, or cache. It runs on a computer of GitHub. |
| Candidate, Release, Docker Hub check | No | All read code. Candidate and Release also read statuses. Only GitHub Release can write contents. | A person with write access starts them from `main` of this repository. The Docker Hub environment refuses each other branch. |
| Weekly check, with the gates | No | Read the code | Only the schedule of `main`, or a person with write access, starts it. It has no secret or environment. |

`.github/scripts/test.sh` has the list of the starts and rights of each workflow, and of the steps with a secret. A new one fails it.

## Check the token

Do this before the full suite, and after each change of the token. It works before and after the opening of the repository, and needs no full suite.

```sh
gh workflow run docker-hub-check.yml --ref main
```

It logs in, and shows two answers in its summary:

| Answer | Source |
|---|---|
| Can it push an image? | The token service of Docker. Without this right, the run fails. |
| Can it change the text of the page? | The API of Docker Hub. The answer is "likely" if it shows the right "admin", and "unknown" in all other cases, also with the right to push. This never fails the run. The API does not show the scope "Repository Edit": look for it in the settings of the token. Only a change proves the right. |

It pushes nothing, and changes nothing.

## Make a candidate

**The commit must already name the release, and not the last one.** The README, `docs/magic-containers.md` and the templates have the tag without `.rc`, for example `19.0-v2`, and the [changelog](../../CHANGELOG.md) starts with it. A test compares them. Nobody can change this after the push, because the release is the same commit. So change the tag in the first change of a new release, and again if the version of PostgreSQL changes.

**Until the release, this tag does not exist on Docker Hub.** So a deploy from the files of `main` cannot pull its image. The README of `main` sends its reader to [the page](#the-page-on-docker-hub), which has the text of the newest release. This also has an effect on the README of `19.0-v1` on GitHub: its quick start copies the newest files of `main`, and nobody can change its commit. Until `19.0-v2` is on Docker Hub, a deploy from this copy cannot pull its image. No data is lost. The [changelog](../../CHANGELOG.md#190-v1) and the page have the command for the files of `19.0-v1`.

1. Run the full suite on one commit of `main`, or of [the branch of the release](#the-branch-of-a-release):

   ```sh
   bash .github/scripts/test.sh && bash .github/scripts/gates.sh
   ```

   **Do not use `make test` here.** Go can then show old results from its cache, and write no [package list](#the-packages-of-the-full-suite). `gates.sh` runs each test again, with `-count=1`.
2. Use an account in the repository variable `SUITE_AUTHORS`.
   Each fingerprint covers a GitHub login and its numeric account ID. Both must match.
   Write the result on the exact commit. For a failure, use `state=failure` and change the description.

   ```sh
   gh api --method POST repos/BunnyWay/magic-postgres/statuses/FULL_SHA \
     -f state=success -f context=full-suite -f description="Full suite passed"
   ```

3. Check the result from a checkout of `main`. Exit code 0 permits the next step.

   ```sh
   export SUITE_AUTHORS=$(gh variable get SUITE_AUTHORS)
   COMMIT=FULL_SHA bash -c 'source .github/scripts/lib.sh && need_full_suite'
   ```

   Only the newest status with the exact name `full-suite` counts.
   Both workflows require `success` from a listed account.
   A newer status from another account blocks publication, even after a trusted success.
   Check the test log before you post a new result.
   GitHub shows the newest statuses first. The check refuses if the first 100 contain no `full-suite`.

4. On the test host, find [the package list](#the-packages-of-the-full-suite) of the full suite: `~/.local/state/magic-postgres-suite/FULL_SHA.txt`.
5. Start the run there, with the same commit, its list, and the next tag, for example `19.0-v1.rc1`:

   ```sh
   gh workflow run candidate.yml --ref main -f commit=FULL_SHA -f publish=true -f tag=TAG \
     -F package-list=@"$HOME/.local/state/magic-postgres-suite/FULL_SHA.txt"
   ```

   Without `publish` and `tag`, the run only builds the image, and pushes nothing. Then a commit of a release branch also needs `-f branch=release/v1`.

The repository on GitHub can be private or public.

The workflow refuses the tag in these cases:

- It does not have the form of a candidate.
- It exists already, in the list of Docker Hub or in the registry.
- Its number is not the next one after the tags on Docker Hub. In an empty repository, only the first candidate of `v1` is the next one.
- Docker Hub and the registry do not show the same versions. Then one list is old: start the run again later.
- The image has a different version of PostgreSQL.
- [The README](#the-page-on-docker-hub) of the commit is not for this release.

The branch can move forward after the full suite. The workflow asks GitHub two times, at the authorization and directly before the push:

- The commit is in the history of `main`, or of the branch of the release. The newest commit is a part of the history.
- The newest `full-suite` status of the commit comes from a listed account and says `success`.

The rules are the same for each attempt. An error or an unclear answer is a refusal. A later failed status stops a push that did not start.

The run starts on `main`, so the workflow and its scripts come from `main`. Only the source of the image comes from the commit. The label and the checks use the commit.

| Job | Work |
|---|---|
| Authorize | Checks the input, the history of the branch, the full suite, and the tag |
| Build, only without `publish` | Builds the commit, reads the release evidence, and [compares the packages](#the-packages-of-the-full-suite) with the full suite |
| Publish, only with `publish` | Does the work of "Build", and compares the PostgreSQL version with the tag. Its last step logs in, checks the tag, the history and the full suite again, and pushes this image. |
| Verify | Downloads the digest on a new computer without a login, compares it with the built image, and shows the release evidence |

**Use only the digest from the summary of "Verify".** If this job fails, do not use the image. It is public, so make a new candidate.

The summary also shows the release evidence from the downloaded image:

| Value | Source |
|---|---|
| UTC build time | The creation time in the image. It is the time of the newest layer, so a build from a cache shows the time of the first build. |
| Base image digest, Git revision | Labels. The build writes them. |
| PostgreSQL, Debian, pgBackRest, extension packages | The programs and the package list in the image. They run without a network and without a token. |

A missing value is a failure. The build reads the same values before the push.

### The packages of the full suite

**The full suite tests the commit, and not this image file.** The build on GitHub always uses the newest base image and Debian packages. The test host has a cache, so two rules keep both images close:

- **The full suite starts with no package layer that is older than 24 hours.** If the layer is older, the first test that needs the image gets the newest base image, and builds again without the cache. If this fails, the test fails. All tests of the run then use this one image.
- **The workflow compares the packages.** The full suite writes the name and the version of each package to `~/.local/state/magic-postgres-suite/FULL_SHA.txt`. The person gives this file to the workflow as `package-list`. The summary of "Build" or "Publish" shows each difference, or says that all packages are the same.

The workflow refuses a missing or unclear list, and a list for a different commit. A difference does not stop the push, because the image must get security updates. Write each difference into the [release gates](release-gates.md), with the result of the full suite.

`TestPackages` in `test/docker` writes the list from the image of the run. If the file is missing, or if `test/docker` ran again on this commit after the suite, run the full suite again, with the command of [step 1](#make-a-candidate). An older release branch does not have this test: first bring `test/docker`, `packages.sh`, and its functions in `lib.sh` to the branch.

**After a push, a new attempt refuses the same tag.** If "Verify" failed, only a new run with the next number can push again. "Candidate" never moves a tag, and never writes a release tag. A digest cannot change.

### The branch of a release

After the first candidate, `main` can have work of the next release. If the old release then needs a fix, make the branch `release/v<number>` from the commit of its last candidate, and merge only fixes there:

```sh
gh api --method POST repos/BunnyWay/magic-postgres/git/refs -f ref=refs/heads/release/v1 -f sha=FULL_SHA
```

"Candidate" and "Release" accept a commit in the history of `main`, or in the history of the branch of the release:

| Input | Branch of the release |
|---|---|
| A tag, for example `19.0-v1.rc2` or `19.0-v1` | `release/v1`. The number comes from the tag. |
| No tag, with `branch=release/v1` | `release/v1` |
| No tag, no `branch` | None. Only `main` counts. |

- The workflows refuse each other form of a name, and a `branch` that does not agree with the tag.
- If the commit is not on `main`, a missing branch is a refusal.
- All other conditions are the same as for a commit of `main`.
- Start the workflows with `--ref main`, also for a release branch.

**Keep the branch, also after the release.** "Release" checks it again, and a reader of the page on Docker Hub gets the commit of the release from a clone.

## Record the live results

Use the candidate commit and digest from "Verify". Follow the [live test guide](../../test/platform/README.md#live-tests-of-a-release).
Keep each run and its retries in one root folder.

1. Build the live tool from `main`. Use the Bash array `options` from the guide, including the first root.
   Set `-repo` to the checkout of the candidate commit for the README checks.
   Replace `TAG` with the release tag without `.rc` and its number.
   Repeat `-root` for each additional folder. Omit it for a single folder.

   ```bash
   record=docs/maintainers/live-TAG.tsv
   /tmp/live evidence "${options[@]}" -root /absolute/path/to/second-root > "$record"
   ```

2. Check the exit code and compare the rows with the [results in each folder](../../test/platform/README.md#verdict).
   Each row names the run, candidate commit, candidate digest, result and proof of cleanup.
   For `update/persistence-previous`, the digest identifies the candidate round. The run checks the previous image.
   Keep the test logs and account details private.
3. Submit the record for review and merge it into `main`. Keep the records of earlier releases.
4. Verify the record on GitHub from a checkout of `main`. Exit code 0 confirms the record.

   ```sh
   COMMIT=FULL_SHA DIGEST=sha256:DIGEST TAG=TAG bash -c 'source .github/scripts/lib.sh && need_live_results'
   ```

## Make a release

Before approval and again before dispatch, compare the workflow files at the image commit and on `main`.
Fetch the current `main` first. Use the full image commit for `COMMIT`.

```sh
git diff --name-status "$COMMIT" origin/main -- .github/workflows
```

"Check" and "Tag" make the same comparison and refuse a difference before the first image tag.
If the files differ, read [Different workflow files](#different-workflow-files) before the approval.

Check the live test list on `main` again. It can change after the image build.
The workflow uses the list at dispatch. Each required run needs a result in the [live record](#record-the-live-results).
For a changed test, verify that the evidence still covers its inputs.

The owner decides on a release after all [release gates](release-gates.md) have evidence for the digest.
The repository must be public.

"Check" and "Tag" each read the [live record](#record-the-live-results) from `main` and verify the full suite.
"Tag" repeats these checks directly before it writes the tags.

Before you start, merge the [live record](#record-the-live-results) and the [candidate table](release-gates.md#evidence-of-the-candidate) into `main`.
Keep the table heading `Value | Candidate` and the rows `Commit`, `Digest` and `GitHub run`.
Use the commit and digest in backticks. Link the Candidate run with its number as the link text.
Include three more rows for the public notes. Use one line per row and write `None` for an empty list.

| Row | What to include |
|---|---|
| Skipped tests | Name each skipped test and give the reason. Run all required live tests. |
| Long tests without results | Name each [long test](../../test/platform/README.md#long-tests) without a result for this image. |
| Known limits | Give the limits of the results, including package differences and the certificate authority for renewal. |

The commit and the digest come from the summary of "Verify" of the candidate. The tag is the tag of the last candidate, without `.rc` and its number, for example `19.0-v1`:

```sh
gh workflow run release.yml --ref main -f commit=FULL_SHA -f digest=sha256:DIGEST -f tag=TAG
```

| Job | Work |
|---|---|
| Check | Checks the conditions below and [the page](#the-page-on-docker-hub). Downloads the image without a login and checks the commit and PostgreSQL version. Prepares the GitHub Release notes. |
| Tag | Checks the conditions again. Writes the release tag, and compares its digest. Then writes the moving tag of the major version, for example `19`. |
| Verify | Reads both tags without a login, and compares their digests |
| Page | Writes [the page on Docker Hub](#the-page-on-docker-hub) |
| GitHub Release | After Verify, checks both tags, the live record and the full suite again. Creates the Git tag and [GitHub Release](#github-release). |

The conditions:

- The repository on GitHub is public.
- The digest is the last candidate of this release on Docker Hub: `19.0-v1` needs the digest of the newest `19.0-v1.rc…`. The list of Docker Hub and the list of the registry must show the same versions, and the registry must say that the next candidate with the same version of PostgreSQL does not exist. See [the limit](#old-tag-lists).
- The number of the release is the next one.
- The release tag does not exist, or has exactly this digest.
- The commit is in the history of `main`, or of [the branch of the release](#the-branch-of-a-release). For `19.0-v1`, this is `release/v1`.
- The files in `.github/workflows` at the commit equal those on `main`. The input `by-hand=true` permits [a difference](#different-workflow-files).
- The newest `full-suite` status for this commit says `success` and comes from a listed account.
- The record contains exactly one `pass` with cleanup proof for each required [live run](../../test/platform/live/tests).
  Each row must match the input commit and digest. Runs with a usual time over 120 minutes stay separate.

An error or an unclear answer is a refusal. The workflow builds nothing, runs no tests, and never writes `latest`.

**If a run stopped between the two tags, start the same run again.** It accepts the release tag with this digest, and writes only the moving tag. A release tag with a different digest is always a refusal.

**A release is ready only if "Verify" is green.** A red "Page" changes nothing for the image.

### GitHub Release

From v3, the Git tag has the fixed Docker Hub tag name and points directly to the image commit.
"Check" and "GitHub Release" refuse a Git tag that points elsewhere.

"Check" takes component versions from the image.
It copies the upgrade steps for this tag from the changelog on `main` when the workflow starts.
Links in these steps use the same revision. This includes corrections from the live tests.
Use the heading `### Before you update from …` in the release entry.
The notes link both workflow runs and show local and platform results separately.
Links to the live record and release gates use the revision of `main` at the start of the run.
Check, Tag and GitHub Release require the same live record at that revision and on `main`. Only the GitHub Release notes include the digest for customers.
The image stays on Docker Hub. The workflow attaches no files.

"Page" and "GitHub Release" run independently after "Verify".
If GitHub refuses publication with HTTP 403, follow [Different workflow files](#different-workflow-files).
For another failure, make [the read checks](#finish-the-release-by-hand) and correct the cause before you retry.
Use `gh run rerun RUN_ID --failed` for a temporary failure.
If you change the evidence on `main`, start a new run with the same inputs.
The job reuses a matching Git tag and leaves an existing release for the same digest unchanged.
It never moves a Git tag or edits a release.

### Different workflow files

**Cause:** the image commit adds or changes files in `.github/workflows` relative to `main`.
GitHub then requires the right to change workflows for a [new release](https://docs.github.com/en/rest/releases/releases#create-a-release).
The token of a workflow cannot get this right.
GitHub can refuse the GitHub Release with `Resource not accessible by integration (HTTP 403)`.
It can refuse the Git tag with the same error. Its documentation does not give the rule for Git tags.
The workflow refuses each difference in this folder.

"Check" and "Tag" refuse this difference, so no image tag exists yet.
The owner selects one of these methods:

- **Make a new candidate** from a commit with the workflow files of `main`. It needs a new full suite and new live tests.
- **Publish the tested image**, and create the Git tag and the GitHub Release by hand.
  First select the person who creates them. GitHub shows this account as the author of the release.
  Then start the workflow with `by-hand=true`:

  ```sh
  gh workflow run release.yml --ref main -f commit=FULL_SHA -f digest=sha256:DIGEST -f tag=TAG -f by-hand=true
  ```

With `by-hand=true`, "Check" and "Tag" show a warning and continue. All other conditions stay the same.
"GitHub Release" creates nothing, also if the workflow files are equal. It fails until the Git tag and the release exist.
After the other jobs, finish the release by hand.
The same steps apply without `by-hand` if GitHub refuses publication because `main` changed after "Tag".

#### Finish the release by hand

**A public image tag cannot be taken back. Never move a tag, edit a release, or start a new build here.**

1. Wait until "Verify" is green and the run ends.
2. Save the exact notes from "Check". The log of the job "GitHub Release" contains them. Read the file before you continue.

   ```sh
   job=$(gh run view RUN_ID --json jobs --jq '.jobs[] | select(.name == "GitHub Release") | .databaseId')
   gh run view --job "$job" --log | sed -n 's/.* NOTES: //p' | base64 -d > notes.md
   ```

3. Make the read checks from a checkout of `main`. They change nothing.
   Use an account with write access to the repository. GitHub hides drafts from other accounts.

   ```sh
   export COMMIT=FULL_SHA DIGEST=sha256:DIGEST TAG=TAG
   bash -c 'source .github/scripts/lib.sh && need_release_tags && git_tag_state'
   gh api --paginate "repos/BunnyWay/magic-postgres/releases?per_page=100" \
     --jq '.[] | select(.tag_name == env.TAG) | [.html_url, .draft, .prerelease, (.assets | length)] | @tsv'
   ```

   | Answer | Meaning |
   |---|---|
   | An error | A Docker Hub tag has a different digest, the Git tag has a different commit, or an answer is not clear. Stop. |
   | `free` | Both Docker Hub tags are correct. The Git tag does not exist. |
   | `same` | Both Docker Hub tags are correct. The Git tag points to the image commit. |
   | No line with an address | No GitHub Release and no draft exist. |
   | A line with an address | A GitHub Release or a draft exists. Continue only if all conditions below are true. |

   **Stop before step 4 if a release exists and one of these conditions is false:**

   - The Git tag answer is `same`.
   - There is exactly one line, and it ends with `false`, `false` and `0`. So it is no draft, no prerelease, and has no attached files.
   - The text of the release equals `notes.md`.

4. Create only what is missing. Use the selected account.
   A classic token needs the scopes `repo` and `workflow`.
   A fine-grained token needs write access to "Contents" and "Workflows", and to "Actions" for step 6.

   Only if the answer is `free`, create the Git tag:

   ```sh
   gh api --method POST repos/BunnyWay/magic-postgres/git/refs -f "ref=refs/tags/$TAG" -f "sha=$COMMIT"
   ```

   Only if no GitHub Release exists, create it:

   ```sh
   gh api --method POST repos/BunnyWay/magic-postgres/releases \
     -f "tag_name=$TAG" -f "target_commitish=$COMMIT" -f "name=$TAG" -F body=@notes.md
   ```

5. Make the read checks again. They must show `same` and one release. All conditions of step 3 must be true.
6. Repeat only the job "GitHub Release", with its ID from step 2. It confirms the Git tag and the release, and changes nothing.
   Do not use `--failed` here. It also repeats a failed "Page", which writes to Docker Hub.

   ```sh
   gh run rerun --job "$job"
   ```

### The page on Docker Hub

| Text | Source | Limit |
|---|---|---|
| Page | The [README](../../README.md). `make generate` writes its tables of the settings, and Magic Containers reads them from the page. | 25,000 characters, with the complete links |
| Short text | The label `org.opencontainers.image.description` in the `Dockerfile` | 100 characters |

The script `page-text.sh` makes both texts from the commit of the image, so the page describes this image. Each link to a file gets the address of the file in this commit, and an image gets its raw address. A link inside the README stays. A `git clone` of this repository also gets this commit, because the templates of `main` can already name the next image.

The script refuses:

- a README that names no tag, or a different tag than the one of the release, also in a sentence;
- a README without the table of the settings;
- a copy of the repository in a different form than `git clone https://github.com/BunnyWay/magic-postgres`;
- a link that is not a file, a heading, or an `https` address, and each form that it does not know;
- a text over its limit.

"Candidate" with a tag and the job "Check" of "Release" run the same script, so these refusals come before a tag exists. **A candidate never changes the page.** It keeps the README of the last release.

The job "Page" writes only if the repository is public, and both tags have the digest of the release. Then it reads the page without a login, and compares the texts.

If only "Page" failed, correct the cause, for example the scope of the token. Then repeat only this job:

```sh
gh run rerun RUN_ID --failed
```

**The token:** a token of an organization can change the text with the scope "Repository Edit", see [the scopes](https://docs.docker.com/security/access-tokens/reference/). The API of Docker Hub accepts `PATCH` for a repository, but its public reference does not describe this request. So it can change without a notice.

**By hand:** if the job cannot write the page, the owner of the organization on Docker Hub does this:

1. Open the [repository on Docker Hub](https://hub.docker.com/r/bunnyway/magic-postgres), and sign in.
2. In a checkout of `main`, make the page with the script of `main`. The commit of the release can be older than the script, so `SOURCE` is a second checkout, of this commit:

   ```sh
   source=$(mktemp -d) && git worktree add --detach "$source" FULL_SHA
   SOURCE=$source COMMIT=FULL_SHA TAG=TAG bash .github/scripts/page-text.sh | jq -r .full_description
   git worktree remove "$source"
   ```

3. Copy the page into the repository overview, and the text of the label into the short description.

### The link to the README of a release

The summary of "Page" links the README on GitHub at the commit of the release. A commit cannot contain its own name, so the [changelog](../../CHANGELOG.md) of a release has no such link for itself. Add it to `main` after the release. A test permits only the newest entry without this link.

## What the workflows cannot prevent

- The permission `contents: write` also permits other changes to the repository. Review changes to this job and its scripts.
- A writer can change Git tags or releases outside the workflow. The job cannot lock a tag during publication.
- GitHub and Docker Hub publish separately. A failure can leave public image tags without a GitHub Release.
  See [Finish the release by hand](#finish-the-release-by-hand). "Check" and "Tag" find only [different workflow files](#different-workflow-files) before the tags.
- The workflow trusts the candidate table for the run link, skipped tests, long tests and limits.
- A person with the token, or with the right to push on Docker Hub, can push or move a tag without these workflows. The templates use only the fixed tag, so they do not notice this. The release evidence has the correct digest.
- An administrator can change the environment `docker-hub`, or permit a different branch.
- A person who can merge to `main` can change the workflows.
- A person who can push to `release/v<number>` can add a commit there. The workflows do not check its review.
- The branch, status or record can change after the last check.
- The workflows trust the listed accounts and the record on `main`. They cannot verify the test logs or the review.
- A writer outside the list can block publication with a newer `full-suite` status.
- Both tag lists can miss the same new tag. See [Old tag lists](#old-tag-lists).
- A new attempt uses the scripts, account list and test list from the start of the run.
- If the repository becomes public, its workflow logs and summaries also become public, with the old ones.

### Old tag lists

The workflows compare the list of Docker Hub with the list of the registry. If both lists miss the same candidate at the same time, they agree, and the workflows do not see that they are old. A direct question to the registry needs the exact tag. So it does not find a candidate with a different version of PostgreSQL:

| Workflow | What it asks the registry directly | What it can accept if both lists miss `19.1-v1.rc2` |
|---|---|---|
| Release | The next candidate with the same version of PostgreSQL: `19.0-v1.rc2` | The digest of the older candidate `19.0-v1.rc1` for the tag `19.0-v1` |
| Candidate | Only the new tag: `19.0-v1.rc2` | The tag `19.0-v1.rc2`, so two candidates have the number 2 |

So the person checks this before each "Release", and before each "Candidate" after the first one:

1. The last run of "Candidate" is finished. For "Release", its "Verify" is green.
2. Read the tags on Docker Hub, with the newest first:

   ```sh
   curl -fsS "https://hub.docker.com/v2/namespaces/bunnyway/repositories/magic-postgres/tags?page_size=100" \
     | jq -r '.results[] | [.name, .digest] | @tsv'
   ```

3. The list shows the tag of the last run that pushed an image. If not, the list is old: wait, and read it again.
4. **For "Release":** the candidate with the highest number of this release is the tested one, also if its version of PostgreSQL is different. Use its digest and its version.
5. **For "Candidate":** the new number is one higher than the highest number of this release, with all versions of PostgreSQL.

## Setup

A repository administrator does these steps.

1. **Docker Hub token:** use a token of the organization, only for this repository, with the right to push ("Image Push"). To change the text of the page, it also needs "Repository Edit". Its user name is the name of the organization. See [the scopes](https://docs.docker.com/security/access-tokens/reference/).
2. **Environment `docker-hub`:** create it, and permit only the branch `main`. Add the secrets `DOCKERHUB_USERNAME` and `DOCKERHUB_TOKEN` to the environment, and not to the repository. Each command asks for the value:

   ```sh
   gh secret set DOCKERHUB_USERNAME --env docker-hub
   gh secret set DOCKERHUB_TOKEN --env docker-hub
   ```

   **Before publication**, the owner verifies each login and numeric ID with `gh api users/LOGIN`.
   GitHub can show variables in logs. Store only SHA-256 fingerprints of the compact JSON pairs, including the final newline.
   A fingerprint lets a reader check a known pair. It does not hide the public status author.
   The owner approves the exact list in the protected environment. Restrict changes to that environment to the owner.
   For one account, replace `LOGIN` and run these commands on Linux.

   ```sh
   set -eo pipefail
   account=$(gh api users/LOGIN | jq -ce '[.login, .id]')
   printf '%s\n' "$account"
   # Continue only after the owner checks both fields.
   key=$(printf '%s\n' "$account" | sha256sum | cut -d' ' -f1)
   authors=$(jq -cn --arg key "$key" '[$key]')
   gh variable set SUITE_AUTHORS --body "$authors"
   test "$(gh variable get SUITE_AUTHORS)" = "$authors"
   printf '%s' "$authors" | sha256sum | cut -d' ' -f1 | gh secret set SUITE_APPROVAL --env docker-hub
   ```

   Each change requires fresh approval. Both publication steps refuse a missing or different approval.
   Stop pending publication runs before you change the list.

3. **Default token of the workflows:** it can only read, and workflows cannot approve pull requests.

   ```sh
   gh api --method PUT repos/BunnyWay/magic-postgres/actions/permissions/workflow \
     -f default_workflow_permissions=read -F can_approve_pull_request_reviews=false
   ```

4. **Workflows of forks:** require an approval for all external contributors. GitHub permits this setting only in a public repository, so do it directly after the opening.

   ```sh
   gh api --method PUT repos/BunnyWay/magic-postgres/actions/permissions/fork-pr-contributor-approval \
     -f approval_policy=all_external_contributors
   ```

5. **Actions budget:** set a limit that stops the usage. A private repository pays for minutes above the plan.
6. Run the [check of the token](#check-the-token). It must pass.

## Weekly check

It runs the [gates](#workflows) on the newest commit of `main`, each Tuesday at 04:23 UTC. So it finds a bad update of the base image or of a package before a release.

Each run starts on a new computer of GitHub, without a Docker cache or a PostgreSQL image. So the first build downloads the current base image and package lists. Later builds of the same run can use its layers. The versions of Go, its modules and pgBackRest are fixed in the repository, so the check does not look for newer ones.

To start it without the schedule:

```sh
gh workflow run weekly.yml --ref main
```

| Limit | Value |
|---|---|
| Runs | One each week, and those that a person starts. Never two together, no automatic repeat. |
| Schedule | GitHub can start a run late, or drop it. In a public repository, it [stops the schedule](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows#schedule) after 60 days without activity. |
| Time | 60 minutes for each run |
| Rights | Read the code. It has no secret and no right to push, and it keeps no image. |
| Tests | No test on Magic Containers, and no real storage zone |

**A failure** is a red run in the [list of the weekly runs](https://github.com/BunnyWay/magic-postgres/actions/workflows/weekly.yml). GitHub sends a notification only to the person who last changed the schedule. It opens no issue, and stops no merge or release. To read the failed step:

```sh
gh run list --workflow weekly.yml
gh run view RUN_ID --log-failed
```

If all tests pass, the step "Build as a candidate does" shows the base image and the versions in its log. After a good check, a person decides if a candidate is necessary.

## Costs

- CI and the weekly check have no switch. Each run uses up to 60 minutes. Each push to `main` has an independent CI run. A pull request update cancels the previous run for that pull request. In a public repository, GitHub does not charge for these minutes.
- A candidate uses up to 40 minutes: 5 for "Authorize", 25 for "Publish", and 10 for "Verify". Without `publish`, it is 20.
- A release uses up to 30 minutes. "Check" has 10 minutes. "Tag", "Verify", "Page" and "GitHub Release" each have 5. The check of the token uses up to 5.
- Candidates stay on Docker Hub. Never delete the candidates of a release before this release: they decide the next number. Never delete a release tag.

## Change the workflows

```sh
bash .github/scripts/test.sh
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
```

The first command uses stand-ins for GitHub, Docker and Docker Hub, and needs no token. Each action has a fixed commit. To update one, compare the commit with the tag in the repository of the action.
