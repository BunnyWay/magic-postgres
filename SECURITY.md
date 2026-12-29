# Security policy

We, the maintainers of [this repository](https://github.com/BunnyWay/magic-postgres), maintain Magic Postgres. It is currently an unofficial bunny.net project.
Our maintenance is not official bunny.net support, and we promise no response time.

## Report a vulnerability

**Do not report a vulnerability in a public issue, discussion, or pull request.** Use the private form on GitHub:

1. Sign in to GitHub. You need an account.
2. Open the [private report form](https://github.com/BunnyWay/magic-postgres/security/advisories/new). You can also select **Report a vulnerability** on the **Security and quality** tab of the repository.
3. Describe the problem, and submit the report. The discussion of the report stays private there.

Send this information:

- The tag or the digest of the image
- What an attacker can do, and which access they need first
- The steps that show the problem, on a test database if possible
- The settings that matter, and the related log lines with their `MP` codes

Remove passwords, keys, addresses, and customer data first.

For a problem without a security risk, open a [public issue](https://github.com/BunnyWay/magic-postgres/issues).

## Get a fix

A fix comes as a new release image. We do not change the image of an earlier release.

Look for new releases in the [changelog](CHANGELOG.md), on [GitHub Releases](https://github.com/BunnyWay/magic-postgres/releases), and in the [tags on Docker Hub](https://hub.docker.com/r/bunnyway/magic-postgres/tags).
Read the changelog before you [update the image](docs/magic-containers.md#the-image).
