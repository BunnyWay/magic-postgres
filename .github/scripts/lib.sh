# shellcheck shell=bash
# Shared checks of the candidates and the release tags. The repository can be private
# or public. The package must be private. No function changes a visibility.
# Each unknown answer is a refusal.
set -euo pipefail

# The package stays private forever. A public release needs a different package,
# because a visibility applies to all versions of a package.
readonly PACKAGE=magic-postgres-candidate
readonly REPOSITORY=BunnyWay/magic-postgres
readonly OWNER=${REPOSITORY%%/*}
readonly REMOTE=ghcr.io/${OWNER,,}/$PACKAGE
readonly SUITE=factory/full-suite

# The tags of docs/maintainers/versioning.md: 19.0-v2 is a release, and 19.0-v2.rc1 is its first candidate.
readonly RELEASE_TAG='[1-9][0-9]*\.[0-9]+-v[1-9][0-9]*'
# shellcheck disable=SC2034 # The other scripts use it.
readonly CANDIDATE_TAG=$RELEASE_TAG'\.rc[1-9][0-9]*'

# The messages are fixed texts. They never contain an input.
refuse() {
  echo "::error::$1" >&2
  exit 1
}

need_format() { # value, pattern, name
  [[ $1 =~ ^$2$ ]] || refuse "$3 has a wrong format."
}

# The commit of the image. GITHUB_SHA is a different one: the commit of the scripts.
need_commit() {
  need_format "${COMMIT:-}" '[0-9a-f]{40}' "The commit input"
}

need_run() {
  [[ ${GITHUB_REPOSITORY:-} == "$REPOSITORY" ]] || refuse "This is a different repository."
  [[ ${GITHUB_EVENT_NAME:-} == workflow_dispatch ]] || refuse "Only a person can start this."
  [[ ${GITHUB_REF:-} == refs/heads/main ]] || refuse "Only main can start this."
  need_commit
}

need_switch() {
  [[ ${PUBLISH_SWITCH:-} == enabled ]] || refuse "Publication is off. See docs/maintainers/private-release.md."
}

# The repository can be private or public. "Internal", or two fields that do not
# agree, is not an answer that we know.
need_known_repository() {
  local answer
  answer=$(gh api "repos/$REPOSITORY") || refuse "GitHub does not show the repository."
  jq -se --arg name "$REPOSITORY" 'length == 1 and (.[0] | .full_name == $name
      and ([.private, .visibility] | IN([true, "private"], [false, "public"])))' <<<"$answer" >/dev/null 2>&1 \
    || refuse "The answer about the repository is not clear."
  visibility=$(jq -r .visibility <<<"$answer")
}

# Only GitHub can say what main is now: GITHUB_SHA is main at the start of the run.
newest_main() {
  local answer
  answer=$(gh api --method GET "repos/$REPOSITORY/git/ref/heads/main") || refuse "GitHub does not show main."
  jq -ser 'if length == 1 and (.[0] | .ref == "refs/heads/main" and .object.type == "commit"
      and (.object.sha | test("\\A[0-9a-f]{40}\\z"))) then .[0].object.sha else error("not clear") end' <<<"$answer" 2>/dev/null \
    || refuse "The answer about main is not clear."
}

# Merges continue during the full suite. So the commit can be behind main, but
# it must be in the history of main.
need_main_history() {
  local newest answer
  newest=$(newest_main) || exit 1
  [[ $newest != "$COMMIT" ]] || return 0
  answer=$(gh api --method GET "repos/$REPOSITORY/compare/$COMMIT...$newest") \
    || refuse "GitHub does not compare the commit with main."
  # The URL and the base prove that this is the answer to our question.
  answer=$(jq -ser --arg sha "$COMMIT" --arg path "/repos/$REPOSITORY/compare/$COMMIT...$newest" '
    if length != 1 then error("not clear") else .[0] end
    | if (.url | endswith($path) | not) or .base_commit.sha != $sha then error("not clear")
      elif .status == "ahead" and .behind_by == 0 and .merge_base_commit.sha == $sha
        and (.ahead_by | type == "number" and . > 0) then "history"
      elif (.status == "behind" or .status == "diverged") and .merge_base_commit.sha != $sha then "other"
      else error("not clear") end' <<<"$answer" 2>/dev/null) \
    || refuse "The comparison with main is not clear."
  [[ $answer == history ]] || refuse "The commit is not in the history of main."
}

# The proof of the full suite is a commit status. GitHub keeps all statuses, and
# gives the newest first. A new status gets a higher ID, so the ID proves the order.
need_full_suite() {
  local answer
  answer=$(gh api --method GET "repos/$REPOSITORY/commits/$COMMIT/statuses?per_page=100") \
    || refuse "GitHub does not show the statuses of the commit."
  answer=$(jq -ser --arg context "$SUITE" --arg path "/repos/$REPOSITORY/statuses/$COMMIT" '
    if length == 1 and (.[0] | type == "array") then .[0] else error("not clear") end
    | if all(.[]; (.url | endswith($path)) and (.context | type == "string")) then . else error("not clear") end
    | map(select(.context == $context))
    | if all(.[]; (.id | type == "number") and (.state | IN("success", "failure", "error", "pending")))
        and map(.id) == (map(.id) | unique | reverse) then . else error("not clear") end
    | if length == 0 then "none" else .[0].state end' <<<"$answer" 2>/dev/null) \
    || refuse "The answer about the full suite is not clear."
  [[ $answer != none ]] || refuse "The commit has no proof of the full suite."
  [[ $answer == success ]] || refuse "The full suite is not green for this commit."
}

# A push can create a package, and nobody can prove its visibility before that.
# So the package must exist.
# GitHub shows the field "repository" to a person, but not to the token of a
# workflow. Without the field, the link is not proven. Proven is: the token
# of this private repository can read this private package of the owner.
need_private_package() {
  local answer field code
  need_known_repository
  # GitHub: if a public repository has access to a private package, its forks can have
  # it too. So a public repository only builds, and never uses this package.
  [[ $visibility == private ]] || refuse "A public repository cannot use the private package. See docs/maintainers/private-release.md."
  answer=$(gh api "orgs/$OWNER/packages/container/$PACKAGE") \
    || refuse "GitHub does not show the package. Do the bootstrap in docs/maintainers/private-release.md."
  # It prints the name of the first wrong field, and never a value.
  field=$(jq -ser --arg name "$PACKAGE" --arg repository "$REPOSITORY" --arg owner "$OWNER" '
    if length == 1 and (.[0] | type == "object") then .[0] else error("not clear") end
    | if .name != $name then "name"
      elif .package_type != "container" then "package_type"
      elif .visibility != "private" then "visibility"
      elif .owner.login != $owner then "owner.login"
      elif has("repository") | not then "none"
      elif .repository.full_name != $repository then "repository.full_name"
      elif .repository.private != true then "repository.private"
      else "none" end' <<<"$answer" 2>/dev/null) \
    || refuse "The answer about the package is not clear."
  [[ $field == none ]] || refuse "This is not the private package of this repository. Wrong field: $field."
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

# The tags in the package decide which tag is next. Other tags do not count. The
# numbers do not depend on the version of PostgreSQL. A release needs the digest
# of its last candidate.
# Input: TAG, and DIGEST for a release.
need_next_tag() {
  local existing answer
  existing=$(versions) || refuse "GitHub does not show the versions of the package."
  # The package is never empty, so an empty list is not an answer.
  answer=$(jq -ser --arg tag "$TAG" --arg digest "${DIGEST:-}" '
    def parts: capture("\\A[1-9][0-9]*\\.[0-9]+-v(?<release>[1-9][0-9]*)(\\.rc(?<candidate>[1-9][0-9]*))?\\z")
      | map_values(if . then tonumber else null end);
    if length > 0 and all(.[]; (.digest | type == "string") and (.tags | type == "array" and all(.[]; type == "string")))
      and (map(.digest) | length == (unique | length)) then . else error("not clear") end
    | ($tag | parts) as $new
    | [.[] | .digest as $digest | .tags[] | {tag: ., digest: $digest} + parts] as $known
    | ([$known[] | select(.candidate == null) | .release] | max // 0) as $released
    | ([$known[] | select(.release == $new.release and .candidate)] | max_by(.candidate)) as $last
    | if any(.[]; .tags | index($tag)) then "taken"
      elif $new.release != $released + 1 then "number"
      elif $new.candidate then if $new.candidate == ($last.candidate // 0) + 1 then "next" else "number" end
      elif $last and $last.digest == $digest and $last.tag == "\($tag).rc\($last.candidate)" then "next"
      else "candidate" end' <<<"$existing" 2>/dev/null) \
    || refuse "The list of the versions is not clear."
  case $answer in
    next) ;;
    taken) refuse "The tag exists already." ;;
    number) refuse "The number in the tag is not the next one." ;;
    *) refuse "This is not the last candidate of the release." ;;
  esac
}

# The list can be a moment behind a push, so the registry must also say that the
# tag is free. It needs the login.
need_free_tag() {
  local answer
  if answer=$(docker buildx imagetools inspect "$REMOTE:$TAG" 2>&1); then refuse "The tag exists already."; fi
  [[ $answer == *"$REMOTE:$TAG: not found" ]] || refuse "The registry does not say that the tag is free."
}

# All conditions of a release tag that can change after the image exists.
# Input: COMMIT, DIGEST, TAG, PUBLISH_SWITCH, GH_TOKEN.
need_release() {
  need_run
  need_switch
  need_format "${DIGEST:-}" 'sha256:[0-9a-f]{64}' "The digest"
  need_format "${TAG:-}" "$RELEASE_TAG" "The tag"
  need_private_package
  need_next_tag
  need_main_history
  need_full_suite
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
    || refuse "This is not the image of the build."
  need_revision "$1"
}

need_revision() { # image
  [[ $(docker image inspect --format '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$1") == "$COMMIT" ]] \
    || refuse "The image is from a different commit."
}

# The release evidence of docs/maintainers/versioning.md, as rows of a table. It runs the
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

# A beta or a release candidate of PostgreSQL has no point in its version.
need_version() { # facts of the image
  local version
  version=$(sed -nE 's/^\| PostgreSQL \| postgres \(PostgreSQL\) ([0-9]+\.[0-9]+) .*/\1/p' <<<"$1")
  [[ -n $version ]] || refuse "The image has no stable PostgreSQL version."
  [[ ${TAG%%-*} == "$version" ]] || refuse "The PostgreSQL version in the image is different from the tag."
}
