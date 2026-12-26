# Private release

A person can push an image of a tested commit to a private package on GitHub. Nothing publishes automatically, and no workflow makes something public. A canary publish does not approve a release; see [Private release gates and test evidence](release-gates.md) for the required platform tests and promotion checklist, and [Image versioning](versioning.md) for the release tags.

**The regular candidate workflow is not enabled.** The one-off private bootstrap and canary workflows have run; see [Setup](#setup) and the [canary evidence](release-gates.md#evidence-ledger).

## Workflows

| Workflow | Starts | Can push |
|---|---|---|
| CI | Each pull request and push to `main`, once `CI_CHECK=enabled` | No |
| Private candidate | A person, from `main` | Only with `publish`, and only when publication is on |
| Private release tag | A person, from `main` | No image. It gives [a tag](#give-a-release-tag) to an existing digest, and only when its switch is on |
| Weekly check | Each Tuesday, but [off by default](#weekly-check) | No |

CI and the weekly check run the gates: the workflow tests, `go vet`, all tests of the repository, and the build of a candidate. "Private candidate" runs no gates: the full suite runs before it, on the test host. Only the fast Go tests in the Dockerfile run again.

No workflow uses a stored secret, a bunny.net key, or a real storage zone.

## Make a candidate

1. Run the full suite on one commit of `main`.
2. Write the result as a commit status. Use `state=failure` if the suite is red.

   ```sh
   gh api --method POST repos/BunnyWay/magic-postgres/statuses/FULL_SHA \
     -f state=success -f context=factory/full-suite -f description="Full suite passed"
   ```

3. Read the statuses. The first line is the newest one, and it must be `success`.

   ```sh
   gh api "repos/BunnyWay/magic-postgres/commits/FULL_SHA/statuses?per_page=100" \
     --jq '.[] | select(.context == "factory/full-suite") | [.created_at, .state] | @tsv'
   ```

4. Find the [next tag](versioning.md#tags). This shows all tags of the package:

   ```sh
   gh api --paginate "orgs/BunnyWay/packages/container/magic-postgres-candidate/versions?per_page=100" \
     --jq '.[].metadata.container.tags[]'
   ```

5. Start the run with the same commit.

   ```sh
   gh workflow run candidate.yml --ref main -f commit=FULL_SHA -f publish=true -f tag=19.0-v1.rc1
   ```

Without `publish=true`, the run only builds the image. It needs the status, but no tag.

The workflow refuses the tag in these cases:

- It does not have the form of a candidate.
- It exists already, in the list of GitHub or in the registry.
- Its number is not the next one after the tags of the package. A tag from before the numbers does not count.
- The image has a different version of PostgreSQL.

`main` can move forward after the full suite. The workflow asks GitHub two times, at the authorization and directly before the push:

- The commit is the newest commit of `main`, or it is in the history of `main`.
- The newest status `factory/full-suite` of the commit is `success`.

The rules are the same for each attempt. An error or an unclear answer is a refusal. A later failed status stops a push that did not start.

The run starts on `main`, so the workflow and its scripts come from `main`. Only the source of the image comes from the commit. The label and the checks use the commit.

| Job | Rights | Work |
|---|---|---|
| Authorize | Read | Checks the input, the tag, the history of `main`, the full suite, the repository, and the package |
| Build | Read the code | Builds the commit, reads the release evidence, compares the PostgreSQL version with the tag, and exports the image |
| Publish | Push packages, read statuses | Checks the privacy, the tag, `main` and the full suite again, and pushes the exported file. Builds nothing. |
| Verify | Read | Downloads the digest on a new computer, compares it with the built image, and shows the release evidence |

**Use only the digest from the summary of "Verify".** If this job fails, do not use the image.

The summary also shows the release evidence from the downloaded image:

| Value | Source |
|---|---|
| UTC build time | The creation time in the image. It is the time of the newest layer, so a build from a cache shows the time of the first build. |
| Base image digest, Git revision | Labels. The job "Build" writes them. |
| PostgreSQL, Debian, pgBackRest, extension packages | The programs and the package list in the image. They run without a network and without a token. |

A missing value is a failure. The job "Build" reads the same values before the push.

**The full suite tests the commit, and not this image file.** The build on GitHub uses the newest base image and Debian packages, so they can be different from the versions in the full suite. Compare the evidence with the image of the full suite.

**After a push, a new attempt refuses the same tag.** If "Verify" failed, start a new run with the next number. The workflow never moves a tag, and never writes `latest` or a release tag. GitHub does not lock tags, so a person can still move one. A digest cannot change.

## Give a release tag

**A tag is not a public release.** The image stays in the private package. The workflow only gives the digest of the last candidate its release tag from [Image versioning](versioning.md).

The owner decides on a release, after all [release gates](release-gates.md) have evidence for this digest. The workflow cannot check the live tests.

Take the values from the summary of "Verify" of the candidate:

```sh
gh workflow run release.yml --ref main \
  -f commit=FULL_SHA -f digest=sha256:DIGEST -f tag=19.0-v1
```

The tag is the tag of the last candidate, without `.rc` and its number.

| Job | Rights | Work |
|---|---|---|
| Check | Read | Checks the conditions below, downloads the digest, and compares the commit and the PostgreSQL version with the image |
| Tag | Write packages | Checks the conditions again, writes the tag, reads its digest from the registry, and checks the privacy again |

The conditions:

- The variable `PRIVATE_RELEASE_TAG` is `enabled`. This is not the switch of the candidates.
- The repository and the package are private, with the same checks as for a [candidate](#privacy).
- The tag does not exist, and its number is the next one.
- The digest is the last candidate of this release: `19.0-v1` needs the digest of the newest `19.0-v1.rc…`.
- The commit is in the history of `main`, and its newest status `factory/full-suite` is `success`.

An error or an unclear answer is a refusal. The workflow builds nothing, runs no tests, and writes no `latest` and no major tag.

**Use the tag only if the job "Tag" is green**, and always together with its digest. If this job fails, look at the package before a new run: the tag can exist already. A new run then refuses it. GitHub does not lock tags, so a person can still move one.

## Privacy

A push happens only if all of these are true:

- GitHub says that the repository is private. "Internal" is not enough.
- The package exists, is private, and has the exact name, type and owner.
- If GitHub shows the repository of the package, it is this repository, and it is private.
- The registry refuses a reader without a login.
- The variable `PRIVATE_CANDIDATE_PUBLISH` is `enabled`.

GitHub does not show the repository of the package to a workflow. So a workflow does not prove the link. It proves that its own token can read the package. A person checks the link in [Setup](#setup), step 4.

If a field of the package is wrong, the error gives its name, but not its value.

An error or an unknown answer stops the workflow. No workflow changes a visibility.

**Never make `magic-postgres-candidate` public.** This publishes all candidates, and GitHub cannot undo it. A public release needs a different package.

What the workflow cannot prevent:

- A person with write access to the repository can change a workflow in a branch, and push to the package.
- An administrator can make the package public after the check.
- `main` can lose the commit, or the status can change, during the push. The last check is directly before it.
- A person with write access to the repository can write the status `factory/full-suite`. The workflow does not check who wrote it.
- A new attempt uses the scripts from the start of the run. A run from before these checks does not have them.
- If the repository becomes public, its old workflow logs also become public.

## Setup

**For this repository:** the private candidate package was initialized with an empty image and verified private by [GitHub Actions run 51656676760](https://github.com/BunnyWay/magic-postgres/actions/runs/51656676760). Do not repeat the bootstrap or create a personal publish token. This run did not publish the project image. The remaining release gates below still apply before shipping a candidate. For a Magic Containers pull, use a separate scoped read-only credential via Bunny’s private registry settings, never chat or a checked-in file.

An organization owner does steps 1 and 2. A repository administrator does the rest.

1. **Organization settings, Packages:** turn off the creation of public packages.
2. **Actions budget:** set a limit that stops the usage. Private repositories pay for minutes and storage above the plan.
3. **Create the package one time, with an empty image.** The first push decides the visibility, so it must not contain our code. Use a classic token with only `write:packages`, and delete the token after this step.

   ```sh
   cd "$(mktemp -d)"
   echo bootstrap > bootstrap
   printf 'FROM scratch\nCOPY bootstrap /\n' > Dockerfile
   docker build -t ghcr.io/bunnyway/magic-postgres-candidate:bootstrap .
   docker login ghcr.io --username YOUR_USER
   docker push ghcr.io/bunnyway/magic-postgres-candidate:bootstrap
   docker logout ghcr.io
   ```

4. **Package settings:** confirm that the visibility is "Private". Connect the package to `BunnyWay/magic-postgres`, and give this repository the role "Write" under "Manage Actions access". If the package is not private, delete it, and stop.
5. **Environment `private-candidate`:** create it, and permit only `main`. Add reviewers if the plan has them: for private repositories, this needs GitHub Enterprise. If the environment does not exist, GitHub creates one without protection.
6. **Actions settings:** permit only actions from GitHub, and set the default token to read.
7. Run a [candidate](#make-a-candidate) without `publish`. It must pass.
8. **Turn publication on:**

   ```sh
   gh variable set PRIVATE_CANDIDATE_PUBLISH --body enabled
   ```

To turn publication off, delete the variable. This also stops a new attempt of an old run.

For a [release tag](#give-a-release-tag), the owner does two more steps:

1. **Environment `private-release`:** create it as in step 5.
2. Turn the switch on for the release, and delete it after the run:

   ```sh
   gh variable set PRIVATE_RELEASE_TAG --body enabled
   gh variable delete PRIVATE_RELEASE_TAG
   ```

## Weekly check

It builds the image with the newest base image and packages, and runs the gates. So it finds a bad update before a release.

It is off until a person sets a variable. A skipped run uses no minutes.

```sh
gh variable set WEEKLY_CHECK --body enabled
gh variable delete WEEKLY_CHECK
```

| Limit | Value |
|---|---|
| Runs | One each week, never two together, no automatic repeat |
| Time | 60 minutes for each run, so 300 minutes a month at most |
| Rights | Read the code. It has no right to push, and it keeps no image. |
| Failure | GitHub shows a failed run. Nothing else happens. |

Before you turn it on, look at the time of some CI runs, and set the budget in step 2. After a good check, a person decides if a candidate is necessary.

## Costs

- CI uses up to 60 minutes for each change. A newer change stops the older run.
- A candidate uses up to 40 minutes: 5 for "Authorize", 15 for "Build", 10 for "Publish", and 10 for "Verify". The build, push and download of the first canary took 3 minutes. With `publish`, the image stays for one day as a private artifact.
- A release tag uses up to 15 minutes: 10 for "Check" and 5 for "Tag".
- Old candidates stay in the package. Delete the candidates of a release by hand, but only after this release: before it, they decide the next number. Never delete a version with a release tag.

## Change the workflows

```sh
bash .github/scripts/test.sh
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
```

The first command uses stand-ins for GitHub and Docker, and needs no token. Each action has a fixed commit. To update one, compare the commit with the tag in the repository of the action.
