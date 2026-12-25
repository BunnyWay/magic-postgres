# Private release

A person can push a tested image to a private package on GitHub. Nothing publishes automatically, and no workflow makes something public. A canary publish does not approve a release; see [Private release gates and test evidence](release-gates.md) for the required platform tests and promotion checklist, and [Image versioning](versioning.md) for the release tags.

**The regular candidate workflow is not enabled.** The one-off private bootstrap and canary workflows have run; see [Setup](#setup) and the [canary evidence](release-gates.md#evidence-ledger).

## Workflows

| Workflow | Starts | Can push |
|---|---|---|
| CI | Each pull request and push to `main`, once `CI_CHECK=enabled` | No |
| Private candidate | A person, from `main` | Only with `publish`, and only when publication is on |
| Weekly check | Each Tuesday, but [off by default](#weekly-check) | No |

All of them run the same gates: the workflow tests, `go vet`, and all tests of the repository. No workflow uses a stored secret, a bunny.net key, or a real storage zone.

## Make a candidate

```sh
gh workflow run candidate.yml --ref main -f commit=FULL_SHA -f publish=true
```

Without `publish=true`, only the tests run.

The workflow asks GitHub for `main` two times:

| Time | Run | Accepted commit |
|---|---|---|
| Authorize | Each attempt | Only the newest commit of `main` |
| Directly before the push | First attempt | The newest commit, or a commit in the history of `main` |
| Directly before the push | New attempt | Only the newest commit |

So a merge to `main` during the gates does not stop the first attempt. An error or an unclear answer is a refusal. **If `main` moved, start a new run, and not a new attempt.** GitHub can repeat only the job "Publish", a long time after the authorization.

| Job | Rights | Work |
|---|---|---|
| Authorize | Read | Checks the person's input, the newest commit of `main`, the repository, and the package |
| Gates | Read the code | Runs all tests, compares the candidate with the tested image, and reads the release evidence |
| Publish | Push packages | Checks the privacy and `main` again, and pushes the tested file. Builds nothing. |
| Verify | Read | Downloads the digest on a new computer, compares it with the tested image, and shows the release evidence |

**Use only the digest from the summary of "Verify".** If this job fails, do not use the image.

The summary also shows the release evidence from the downloaded image:

| Value | Source |
|---|---|
| UTC build time | The creation time in the image. It is the time of the newest layer, so a build from a cache shows the time of the first build. |
| Base image digest, Git revision | Labels. The gates write them during the build. |
| PostgreSQL, Debian, pgBackRest, extension packages | The programs and the package list in the image. They run without a network and without a token. |

A missing value is a failure. The gates read the same values before the push.

Each attempt has its own tag: `candidate-COMMIT-RUN-ATTEMPT`. The workflow never moves a tag, and never writes `latest` or a version tag. GitHub does not lock tags, so a person can still move one. A digest cannot change.

## Privacy

A push happens only if all of these are true:

- GitHub says that the repository is private. "Internal" is not enough.
- The package exists, is private, and has a link to this repository.
- The registry refuses a reader without a login.
- The variable `PRIVATE_CANDIDATE_PUBLISH` is `enabled`.

An error or an unknown answer stops the workflow. No workflow changes a visibility.

**Never make `magic-postgres-candidate` public.** This publishes all candidates, and GitHub cannot undo it. A public release needs a different package.

What the workflow cannot prevent:

- A person with write access to the repository can change a workflow in a branch, and push to the package.
- An administrator can make the package public after the check.
- `main` can move, or lose the commit, during the push. The last check is directly before it.
- An old run uses the scripts of its own commit. A run from before this check does not have it.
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
7. Run a candidate without `publish`. It must pass.
8. **Turn publication on:**

   ```sh
   gh variable set PRIVATE_CANDIDATE_PUBLISH --body enabled
   ```

To turn publication off, delete the variable. This also stops a new attempt of an old run.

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
- A candidate uses up to 95 minutes. With `publish`, its image stays for one day as a private artifact.
- Old candidates stay in the package. Delete them by hand.

## Change the workflows

```sh
bash .github/scripts/test.sh
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
```

The first command uses stand-ins for GitHub and Docker, and needs no token. Each action has a fixed commit. To update one, compare the commit with the tag in the repository of the action.
