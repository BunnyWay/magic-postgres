# Private release

The workflows can build an image of a tested commit, push it to a private package on GitHub, and give it a release tag. The push and the release tag are off now. Nothing publishes automatically, and no workflow makes something public. A canary publish does not approve a release; see [Private release gates and test evidence](release-gates.md) for the required platform tests and promotion checklist, and [Image versioning](versioning.md) for the release tags.

**The repository can be private or public. The package `magic-postgres-candidate` is always private.** The workflows check the package before each push.

**This package gets no new images.** All new images go to the public repository `bunnyway/magic-postgres` on Docker Hub, also the candidates. The workflows below still have the old target. Until they have the new one, start "Private candidate" only without `publish`, and do not start "Private release tag". In a public repository, both refuse to use the package.

## Workflows

| Workflow | Starts | Can push |
|---|---|---|
| CI | Each pull request and push to `main`, once `CI_CHECK=enabled` | No |
| Private candidate | A person, from `main` | Only with `publish`, and only when publication is on |
| Private release tag | A person, from `main` | No image. It gives [a tag](#give-a-release-tag) to an existing digest, and only when its switch is on |
| Weekly check | Each Tuesday, but [off by default](#weekly-check) | No |

CI and the weekly check run the gates: the workflow tests, `go vet`, all tests of the repository, and the build of a candidate. "Private candidate" runs no gates: the full suite runs before it, on the test host. Only the fast Go tests in the Dockerfile run again.

No workflow uses a bunny.net key, or a real storage zone. They use no stored secret.

### Pull requests from forks

A fork can change each file in its pull request, also the workflows. So the limits come from GitHub, and not only from our files: the token of such a run can only read, and it gets no secrets.

| Workflow | A fork can start it | Rights | Why it is safe |
|---|---|---|---|
| CI, with the gates | Yes, with a pull request | Read the code | No secret, environment, artifact, or cache. It runs on a computer of GitHub. |
| Private candidate, Private release tag | No | Write packages | Only a person with write access can start them, and only from `main` of this repository. They have no secret. |
| Weekly check | No | Read the code | Only the schedule of `main` starts it. |

`.github/scripts/test.sh` has the list of the starts and rights of each workflow. A new workflow, a new start, or a new right fails it.

**A pull request can also add a workflow that asks for read access to packages.** GitHub gives forks this access if the public repository has it. So a public repository must have no access to the package, see [the step](#before-the-repository-becomes-public).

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

4. Start the run with the same commit. It builds the image, and pushes nothing.

   ```sh
   gh workflow run candidate.yml --ref main -f commit=FULL_SHA
   ```

**Publication stays off until the workflow has Docker Hub as its target.** The rest of this section describes what the workflow does, also with `publish`.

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
| Authorize | Read the code, the package, and the statuses. | Checks the input, the tag, the history of `main`, the full suite, the repository, and the package |
| Build, only without `publish` | Read the code | Builds the commit, and reads the release evidence |
| Publish, only with `publish` | Read the code and the statuses. Write packages. | Builds the commit, reads the release evidence, and compares the PostgreSQL version with the tag. Then checks the privacy, the tag, `main` and the full suite again, and pushes this image. The two checkout steps use the token to read the code, and do not keep it. The build step does not get it. The last step uses it to push. |
| Verify | Read the code and the package. | Downloads the digest on a new computer, compares it with the built image, and shows the release evidence |

**Use only the digest from the summary of "Verify".** If this job fails, do not use the image.

The summary also shows the release evidence from the downloaded image:

| Value | Source |
|---|---|
| UTC build time | The creation time in the image. It is the time of the newest layer, so a build from a cache shows the time of the first build. |
| Base image digest, Git revision | Labels. The build writes them. |
| PostgreSQL, Debian, pgBackRest, extension packages | The programs and the package list in the image. They run without a network and without a token. |

A missing value is a failure. The build reads the same values before the push.

**The full suite tests the commit, and not this image file.** The build on GitHub uses the newest base image and Debian packages, so they can be different from the versions in the full suite. Compare the evidence with the image of the full suite.

**After a push, a new attempt refuses the same tag.** If "Verify" failed, only a new run with the next number can push again. The workflow never moves a tag, and never writes `latest` or a release tag. GitHub does not lock tags, so a person can still move one. A digest cannot change.

## Give a release tag

**Do not start this workflow now.** It still has the old package as its target. This section describes what it does.

**A tag is not a public release.** The image stays in the private package. The workflow only gives the digest of the last candidate its release tag from [Image versioning](versioning.md).

The owner decides on a release, after all [release gates](release-gates.md) have evidence for this digest. The workflow cannot check the live tests.

The inputs are the commit, the digest, and the tag. The commit and the digest come from the summary of "Verify" of the candidate. The tag is the tag of the last candidate, without `.rc` and its number.

| Job | Rights | Work |
|---|---|---|
| Check | Read the code, the package, and the statuses. | Checks the conditions below, downloads the digest, and compares the commit and the PostgreSQL version with the image |
| Tag | Read the code and the statuses. Write packages. | Checks the conditions again, writes the tag, reads its digest from the registry, and checks the privacy again |

The conditions:

- The variable `PRIVATE_RELEASE_TAG` is `enabled`. This is not the switch of the candidates.
- The package is private, with the same checks as for a [candidate](#privacy).
- The tag does not exist, and its number is the next one.
- The digest is the last candidate of this release: `19.0-v1` needs the digest of the newest `19.0-v1.rc…`.
- The commit is in the history of `main`, and its newest status `factory/full-suite` is `success`.

An error or an unclear answer is a refusal. The workflow builds nothing, runs no tests, and writes no `latest` and no major tag.

**Use the tag only if the job "Tag" is green**, and always together with its digest. If this job fails, look at the package before a new run: the tag can exist already. A new run then refuses it. GitHub does not lock tags, so a person can still move one.

## Privacy

A push happens only if all of these are true:

- GitHub clearly says that the repository is private. "Internal" is a refusal.
- The package exists, is private, and has the exact name, type and owner.
- If GitHub shows the repository of the package, it is this repository, and it is private.
- The registry refuses a reader without a login.
- The variable `PRIVATE_CANDIDATE_PUBLISH` is `enabled`.

GitHub does not show the repository of the package to a workflow. So a workflow does not prove the link. It proves that its own token can read the package. Only a person can see the link, in the settings of the package.

If a field of the package is wrong, the error gives its name, but not its value.

An error or an unknown answer stops the workflow. No workflow changes a visibility.

**Never make `magic-postgres-candidate` public.** This publishes all candidates, and GitHub cannot undo it. A public release needs a different package.

What the workflow cannot prevent:

- While the repository has access to the package, a person with write access to the repository can change a workflow in a branch, and push to the package.
- An administrator can make the package public, or give the repository access to it, after the check.
- `main` can lose the commit, or the status can change, during the push. The last check is directly before it.
- A person with write access to the repository can write the status `factory/full-suite`. The workflow does not check who wrote it.
- A new attempt uses the scripts from the start of the run. A run from before these checks does not have them.
- If the repository becomes public, its workflow logs, summaries, and artifacts also become public, with the old ones. No workflow makes an artifact, because each person with a GitHub account can download it. So the image goes only to the private package.

## Setup

**For this repository:** the package exists, and [GitHub Actions run 51656676760](https://github.com/BunnyWay/magic-postgres/actions/runs/51656676760) verified that it is private. Do not repeat the bootstrap, and do not create a personal publish token. For a Magic Containers pull, use a separate scoped read-only credential via Bunny’s private registry settings, never chat or a checked-in file.

An organization owner does steps 1 and 2. A repository administrator does the rest.

1. **Organization settings, Packages:** turn off the creation of public packages.
2. **Actions budget:** set a limit that stops the usage. A private repository pays for minutes and storage above the plan.
3. **Package settings:** confirm that the visibility of `magic-postgres-candidate` is "Private". Push nothing to it.
4. **Environment `private-candidate`:** create it, and permit only `main`. Add reviewers if the plan has them: for private repositories, this needs GitHub Enterprise. If the environment does not exist, GitHub creates one without protection.
5. **Actions settings:** permit only actions from GitHub, and set the default token to read. For a public repository, also require an approval for the workflows of all external contributors.
6. Run a [candidate](#make-a-candidate). It must pass.

Do not set the variable `PRIVATE_CANDIDATE_PUBLISH`. To turn publication off, delete the variable. This also stops a new attempt of an old run.

### Before the repository becomes public

**Do this step before the opening.** If not, a workflow of a fork can download the old candidates.

**Package settings:** remove this repository under "Manage Actions access", and turn off "Inherit access from repository". Do the same for Codespaces. The package stays private.

This needs no new account, no token, no new environment, and no push to the package.

In a public repository, "Private candidate" still builds a commit without `publish`. Each run that needs the package is a refusal, also before this step is done.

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
- A candidate uses up to 40 minutes: 5 for "Authorize", 25 for "Publish", and 10 for "Verify". Without `publish`, it is 20. The build, push and download of the first canary took 3 minutes.
- A release tag uses up to 15 minutes: 10 for "Check" and 5 for "Tag".
- Old candidates stay in the package. Delete the candidates of a release by hand, but only after this release: before it, they decide the next number. Never delete a version with a release tag.

## Change the workflows

```sh
bash .github/scripts/test.sh
go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.12
```

The first command uses stand-ins for GitHub and Docker, and needs no token. Each action has a fixed commit. To update one, compare the commit with the tag in the repository of the action.
