# shellcheck shell=bash
# Shared checks of the private release. No function changes a visibility.
# Each unknown answer is a refusal.
set -euo pipefail

# The package stays private forever. A public release needs a different package,
# because a visibility applies to all versions of a package.
readonly PACKAGE=magic-postgres-candidate
readonly REPOSITORY=BunnyWay/magic-postgres
readonly OWNER=${REPOSITORY%%/*}
readonly REMOTE=ghcr.io/${OWNER,,}/$PACKAGE

# The messages are fixed texts. They never contain an input.
refuse() {
  echo "::error::$1" >&2
  exit 1
}

need_format() { # value, pattern, name
  [[ $1 =~ ^$2$ ]] || refuse "$3 has a wrong format."
}

need_run() {
  [[ ${GITHUB_REPOSITORY:-} == "$REPOSITORY" ]] || refuse "This is a different repository."
  [[ ${GITHUB_EVENT_NAME:-} == workflow_dispatch ]] || refuse "Only a person can start this."
  [[ ${GITHUB_REF:-} == refs/heads/main ]] || refuse "Only main can become a candidate."
  need_format "${GITHUB_SHA:-}" '[0-9a-f]{40}' "The commit"
}

need_switch() {
  [[ ${PUBLISH_SWITCH:-} == enabled ]] || refuse "Publication is off. See docs/private-release.md."
}

need_private_repository() {
  local answer
  answer=$(gh api "repos/$REPOSITORY") || refuse "GitHub does not show the repository."
  jq -e --arg name "$REPOSITORY" \
    '.full_name == $name and .private == true and .visibility == "private"' <<<"$answer" >/dev/null \
    || refuse "The repository is not private."
}

# A push can create a package, and nobody can prove its visibility before that.
# So the package must exist.
need_private_package() {
  local answer code
  need_private_repository
  answer=$(gh api "orgs/$OWNER/packages/container/$PACKAGE") \
    || refuse "GitHub does not show the package. Do the bootstrap in docs/private-release.md."
  jq -e --arg name "$PACKAGE" --arg repository "$REPOSITORY" --arg owner "$OWNER" \
    '.name == $name and .package_type == "container" and .visibility == "private"
      and .owner.login == $owner
      and .repository.full_name == $repository and .repository.private == true' <<<"$answer" >/dev/null \
    || refuse "The package is not private, or it has no link to this repository."
  # The second source: the registry itself, without a login.
  code=$(curl -q -sS --max-time 20 --retry 3 -o /dev/null -w '%{http_code}' \
    "https://ghcr.io/token?service=ghcr.io&scope=repository:${REMOTE#ghcr.io/}:pull") \
    || refuse "The registry does not answer."
  [[ $code == 401 || $code == 403 ]] || refuse "The registry does not refuse an anonymous reader."
}

# One JSON object for each version of the package.
versions() {
  gh api --paginate "orgs/$OWNER/packages/container/$PACKAGE/versions?per_page=100" \
    --jq '.[] | {digest: .name, tags: .metadata.container.tags}'
}

# The login lives in a temporary folder, and only until the script ends.
login() {
  DOCKER_CONFIG=$(mktemp -d)
  export DOCKER_CONFIG
  trap 'rm -rf "$DOCKER_CONFIG"' EXIT
  docker login ghcr.io --username "$GITHUB_ACTOR" --password-stdin <<<"$GH_TOKEN" >/dev/null 2>&1 \
    || refuse "The registry refuses the login."
}

need_image() { # image
  [[ $(docker image inspect --format '{{.Id}}' "$1") == "$IMAGE_ID" ]] \
    || refuse "This is not the image that passed the gates."
  [[ $(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$1") == "$GITHUB_SHA" ]] \
    || refuse "The image is from a different commit."
}
