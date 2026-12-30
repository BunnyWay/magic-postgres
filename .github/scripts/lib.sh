# shellcheck shell=bash
# Shared checks of the candidates and the releases. All images go to one public
# repository on Docker Hub, so each push is public immediately.
# Each unknown answer is a refusal.
# The filters of one_answer have variables of jq, and the constants are also for the other scripts:
# shellcheck disable=SC2016,SC2034
set -euo pipefail

readonly REPOSITORY=BunnyWay/magic-postgres
readonly IMAGE=bunnyway/magic-postgres
readonly REMOTE=docker.io/$IMAGE
# The name of the built image on the computer of the job. It is no address in a registry.
readonly LOCAL=magic-postgres-build
readonly GITHUB=https://github.com/$REPOSITORY
readonly HUB=https://hub.docker.com/v2
readonly HUB_REPOSITORY=$HUB/namespaces/${IMAGE%/*}/repositories/${IMAGE#*/}
# The token service of Docker. The rights that we ask for follow it.
readonly RIGHTS_URL="https://auth.docker.io/token?service=registry.docker.io&scope=repository:$IMAGE"
SCRIPTS=$(dirname "${BASH_SOURCE[0]}")
readonly SCRIPTS
readonly SUITE=full-suite
# Require both fields. A new owner of the same login has a different account ID.
# Only the protected publication jobs have the owner's approval for this exact list.
need_approved_authors() {
  local sum
  sum=$(printf '%s' "${SUITE_AUTHORS:-}" | sha256sum) || refuse "Cannot check the approved accounts."
  [[ ${sum%% *} == "${SUITE_APPROVAL:-}" ]] || refuse "The suite account list needs approval."
}

# The tags of docs/maintainers/versioning.md: 19.0-v2 is a release, and 19.0-v2.rc1 is its first candidate.
readonly RELEASE_TAG='[1-9][0-9]*\.[0-9]+-v[1-9][0-9]*'
readonly CANDIDATE_TAG=$RELEASE_TAG'\.rc[1-9][0-9]*'
readonly SHA256='sha256:[0-9a-f]{64}'

# The messages are fixed texts, also from a filter of jq. They never contain an input.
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

need_source() {
  need_commit
  [[ $(git -C "$SOURCE" rev-parse HEAD) == "$COMMIT" ]] || refuse "The source is from a different commit."
}

need_start() {
  [[ ${GITHUB_REPOSITORY:-} == "$REPOSITORY" ]] || refuse "This is a different repository."
  [[ ${GITHUB_EVENT_NAME:-} == workflow_dispatch ]] || refuse "Only a person can start this."
  [[ ${GITHUB_REF:-} == refs/heads/main ]] || refuse "Only main can start this."
}

need_run() {
  need_start
  need_commit
}

# Input: COMMIT, TAG, IMAGE_ID.
need_candidate_input() {
  need_run
  need_format "${TAG:-}" "$CANDIDATE_TAG" "The tag"
  need_format "${IMAGE_ID:-}" "$SHA256" "The image ID"
}

# Input: COMMIT, TAG, DIGEST.
need_release_input() {
  need_run
  need_format "${DIGEST:-}" "$SHA256" "The digest"
  need_format "${TAG:-}" "$RELEASE_TAG" "The tag"
}

# A question about the repository.
github() { gh api --method GET "repos/$REPOSITORY/$1"; }

# The headers and the body of a request with a secret come from a pipe, so no secret is
# in the list of processes.
ask() { curl -q -sS --fail --max-time 20 --retry 3 "$@"; }
bearer() { printf 'Authorization: Bearer %s\n' "$1"; }

# Exactly one JSON answer goes into the filter. No answer, or a second one, is an error.
one_answer() { # filter, options of jq
  jq -ser "${@:2}" "if length == 1 then .[0] else error(\"not clear\") end | $1" 2>/dev/null
}

# A new state can be visible a moment later.
wait_for() { # message of the refusal, command
  local try
  for try in 1 2 3 4 5 6; do
    if "${@:2}"; then return; fi
    [[ $try == 6 ]] || sleep "${VERIFY_PAUSE:-10}"
  done
  refuse "$1"
}

# Only a release needs this. "Internal", or two fields that do not agree, is not an
# answer that we know.
need_public_repository() {
  local answer
  answer=$(gh api "repos/$REPOSITORY") || refuse "GitHub does not show the repository."
  answer=$(one_answer 'if .full_name == $name and ([.private, .visibility] | IN([true, "private"], [false, "public"]))
      then .visibility else error("not clear") end' --arg name "$REPOSITORY" <<<"$answer") \
    || refuse "The answer about the repository is not clear."
  [[ $answer == public ]] || refuse "The repository is not public. A release needs a public repository."
}

# True if the commit is in the history of the branch. An unclear answer is a refusal, and not "false".
# Only GitHub can say what the branch is now: GITHUB_SHA is main at the start of the run.
in_history() { # branch, its name in a message
  local newest answer
  answer=$(github "git/ref/heads/$1") || refuse "GitHub does not show $2."
  newest=$(one_answer 'if .ref == $ref and .object.type == "commit" and (.object.sha | test("\\A[0-9a-f]{40}\\z"))
      then .object.sha else error("not clear") end' --arg ref "refs/heads/$1" <<<"$answer") \
    || refuse "The answer about $2 is not clear."
  [[ $newest != "$COMMIT" ]] || return 0
  answer=$(github "compare/$COMMIT...$newest") || refuse "GitHub does not compare the commit with $2."
  # The URL and the base prove that this is the answer to our question. A "no" for main
  # permits the branch of the release, so it needs the same clear proof as a "yes".
  answer=$(one_answer '
    def count: type == "number" and . > 0;
    if (.url | endswith($path) | not) or .base_commit.sha != $sha then error("not clear")
      elif .status == "ahead" and (.ahead_by | count) and .behind_by == 0 and .merge_base_commit.sha == $sha then "history"
      elif .status == "behind" and .ahead_by == 0 and (.behind_by | count) and .merge_base_commit.sha == $newest then "other"
      elif .status == "diverged" and (.ahead_by | count) and (.behind_by | count)
        and (.merge_base_commit.sha | test("\\A[0-9a-f]{40}\\z") and . != $sha and . != $newest) then "other"
      else error("not clear") end' --arg sha "$COMMIT" --arg newest "$newest" --arg path "/repos/$REPOSITORY/compare/$COMMIT...$newest" <<<"$answer") \
    || refuse "The comparison with $2 is not clear."
  [[ $answer == history ]]
}

# Merges continue during the full suite. So the commit can be behind its branch, but it
# must be in the history of main, or of the branch with the fixes of this release. A tag
# decides the number of this branch. BRANCH is for a build without a tag, and it can never
# disagree with a tag. Without both, only main counts.
# Input: TAG with a checked format, or nothing. BRANCH, or nothing.
need_history() {
  local branch=${BRANCH:-} tagged=${TAG:-}
  [[ -z $branch ]] || need_format "$branch" 'release/v[1-9][0-9]*' "The branch input"
  if [[ -n $tagged ]]; then
    tagged=${tagged#*-v}
    tagged=release/v${tagged%%.*}
    [[ -z $branch || $branch == "$tagged" ]] || refuse "The branch does not belong to the release of the tag."
    branch=$tagged
  fi
  if in_history main main; then return; fi
  [[ -n $branch ]] || refuse "The commit is not in the history of main."
  echo "The commit is not on main. So it must be on the branch of the release." >&2
  in_history "$branch" "the branch of the release" \
    || refuse "The commit is not in the history of main, and not in the history of the branch of the release."
}

# The proof of the full suite is a commit status. GitHub keeps all statuses, and
# gives the newest first. A new status gets a higher ID, so the ID proves the order.
need_full_suite() {
  local answer fingerprint
  one_answer 'type == "array" and length > 0 and length == (unique | length) and
    all(.[]; type == "string" and test("\\A[0-9a-f]{64}\\z"))' <<<"${SUITE_AUTHORS:-}" >/dev/null \
    || refuse "The suite account list is invalid."
  answer=$(github "commits/$COMMIT/statuses?per_page=100") \
    || refuse "GitHub does not show the statuses of the commit."
  answer=$(one_answer 'if type == "array" and all(.[]; (.url | type == "string") and (.context | type == "string")) then . else error("not clear") end
    | any(.[]; .url != $url) as $wrong
    | map(select(.context == $context))
    | if all(.[]; (.id | type == "number") and (.state | IN("success", "failure", "error", "pending")))
        and map(.id) == (map(.id) | unique | reverse) then . else error("not clear") end
    | if $wrong then "The status is for a different commit."
      elif length == 0 then "The commit has no proof of the full suite."
      elif (.[0].creator | (.login | type != "string" or length == 0) or
            (.id | type != "number" or . <= 0 or . >= 9007199254740992 or . != floor)) then error("author")
      elif .[0].state == "success" then .[0].creator | [.login,.id] | @json
      else "The full suite is not green for this commit." end' --arg context "$SUITE" \
    --arg url "https://api.github.com/repos/$REPOSITORY/statuses/$COMMIT" <<<"$answer") \
    || refuse "The answer about the full suite is not clear."
  [[ $answer == '['* ]] || refuse "$answer"
  fingerprint=$(sha256sum <<<"$answer") || refuse "Cannot check the suite account."
  one_answer 'index($key) != null' --arg key "${fingerprint%% *}" <<<"$SUITE_AUTHORS" >/dev/null \
    || refuse "The author of the full suite is not trusted."
}

# Read the reviewed file again before the tags. The image commit predates the tests.
need_live_results() {
  local path=docs/maintainers/live-$TAG.tsv request answer pinned=
  # A release links the record at the start of the run. A manual check needs only main.
  if [[ ${1:-} == pinned ]]; then
    pinned=$(git show "$GITHUB_SHA:docs/maintainers/live-$TAG.tsv") && [[ -n $pinned ]] \
      || refuse "The run starts without a live record."
  fi
  request="contents/$path?ref=refs/heads/main"
  answer=$(github "$request") || refuse "GitHub does not show the live record."
  answer=$(jq -ser --arg pinned "$pinned" --slurpfile reply /dev/stdin --arg url "https://api.github.com/repos/$REPOSITORY/$request" \
    --arg path "$path" --arg commit "$COMMIT" --arg digest "$DIGEST" \
    -f "$SCRIPTS/live.jq" "$SCRIPTS"/../../test/platform/live/tests/*.json <<<"$answer" 2>/dev/null) \
    || refuse "The live record is not clear."
  [[ $answer == pass ]] || refuse "$answer"
}

# A prefix can also match other tags, such as v10 for v1.
git_tag_state() {
  github "git/matching-refs/tags/$TAG" \
    | one_answer 'if type != "array" or any(.[]; .ref | type != "string") then error("refs") else map(select(.ref == $ref)) end
      | if length == 0 then "free"
        elif length == 1 and .[0].object.type == "commit" and .[0].object.sha == $commit then "same"
        else error("tag") end' --arg ref "refs/tags/$TAG" --arg commit "$COMMIT" \
    || refuse "GitHub must show a free Git tag or a tag at the image commit."
}

# Pin each link to the revision that supplies the text.
fixed_links() {
  local revision=${1:-$COMMIT}
  jq -Rse --arg files "$GITHUB/blob/$revision/" --arg images "https://raw.githubusercontent.com/$REPOSITORY/$revision/" \
    -f "$SCRIPTS/links.jq" 2>/dev/null
}

# All tags on Docker Hub, as a list of {tag, digest}. It needs no login.
# An empty list is an answer only if Docker Hub clearly counts zero tags. After a push,
# the count can stay too low for minutes. This hides no tag. A higher count is a refusal.
hub_tags() {
  local page=1 answer state='{"tags":[],"more":true}'
  while [[ $(jq .more <<<"$state") == true ]]; do
    answer=$(ask "$HUB_REPOSITORY/tags?page_size=100&page=$page") \
      || refuse "Docker Hub does not show the tags."
    state=$(one_answer '
      if type == "object" and has("next") and (.count | type == "number") and (.results | type == "array")
          and all(.results[]; (.name | type == "string") and (.digest | type == "string" and test("\\Asha256:[0-9a-f]{64}\\z")))
        then . else error("not clear") end
      | ($before.tags + [.results[] | {tag: .name, digest}]) as $tags
      | if ($tags | map(.tag) | length == (unique | length))
          and (if .next == null then ($tags | length) >= .count
            else (.next | type == "string") and (.results | length > 0) and ($tags | length) < .count end)
        then {tags: $tags, more: (.next != null)} else error("not clear") end' -c --argjson before "$state" <<<"$answer") \
      || refuse "The list of the tags is not clear."
    page=$((page + 1))
  done
  jq -c .tags <<<"$state"
}

# The names of all tags in the registry, as a list. It needs no login. This is a second
# source: the list of Docker Hub can miss a tag for a moment after a push. The registry
# does not know a repository that never had an image.
registry_tags() {
  local token answer
  token=$(ask "$RIGHTS_URL:pull" | jq -er '.token | strings' 2>/dev/null) || refuse "The token service of Docker does not answer."
  # An unknown repository is an HTTP error with an answer, so this request does not use "ask".
  answer=$(bearer "$token" \
    | curl -q -sS --max-time 20 --retry 3 -H @- "https://registry-1.docker.io/v2/$IMAGE/tags/list") || refuse "The registry does not show its tags."
  one_answer 'if type != "object" then error("not clear")
      elif .errors == null and .name == $name and (.tags | type == "array" and all(.[]; type == "string")) then .tags
      elif has("tags") == false and (.errors | length == 1 and .[0].code == "NAME_UNKNOWN" and .[0].detail.name == $name) then []
      else error("not clear") end' -c --arg name "$IMAGE" <<<"$answer" \
    || refuse "The list of the registry is not clear."
}

# The tags on Docker Hub decide which tag is next. Other tags do not count. The
# numbers do not depend on the version of PostgreSQL. With an empty list, only the
# first candidate of v1 is next. A release needs the digest of its last candidate. Its
# tag can exist with the same digest: then an earlier run stopped before the end.
# Both lists must have the same versions. If not, one of them is old, and the last
# candidate or release can be missing. Only TAG can differ: the caller asks for it.
# Limit: if both lists miss the same tag, they agree. A direct question needs the exact
# tag, so it finds the next candidate only with the same version of PostgreSQL. A person
# checks the rest: see "Old tag lists" in docs/maintainers/publishing.md.
# Input: TAG, and DIGEST for a release.
need_next_tag() {
  local existing names answer later
  existing=$(hub_tags) || exit 1
  names=$(registry_tags) || exit 1
  answer=$(one_answer '
    def parts: capture("\\A[1-9][0-9]*\\.[0-9]+-v(?<release>[1-9][0-9]*)(\\.rc(?<candidate>[1-9][0-9]*))?\\z")
      | map_values(if . then tonumber else null end);
    def versions: map(select(. != $tag and test("\\A[1-9][0-9]*\\.[0-9]+-v[1-9][0-9]*(\\.rc[1-9][0-9]*)?\\z"))) | unique;
    ($tag | parts) as $new
    | [.[] | select(.tag != $tag) | . + (.tag | parts)] as $others
    | ([$others[] | select(.candidate == null) | .release] | max // 0) as $released
    | ([$others[] | select(.release == $new.release and .candidate)] | max_by(.candidate)) as $last
    | if any(.[]; .tag == $tag and ($new.candidate or .digest != $digest)) then "The tag exists already."
      elif (map(.tag) | versions) != ($names | versions) then "Docker Hub and the registry do not show the same tags. Start the run again later."
      elif $new.release != $released + 1 or ($new.candidate and $new.candidate != ($last.candidate // 0) + 1) then "The number in the tag is not the next one."
      elif $new.candidate then "next"
      elif $last and $last.digest == $digest and $last.tag == "\($tag).rc\($last.candidate)" then "next before \($tag).rc\($last.candidate + 1)"
      else "This is not the last candidate of the release." end' --arg tag "$TAG" --arg digest "${DIGEST:-}" --argjson names "$names" <<<"$existing") \
    || refuse "The list of the tags is not clear."
  case $answer in
    next) ;;
    "next before "*) # If both lists are old, this finds the next candidate only with the same version of PostgreSQL.
      later=$(registry_digest "${answer#next before }") || exit 1
      [[ -z $later ]] || refuse "This is not the last candidate of the release."
      ;;
    *) refuse "$answer" ;;
  esac
}

# The digest of a tag in the registry, or nothing if the registry says that the tag is
# free. The list of Docker Hub can be a moment behind a push, and the registry is not.
registry_digest() { # tag
  local answer
  if answer=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$REMOTE:$1" 2>&1); then
    need_format "$answer" "$SHA256" "The digest in the registry"
    echo "$answer"
  else
    [[ $answer == *"$REMOTE:$1: not found" ]] || refuse "The registry does not say that the tag is free."
  fi
}

# True if the tag has the digest of the release. An unclear answer is a refusal, and not "false".
has_digest() { # tag
  local tagged
  tagged=$(registry_digest "$1") || exit 1
  [[ $tagged == "$DIGEST" ]]
}

# The ID of the folder with the workflow files. Equal IDs prove equal files.
workflow_files() { # full name of a branch, or a commit
  local answer
  answer=$(github "contents/.github?ref=$1") || refuse "GitHub does not show the workflow files."
  # The URL proves that this is the answer for this branch or commit.
  one_answer 'map(select(.name == "workflows"))
    | if length == 1 and .[0].type == "dir" and .[0].url == $url and (.[0].sha | test("\\A[0-9a-f]{40}\\z"))
      then .[0].sha else error("not clear") end' \
    --arg url "https://api.github.com/repos/$REPOSITORY/contents/.github/workflows?ref=$1" <<<"$answer" \
    || refuse "The answer about the workflow files is not clear."
}

# GitHub can refuse the token of a workflow if the commit adds or changes workflow files
# relative to main. Without this check, the image tags are public before that refusal.
# Input: BY_HAND is true if a person creates the Git tag and the GitHub Release.
need_same_workflows() {
  local newest image
  newest=$(workflow_files refs/heads/main) || exit 1
  image=$(workflow_files "$COMMIT") || exit 1
  [[ $newest != "$image" ]] || return 0
  local message="The workflow files of the commit differ from main. GitHub can refuse the Git tag and the GitHub Release."
  [[ ${BY_HAND:-} == true ]] || refuse "$message Read \"Different workflow files\" in docs/maintainers/publishing.md."
  echo "::warning::$message A person must create them by hand." >&2
}

# All conditions of a release that can change after the image exists. It sets "fixed"
# to the digest of the release tag, or to nothing if the tag is free.
# Input: GH_TOKEN, BY_HAND, and the values of need_release_input after their check.
need_release() {
  need_public_repository
  need_next_tag
  fixed=$(registry_digest "$TAG") || exit 1
  [[ -z $fixed || $fixed == "$DIGEST" ]] || refuse "The tag exists already, with a different digest."
  need_history
  need_same_workflows
  need_live_results pinned
  need_full_suite
}

# Both tags of a release, as a reader without a login sees them.
# Input: TAG, DIGEST.
need_release_tags() {
  local tag
  for tag in "$TAG" "${TAG%%.*}"; do
    wait_for "A tag of the release does not have the digest of the release. Do not use it." has_digest "$tag"
  done
}

need_secrets() {
  [[ -n ${DOCKERHUB_USERNAME:-} && -n ${DOCKERHUB_TOKEN:-} ]] || refuse "The environment docker-hub gives no user name or no token."
}

# A short session for the API of Docker Hub, which does not accept the token itself.
# Input: DOCKERHUB_USERNAME, DOCKERHUB_TOKEN.
hub_session() {
  jq -n '{identifier: env.DOCKERHUB_USERNAME, secret: env.DOCKERHUB_TOKEN}' \
    | ask -H 'Content-Type: application/json' --data @- "$HUB/auth/token" | jq -er '.access_token | strings' 2>/dev/null
}

# The login lives in a temporary folder, and only until the script ends.
# Input: DOCKERHUB_USERNAME, DOCKERHUB_TOKEN.
login() {
  need_secrets
  DOCKER_CONFIG=$(mktemp -d)
  export DOCKER_CONFIG
  trap 'rm -rf "$DOCKER_CONFIG"' EXIT
  docker login --username "$DOCKERHUB_USERNAME" --password-stdin <<<"$DOCKERHUB_TOKEN" >/dev/null 2>&1 \
    || refuse "Docker Hub refuses the login. A token of an organization needs the name of the organization as the user name."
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

# Runs a program of the image without a network, a token, or a right to write.
in_image() { # image, program, arguments
  docker run --rm --network none --read-only --cap-drop ALL --entrypoint "$2" "$1" "${@:3}"
}

# The release evidence of docs/maintainers/versioning.md, as rows of a table. A missing
# value is a refusal.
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
  content=$(in_image "$1" bash -euo pipefail -c '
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

# One line "NAME VERSION" for each package, sorted, and each name one time.
need_packages() { # list, name in a message
  if grep -qvE '^[a-z0-9][a-z0-9+.-]+ [0-9][-0-9A-Za-z.+:~]*$' <<<"$1" || [[ -n $(cut -d' ' -f1 <<<"$1" | uniq -d) ]] \
    || ! LC_ALL=C sort -c -k1,1 <<<"$1" 2>/dev/null; then
    refuse "$2 is not clear."
  fi
}

image_packages() { # image
  local list
  list=$(in_image "$1" dpkg-query -W -f '${db:Status-Status} ${Package} ${Version}\n' \
    | sed -n 's/^installed //p' | LC_ALL=C sort -k1,1) \
    || refuse "The image does not show its packages."
  need_packages "$list" "The package list of the image"
  echo "$list"
}

# The packages of the full suite for this commit, from the input. The first line has the commit.
# Input: COMMIT, PACKAGES.
suite_packages() {
  [[ ${PACKAGES:-} == "commit $COMMIT"$'\n'* ]] || refuse "The package list of the full suite is not for this commit."
  local list=${PACKAGES#*$'\n'}
  list=${list%$'\n'} # The file ends with a new line.
  need_packages "$list" "The package list of the full suite"
  echo "$list"
}

# Each package that is not the same in both lists, as a part of the summary.
package_differences() { # list of the full suite, list of the image
  local rows
  # The empty texts stop awk from comparing 6.4 and 6.40 as numbers.
  rows=$(LC_ALL=C join -a 1 -a 2 -e none -o 0,1.2,2.2 <(echo "$1") <(echo "$2") | awk '$2 "" != $3 "" {print "| " $1 " | " $2 " | " $3 " |"}')
  echo "### Packages"
  echo
  if [[ -z $rows ]]; then
    echo "All $(wc -l <<<"$2") packages are the same as in the full suite."
  else
    echo "Packages that are different from the full suite: $(wc -l <<<"$rows")"
    echo
    echo "| Package | Full suite | This image |"
    echo "|---|---|---|"
    echo "$rows"
  fi
}

# A beta or a release candidate of PostgreSQL has no point in its version.
need_version() { # facts of the image
  local version
  version=$(sed -nE 's/^\| PostgreSQL \| postgres \(PostgreSQL\) ([0-9]+\.[0-9]+) .*/\1/p' <<<"$1")
  [[ -n $version ]] || refuse "The image has no stable PostgreSQL version."
  [[ ${TAG%%-*} == "$version" ]] || refuse "The PostgreSQL version in the image is different from the tag."
}
