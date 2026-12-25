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

# A new attempt of an old run keeps its old GITHUB_SHA. So only GitHub can say
# what main is now.
newest_main() {
  local answer
  answer=$(gh api --method GET "repos/$REPOSITORY/git/ref/heads/main") || refuse "GitHub does not show main."
  jq -ser 'if length == 1 and (.[0] | .ref == "refs/heads/main" and .object.type == "commit"
      and (.object.sha | test("\\A[0-9a-f]{40}\\z"))) then .[0].object.sha else error("not clear") end' <<<"$answer" 2>/dev/null \
    || refuse "The answer about main is not clear."
}

need_newest_main() {
  local newest
  newest=$(newest_main) || exit 1
  [[ $newest == "$GITHUB_SHA" ]] || refuse "Main has a different commit now. Start a new run."
}

# Main can move forward during the gates. So the first attempt also accepts a
# commit in the history of main. GitHub can repeat only the publish job, a long
# time after the authorization. So a new attempt needs the newest commit.
need_main_before_push() {
  local newest answer
  [[ ${GITHUB_RUN_ATTEMPT:-} == 1 ]] || { need_newest_main; return; }
  newest=$(newest_main) || exit 1
  [[ $newest != "$GITHUB_SHA" ]] || return 0
  answer=$(gh api --method GET "repos/$REPOSITORY/compare/$GITHUB_SHA...$newest") \
    || refuse "GitHub does not compare the commit with main."
  # The URL and the base prove that this is the answer to our question.
  answer=$(jq -ser --arg sha "$GITHUB_SHA" --arg path "/repos/$REPOSITORY/compare/$GITHUB_SHA...$newest" '
    if length != 1 then error("not clear") else .[0] end
    | if (.url | endswith($path) | not) or .base_commit.sha != $sha then error("not clear")
      elif .status == "ahead" and .behind_by == 0 and .merge_base_commit.sha == $sha
        and (.ahead_by | type == "number" and . > 0) then "history"
      elif (.status == "behind" or .status == "diverged") and .merge_base_commit.sha != $sha then "other"
      else error("not clear") end' <<<"$answer" 2>/dev/null) \
    || refuse "The comparison with main is not clear."
  [[ $answer == history ]] || refuse "The commit is not in the history of main."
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

# The release evidence of docs/versioning.md, as rows of a table. It runs the
# image without a network and without a token. A missing value is a refusal.
image_facts() { # image
  local config content rows
  config=$(docker image inspect "$1" | jq -er '.[0]
    | (.Created | capture("\\A(?<time>20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2})(\\.[0-9]+)?Z\\z").time) as $time
    | .Config.Labels as $labels
    | "| Build time (UTC) | \($time)Z |",
      "| Base image | postgres@\($labels["org.opencontainers.image.base.digest"]
        | select(test("\\Asha256:[0-9a-f]{64}\\z"))) |",
      "| Git revision | \($labels["org.opencontainers.image.revision"]) |"' 2>/dev/null) \
    || refuse "The image does not show its build time or its base image."
  # The variables expand in the container.
  # shellcheck disable=SC2016
  content=$(docker run --rm --network none --read-only --cap-drop ALL --entrypoint bash "$1" -euo pipefail -c '
    source /etc/os-release
    debian=$(cat /etc/debian_version)
    postgres=$(postgres --version)
    pgbackrest=$(pgbackrest version)
    packages=$(dpkg-query -W -f "\${db:Status-Status} \${Package} \${Version}\n" "postgresql-$PG_MAJOR-*" \
      | sed -n "s/^installed //p" | paste -sd, | sed "s/,/, /g")
    echo "| PostgreSQL | $postgres |"
    echo "| Debian | $PRETTY_NAME, $debian |"
    echo "| Extension packages | $packages |"
    echo "| pgBackRest | $pgbackrest |"') \
    || refuse "The image does not show its versions."
  rows=$config$'\n'$content
  [[ $(grep -cE '^\| [A-Za-z() ]+ \| [0-9A-Za-z][-+.:~@()/, 0-9A-Za-z]* \|$' <<<"$rows") == 7 && $(wc -l <<<"$rows") == 7 ]] \
    || refuse "The versions of the image are not clear."
  echo "$rows"
}
