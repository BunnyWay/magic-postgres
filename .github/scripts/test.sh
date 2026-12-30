#!/usr/bin/env bash
# Tests the release scripts and the rules of the workflows. It replaces gh,
# docker, curl, git, and go with local stand-ins, so it needs no network and no token.
# The bodies of the stand-ins expand later, on purpose:
# shellcheck disable=SC2016
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

# The groups do not depend on each other, so they run at the same time.
if [[ $# == 0 ]]; then
  printf '%s\n' release-tag release-page release-check release-github publish authorize verify build check workflows | xargs -P 4 -n 1 bash ./test.sh || exit 1
  echo "The release scripts and workflows are correct."
  exit
fi
group=$1

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
stand_in() { printf '#!/usr/bin/env bash\necho "%s $*" >>"$CALLS"\n%s\n' "$1" "$2" >"$work/bin/$1" && chmod +x "$work/bin/$1"; }

# Main and the statuses live in files, so they can change during a script.
stand_in gh '
case "$*" in
  "api --method GET repos/BunnyWay/magic-postgres/git/ref/heads/main") cat "$MAIN"; [[ $MAIN_FAILS == no ]] ;;
  "api --method GET repos/BunnyWay/magic-postgres/compare/$COMMIT...$NEXT") printf "%s" "$COMPARE_ANSWER"; [[ $COMPARE_FAILS == no ]] ;;
  "api --method GET repos/BunnyWay/magic-postgres/git/ref/heads/release/v1") [[ $RELEASE != missing ]] && printf "%s" "$RELEASE" ;;
  "api --method GET repos/BunnyWay/magic-postgres/compare/$COMMIT...$RELEASE_NEXT") [[ $RELEASE_COMPARE != fails ]] && printf "%s" "$RELEASE_COMPARE" ;;
  "api --method GET repos/BunnyWay/magic-postgres/commits/$COMMIT/statuses?per_page=100") cat "$STATUSES"; [[ $STATUSES_FAIL == no ]] ;;
  "api --method GET repos/BunnyWay/magic-postgres/contents/docs/maintainers/live-$TAG.tsv?ref=refs/heads/main")
    [[ $LIVE != missing ]] || exit 9
    path=docs/maintainers/live-$TAG.tsv
    jq -n --arg url "https://api.github.com/${4%main}$LIVE_REF" --arg path "$path" --arg content "$(printf "%s\n" "$LIVE" | base64)" \
      "{type: \"file\", path: \$path, url: \$url, encoding: \"base64\", content: \$content}" ;;
  "api --method GET repos/BunnyWay/magic-postgres/contents/.github?ref=refs/heads/main") [[ $MAIN_WORKFLOWS != fails ]] && printf "%s" "$MAIN_WORKFLOWS" ;;
  "api --method GET repos/BunnyWay/magic-postgres/contents/.github?ref=$COMMIT") [[ $IMAGE_WORKFLOWS != fails ]] && printf "%s" "$IMAGE_WORKFLOWS" ;;
  "api --method GET repos/BunnyWay/magic-postgres/git/matching-refs/tags/$TAG")
    if [[ -f $HOME/ref ]]; then cat "$HOME/ref"; else echo "[]"; fi ;;
  "api --paginate repos/BunnyWay/magic-postgres/releases?per_page=100")
    if [[ -f $HOME/releases ]]; then cat "$HOME/releases"; else echo "[]"; fi ;;
  "api --method POST repos/BunnyWay/magic-postgres/git/refs -f ref=refs/tags/$TAG -f sha=$COMMIT")
    [[ ! -e $HOME/ref ]] || exit 9
    echo "[{\"ref\":\"refs/tags/$TAG\",\"object\":{\"type\":\"commit\",\"sha\":\"$COMMIT\"}}]" >"$HOME/ref" ;;
  "api --method POST repos/BunnyWay/magic-postgres/releases -f tag_name=$TAG -f target_commitish=$COMMIT -f name=$TAG -F body=@-")
    [[ -e $HOME/ref && ! -e $HOME/releases ]] || exit 9
    jq -Rs --arg tag "$TAG" "[{tag_name: \$tag, body: ., draft: false, prerelease: false, assets: []}]" >"$HOME/releases" ;;
  *"/git/"* | *"/compare/"* | *"/commits/"*) exit 9 ;;
  "api repos/BunnyWay/magic-postgres") [[ $REPOSITORY_ANSWER != none ]] && printf "%s" "$REPOSITORY_ANSWER" ;;
  *) exit 9 ;;
esac'
# Docker Hub: the list of the tags, the token service, and the API. The secrets come from the input.
stand_in curl '
name=bunnyway/magic-postgres hub=https://hub.docker.com/v2
repository=$hub/namespaces/bunnyway/repositories/magic-postgres
[[ $HUB_FAILS != yes ]] || exit 22
case "${*: -1}" in
  "$repository/tags?page_size=100&page=1") printf "%s" "$TAGS" ;;
  "$repository/tags?page_size=100&page=2") printf "%s" "$TAGS_2" ;;
  "https://auth.docker.io/token?service=registry.docker.io&scope=repository:$name:pull,push")
    [[ $(cat) == "Authorization: Basic $(printf %s "$DOCKERHUB_USERNAME:$DOCKERHUB_TOKEN" | base64 -w0)" && $HUB_FAILS != rights ]] || exit 22
    printf "%s" "$RIGHTS" ;;
  "https://auth.docker.io/token?service=registry.docker.io&scope=repository:$name:pull")
    [[ $HUB_FAILS != token ]] || exit 22
    echo "{\"token\":\"reader-for-tests\"}" ;;
  https://registry-1.docker.io/v2/$name/tags/list)
    [[ $(cat) == "Authorization: Bearer reader-for-tests" && $HUB_FAILS != registry ]] || exit 22
    [[ $REGISTRY_LIST == all ]] || { printf "%s" "$REGISTRY_LIST"; exit; }
    # The registry has all tags of the list of Docker Hub, and its own.
    printf "%s" "$TAGS$TAGS_2" | jq -cs --arg name $name --arg own "$(ls "$CALLS.registry")" "
      ([.[].results[].name] + (\$own | split(\"\n\")) | map(select(. != \"\")) | unique) as \$tags
      | if \$tags == [] then {errors: [{code: \"NAME_UNKNOWN\", detail: {name: \$name}}]} else {name: \$name, tags: \$tags} end" ;;
  "$hub/auth/token")
    [[ $(jq -r "[.identifier, .secret] | join(\":\")") == "$DOCKERHUB_USERNAME:$DOCKERHUB_TOKEN" && $HUB_FAILS != session ]] || exit 22
    printf "{\"access_token\":\"session-for-tests\"}" ;;
  "$repository")
    [[ "$*" == *"-H @-"* ]] || { printf "%s" "${SHOWN:-$(cat "$CALLS.page")}"; exit; } # A reader without a login.
    [[ $(cat) == "Authorization: Bearer session-for-tests" ]] || exit 22
    [[ "$*" == *"-X PATCH"* ]] || { printf "%s" "$PAGE"; exit; }
    [[ $HUB_FAILS != page ]] || exit 22
    file=${*: -2:1}
    cat "${file#@}" >"$CALLS.page" ;;
  *) exit 9 ;;
esac'
stand_in git '
case "$*" in
  "-C $SOURCE rev-parse HEAD") echo "$SOURCE_COMMIT" ;;
  "show $GITHUB_SHA:docs/maintainers/live-$TAG.tsv") echo "${PINNED-$LIVE}" ;;
  "show $GITHUB_SHA:docs/maintainers/release-gates.md") echo "$GATES" ;;
  "show $GITHUB_SHA:CHANGELOG.md") sed "s/^Check /Recheck /" "$SOURCE/CHANGELOG.md" ;;
  *) exit 9 ;;
esac'
stand_in go '[[ "$*" != "$GO_FAILS" ]] || { echo "go failed"; exit 1; }'
stand_in docker '
[[ $1 != "$MAIN_MOVES_AT" ]] || cp "$MOVED" "$MAIN"
[[ $1 != "$SUITE_FAILS_AT" ]] || cp "$RED" "$STATUSES"
case "$1" in
  login) [[ $(cat) == "$DOCKERHUB_TOKEN" && $LOGIN_FAILS == no ]] ;;
  build)
    echo build >>"$CALLS.builds"
    [[ $3 == --metadata-file ]] && printf "%s" "$METADATA" >"$4"
    [[ $(wc -l <"$CALLS.builds") == 1 || -z $SECOND_METADATA ]] || printf "%s" "$SECOND_METADATA" >"$4"
    [[ $BUILD_FAILS == no ]] ;;
  pull) [[ $PULL_FAILS == no ]] ;;
  buildx) # The registry is one file for each tag.
    if [[ $3 == create ]]; then
      tag=${6##*:}
      [[ $tag != "$STOPS_AT" ]] || exit 1
      echo "${WRITTEN:-${7#*@}}" >"$CALLS.registry/$tag"
    else
      [[ $REGISTRY_ANSWER == free ]] || { echo "${REGISTRY_ANSWER/TAG/$6}"; exit "$REGISTRY_FAILS"; } >&2
      cat "$CALLS.registry/${6##*:}" 2>/dev/null || { echo "ERROR: $6: not found" >&2; exit 1; }
    fi ;;
  run)
    case "$*" in
      *"--entrypoint dpkg-query"*) printf "%s\n" "$INSTALLED"; [[ $LIST_FAILS == no ]] ;;
      *) printf "%s" "$VERSION_ROWS"; [[ $RUN_FAILS == no ]] ;;
    esac ;;
  image)
    case "$*" in
      *.Id*) echo "$LOCAL_ID" ;;
      *revision*) echo "$LOCAL_REVISION" ;;
      *docker.io*) echo "[{\"Created\":\"$CREATED\",\"Config\":{\"Labels\":$LABELS},\"RepoDigests\":[\"other@sha256:1\",\"bunnyway/magic-postgres@$DIGEST\"]}]" ;;
      *) echo "[{\"Created\":\"$CREATED\",\"Config\":{\"Labels\":$LABELS}}]" ;;
    esac ;;
esac'

repeat() { printf "%0.s$1" $(seq "$2"); }
sha=$(repeat a 40)
# The commit of the scripts. Each use of it for the image fails a case.
scripts_sha=$(repeat 9 40)
next=$(repeat b 40)
base=sha256:$(repeat e 64)
release_next=$(repeat 8 40)
branch_is() { printf '{"ref":"refs/heads/%s","object":{"type":"commit","sha":"%s"}}' "$1" "$2"; }
main_is() { branch_is main "$1"; }
main_is "$next" >"$work/moved"
compare() { # status, ahead, behind, merge base, newest commit of the branch
  printf '{"url":"https://api.github.com/repos/BunnyWay/magic-postgres/compare/%s...%s","status":"%s","ahead_by":%s,"behind_by":%s,"base_commit":{"sha":"%s"},"merge_base_commit":{"sha":"%s"}}' \
    "$sha" "${5:-$next}" "$1" "$2" "$3" "$sha" "$4"
}
ahead=$(compare ahead 2 0 "$sha")
status() { # ID, state, context, commit, author ID
  printf '{"id":%s,"state":"%s","context":"%s","creator":{"login":"suite-example","id":%s},"url":"https://api.github.com/repos/BunnyWay/magic-postgres/statuses/%s"}' \
    "$1" "$2" "${3:-full-suite}" "${5:-1234}" "${4:-$sha}"
}
workflow_folder() { # branch or commit, ID of the folder
  printf '[{"name":"scripts","type":"dir","sha":"%s"},{"name":"workflows","type":"dir","sha":"%s","url":"https://api.github.com/repos/BunnyWay/magic-postgres/contents/.github/workflows?ref=%s"}]' \
    "$(repeat 7 40)" "$2" "$1"
}
main_workflows=$(workflow_folder refs/heads/main "$(repeat 5 40)")
green=$(status 5 success)
echo "[$(status 6 failure),$green]" >"$work/red"
rows='| PostgreSQL | postgres (PostgreSQL) 19.0 (Debian 19.0-2.pgdg13+1) |
| Debian | Debian GNU/Linux 13 (trixie), 13.8 |
| Extension packages | postgresql-19-cron 1.6.8-2.pgdg13+1, postgresql-19-pgvector 1.0.0-1.pgdg13+1 |
| pgBackRest | pgBackRest 2.60.2 |'

# The answer of dpkg-query in the image, in its own order, and the list of the full suite.
installed='installed libgdal39 3.13.4+dfsg-1
installed gdal-data 3.13.4+dfsg-1
config-files old-package 1.0-1
installed libc6 2.41-12+deb13u3
installed ncurses 6.4'
packages="commit $sha
gdal-data 3.13.4+dfsg-1
libc6 2.41-12+deb13u3
libgdal39 3.13.4+dfsg-1
ncurses 6.4"

metadata() { # digest of the base image
  printf '{"buildx.build.provenance":{"materials":[{"uri":"pkg:docker/golang@1","digest":{"sha256":"%s"}},{"uri":"pkg:docker/postgres@19-trixie?platform=linux%%2Famd64","digest":{"sha256":"%s"}}]}}' "$(repeat f 64)" "$1"
}

private_repository='{"full_name":"BunnyWay/magic-postgres","private":true,"visibility":"private"}'
public_repository='{"full_name":"BunnyWay/magic-postgres","private":false,"visibility":"public"}'

# The answer of Docker Hub: "DIGEST TAG..." for each image. The digest is one letter.
# With a number first, that is the count, and there is a next page.
hub() {
  local count=0 total='' next=null image digest tag tags results=
  if [[ ${1-} == count=* ]]; then total=${1#*=} next='"https://hub.docker.com/next"'; shift; fi
  for image in "$@"; do
    read -r digest tags <<<"$image"
    for tag in $tags; do
      results+="${results:+,}{\"name\":\"$tag\",\"digest\":\"sha256:$(repeat "$digest" 64)\"}"
      count=$((count + 1))
    done
  done
  printf '{"count":%s,"next":%s,"previous":null,"results":[%s]}' "${total:-$count}" "$next" "$results"
}
images() { printf 'TAGS=%s' "$(hub "$@")"; }
rights() { # content of the token
  printf '{"token":"e30.%s.c2ln"}' "$(printf '%s' "$1" | base64 -w0 | tr '+/' '-_' | tr -d =)"
}
can_push='{"access":[{"type":"repository","name":"bunnyway/magic-postgres","actions":["pull","push"]}]}'
other_tag="1 test" # A tag that is no version does not count.
candidate=19.0-v1.rc1 release=19.0-v1

# The texts of this repository, as if they were for the release of these tests.
source_files() { # folder, tag of a different release
  mkdir -p "$1"
  cp ../../Dockerfile "$1"
  cat >"$1/CHANGELOG.md" <<END
## ${2-$release}

### Before you update from the last release

Check [TLS](docs/outside.md) first.

### Changes

Other changes.

## 18.0-v1

### Before you update from an older release

Old steps.
END
  sed -E "s/[0-9]+\.[0-9]+-v[0-9]+/${2-$release}/g" ../../README.md >"$1/README.md"
}
source_files "$work/source"
source_for() { source_files "$work/source-$1" "$1" && printf 'SOURCE=%s' "$work/source-$1"; } # tag of a release

# The good state. Each case changes one thing.
fingerprint=$(printf '%s\n' '["suite-example",1234]' | sha256sum | cut -d' ' -f1)
authors=$(jq -cn --arg key "$fingerprint" '[$key]')
approval=$(printf '%s' "$authors" | sha256sum)
good=(
  "SUITE_AUTHORS=$authors" "SUITE_APPROVAL=${approval%% *}"
  "PATH=$work/bin:$PATH" "CALLS=$work/calls" "HOME=$work" "TMPDIR=$work"
  GITHUB_REPOSITORY=BunnyWay/magic-postgres GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
  "GITHUB_SHA=$scripts_sha" GITHUB_RUN_ID=7 GITHUB_RUN_ATTEMPT=1 GH_TOKEN=github-for-tests
  DOCKERHUB_USERNAME=bunnyway DOCKERHUB_TOKEN=token-for-tests LOGIN_FAILS=no
  "GITHUB_OUTPUT=$work/output" "GITHUB_STEP_SUMMARY=$work/summary"
  "COMMIT=$sha" PUBLISH=true
  "REPOSITORY_ANSWER=$private_repository"
  "MAIN=$work/main" "MOVED=$work/moved" "NEXT=$next" MAIN_MOVES_AT=never MAIN_FAILS=no "COMPARE_ANSWER=$ahead" COMPARE_FAILS=no
  # The branch release/v1 exists, without the commit. No other branch of a release exists.
  "RELEASE=$(branch_is release/v1 "$release_next")" "RELEASE_NEXT=$release_next" BRANCH=
  "RELEASE_COMPARE=$(compare diverged 3 1 "$(repeat d 40)" "$release_next")"
  "MAIN_WORKFLOWS=$main_workflows" "IMAGE_WORKFLOWS=$(workflow_folder "$sha" "$(repeat 5 40)")" BY_HAND=false
  "STATUSES=$work/statuses" "RED=$work/red" STATUSES_FAIL=no SUITE_FAILS_AT=never "SOURCE_COMMIT=$sha" "SOURCE=$work/source"
  CREATED=2026-12-25T11:14:05.123456789Z "VERSION_ROWS=$rows" RUN_FAILS=no
  "INSTALLED=$installed" LIST_FAILS=no "PACKAGES=$packages"$'\n' # The file ends with a new line.
  "LABELS={\"org.opencontainers.image.revision\":\"$sha\",\"org.opencontainers.image.base.digest\":\"$base\"}"
  "METADATA=$(metadata "${base#*:}")"
  HUB_FAILS=no REGISTRY_LIST=all REGISTRY_ANSWER=free REGISTRY_FAILS=1 GO_FAILS= SECOND_METADATA= BUILD_FAILS=no
  "IMAGE_ID=sha256:$(repeat b 64)" "LOCAL_ID=sha256:$(repeat b 64)" "LOCAL_REVISION=$sha"
  "DIGEST=sha256:$(repeat c 64)" "TAG=$candidate" VERIFY_PAUSE=0
  "$(images)" TAGS_2= "RIGHTS=$(rights "$can_push")" 'PAGE={"permissions":{"read":true,"write":true,"admin":true}}'
  PULL_FAILS=no STOPS_AT=never WRITTEN= SHOWN=
)
digest=sha256:$(repeat c 64)
wrong=sha256:$(repeat d 64)
listed=$(images "$other_tag" "c $candidate")

# The release needs one pass for each short run, including the previous image check.
record=$(jq -sr --arg sha "$sha" --arg digest "$digest" '
  ["run","commit","digest","result","gone"], (.[] | .name as $test | .runs[] | select(.minutes <= 120)
    | [$test+"/"+.name,$sha,$digest,"pass","evidence"]) | @tsv' ../../test/platform/live/tests/*.json)
url=https://github.com/BunnyWay/magic-postgres
gates="## Evidence of the candidate

| Value | Candidate |
|---|---|
| Commit | \`$sha\` |
| Digest | \`$digest\` |
| GitHub run | [42]($url/actions/runs/42) |
| Skipped tests | TestOptional needs a server. |
| Long tests without results | soak/24h, production-renewal |
| Known limits | Renewal uses a test authority. |"
good+=("LIVE=$record" LIVE_REF=main "GATES=$gates")

failures=0
fail() { echo "FAIL: $1"; failures=$((failures + 1)); }

run() { # script, changes. MAIN_NOW and SUITE_NOW are the answers about main and the full suite. HAS has "TAG DIGEST" lines of the registry.
  printf '%s' "${SUITE_NOW-[$green]}" >"$work/statuses"
  printf '%s' "${MAIN_NOW-$(main_is "$sha")}" >"$work/main"
  local script=$1 tag tagged
  shift
  # A release starts in the public repository, after its candidate.
  [[ $script != release-* ]] || set -- "REPOSITORY_ANSWER=$public_repository" "$listed" "TAG=$release" "$@"
  [[ $script != verify ]] || set -- "$listed" "$@"
  rm -rf "$work/calls" "$work/calls.page" "$work/calls.registry" "$work/calls.builds" "$work/output" "$work/summary"
  mkdir "$work/calls.registry"
  while read -r tag tagged; do [[ -z $tag ]] || echo "$tagged" >"$work/calls.registry/$tag"; done <<<"${HAS-}"
  : >"$work/calls"
  env -i "${good[@]}" "$@" bash "./$script.sh" >"$work/log" 2>&1
}

accepts() { # name, script, changes
  local name=$1
  shift
  run "$@" || { fail "$name"; cat "$work/log"; }
  no_leak "$name"
}

fails() { # name, message, script, changes
  local name=$1 message=$2
  shift 2
  if run "$@"; then fail "$name: accepted"; fi
  # Only builtins: this runs for each case, and a new process is slow.
  [[ $(<"$work/log") == *"$message"* ]] || { fail "$name: wrong reason"; cat "$work/log"; }
  [[ $(<"$work/log") != *::notice::* ]] || fail "$name: printed an answer"
  no_leak "$name"
}

# A refusal also changes nothing, and writes no result.
refuses() { # name, message, script, changes
  local name=$1 calls
  fails "$@"
  calls=$'\n'$(<"$work/calls")
  if [[ $calls == *$'\n'"docker push"* || $calls == *$'\n'"docker buildx imagetools create"* || $calls == *" -X PATCH "* || $calls == *"gh api --method POST "* ]]; then fail "$name: pushed"; fi
  [[ ! -s $work/output && ! -s $work/summary ]] || fail "$name: wrote a result"
}

# Each form of a value is a refusal. The scripts share the checks of lib.sh, so one script
# tests all forms. Each other script tests only the first one, to show that it uses the check.
# Input: script. The variable goes to the script, and to "run" for MAIN_NOW and SUITE_NOW.
each_form() { # script that tests all forms, name, message, changes, variable, "=", forms
  local owner=$1 name=$2 message=$3 changes=() variable form
  shift 3
  while [[ $2 != = ]]; do changes+=("$1"); shift; done
  variable=$1
  for form in "${@:3}"; do
    local "$variable=$form"
    refuses "$script: $name '$form'" "$message" "$script" "${changes[@]}" "$variable=$form"
    [[ $script == "$owner" ]] || break
  done
}

reads_only() { # name
  if grep -qE "^docker login|$writes" "$work/calls"; then fail "$1: has a login, or writes"; fi
}

writes='^docker (push|build |tag|buildx imagetools create)'
# No token is in a command, a log, or a result, also not in the form of a login.
basic=$(printf 'bunnyway:token-for-tests' | base64 -w0)
no_leak() { # name
  local file text
  for file in calls log output summary; do
    [[ -e $work/$file ]] || continue
    text=$(<"$work/$file")
    [[ $text != *for-tests* && $text != *"$basic"* ]] || fail "$1: a token leaked"
  done
  if compgen -G "$work/tmp.*" >/dev/null; then fail "$1: the login stays on the disk"; fi
}

# A person, main, and this repository are the only start. A candidate can start before
# and after the opening of the repository, and a release only after it.
starts() { # script
  accepts "$1: good state" "$1"
  refuses "$1: fork" "different repository" "$1" GITHUB_REPOSITORY=person/magic-postgres
  refuses "$1: pull request" "Only a person" "$1" GITHUB_EVENT_NAME=pull_request
  refuses "$1: schedule" "Only a person" "$1" GITHUB_EVENT_NAME=schedule
  refuses "$1: other branch" "Only main" "$1" GITHUB_REF=refs/heads/other
}

both_repositories() { # script
  local answer
  for answer in "$private_repository" "$public_repository"; do accepts "$1: repository $answer" "$1" "REPOSITORY_ANSWER=$answer"; done
}

only_public_repository() { # script
  local script=$1 answer
  refuses "$script: private repository" "repository is not public" "$script" "REPOSITORY_ANSWER=$private_repository"
  each_form release-check "repository answer" "about the repository is not clear" REPOSITORY_ANSWER = "" "{" null "[$public_repository]" "$public_repository$public_repository" "${public_repository/\"public\"\}/\"internal\"\}}" \
    "${private_repository/true/false}" "${public_repository/false/true}" "${public_repository/false/null}" "${public_repository/,\"visibility\"*/\}}" \
    "${public_repository/magic-postgres/other}"
  refuses "$script: no repository answer" "does not show the repository" "$script" REPOSITORY_ANSWER=none
}

# Each script that reads the list of Docker Hub refuses an answer that is not clear.
clear_list() { # script, tag of the good list, changes
  local script=$1 tag=$2 full one answer
  full=$(hub "$other_tag" "c $2")
  one=$(hub "c $2")
  shift 2
  accepts "$script: two pages" "$script" "$@" "TAGS=$(hub count=2 "$other_tag")" "TAGS_2=${one/\"count\":1/\"count\":2}"
  accepts "$script: the count is late" "$script" "$@" "TAGS=${full/\"count\":2/\"count\":0}"
  # Page 2 repeats page 1, is empty, has a higher count, or fails.
  each_form authorize "page 2" "list of the tags is not clear" "$@" "TAGS=$(hub count=2 "$other_tag")" TAGS_2 = "$(hub count=2 "$other_tag")" '{"count":2,"next":null,"previous":null,"results":[]}' "${one/\"count\":1/\"count\":3}" ""
  each_form authorize "list" "list of the tags is not clear" "$@" TAGS = "" "{" null "[]" "[$full]" "$full$full" '{"message":"object not found","errinfo":{}}' '{"count":0,"results":[]}' \
    '{"count":2,"next":null,"previous":null,"results":[]}' '{"count":0,"next":null,"previous":null,"results":null}' \
    '{"count":null,"next":null,"previous":null,"results":[]}' '{"count":0,"next":"https://hub.docker.com/next","previous":null,"results":[]}' \
    "${full/\"count\":2/\"count\":3}" "${full/\"count\":2/\"count\":\"2\"}" "${full/\"next\":null/\"next\":7}" "${full/\"name\"/\"tag\"}" \
    "${full/\"digest\"/\"sum\"}" "${full/sha256:/sha256:1}" "${full/\"test\"/\"$tag\"}"
  refuses "$script: the list fails" "does not show the tags" "$script" "$@" HUB_FAILS=yes
}

names() { printf '{"name":"bunnyway/magic-postgres","tags":["%s"]}' "${*// /\",\"}"; }
# Both lists must have the same versions, and each answer of the registry must be clear.
both_lists() { # script, a tag that must be in the good list, changes
  local script=$1 known=$2 answer unknown='{"errors":[{"code":"NAME_UNKNOWN","detail":{"name":"bunnyway/magic-postgres"}}]}'
  shift 2
  accepts "$script: other tags are only in the registry" "$script" "$@" "REGISTRY_LIST=$(names "$known latest 19 test")"
  # The list of Docker Hub is old: a later candidate, also with a new PostgreSQL, or a release.
  each_form authorize "a tag is only in the registry" "do not show the same tags" "$@" REGISTRY_LIST = \
    "$(names "$known 19.0-v1.rc9")" "$(names "$known 19.1-v1.rc9")" "$(names "$known 20.0-v2")"
  refuses "$script: the list of the registry is old" "do not show the same tags" "$script" "$@" "REGISTRY_LIST=$(names test)"
  refuses "$script: the registry has no repository" "do not show the same tags" "$script" "$@" "REGISTRY_LIST=$unknown"
  each_form authorize "registry list" "list of the registry is not clear" "$@" REGISTRY_LIST = "" "{" null "[]" "{}" "$unknown$unknown" "${unknown/NAME_UNKNOWN/UNAUTHORIZED}" "${unknown/magic-postgres/other}" \
    '{"name":"bunnyway/magic-postgres","tags":null}' '{"name":"bunnyway/magic-postgres","tags":[7]}' '{"name":"bunnyway/other","tags":[]}'
  refuses "$script: no token to read" "token service of Docker does not answer" "$script" "$@" HUB_FAILS=token
  refuses "$script: no list of the registry" "does not show its tags" "$script" "$@" HUB_FAILS=registry
}

# The registry has the last word about a tag, because the list can be old.
registry_answers() { # script
  local script=$1 answer
  each_form publish "registry answer" "does not say that the tag is free" REGISTRY_ANSWER = "" "ERROR: TAG: 401 Unauthorized" "ERROR: other: not found" "ERROR: pull access denied"
  refuses "$script: no digest from the registry" "digest in the registry has a wrong format" "$script" "REGISTRY_ANSWER=Name: TAG" REGISTRY_FAILS=0
}

# The tags on Docker Hub decide which candidate is next.
later=$(images "$other_tag" "4 19.0-v1.rc1" "5 19.0-v1.rc2 19.0-v1 19")
second=$(images "5 19.0-v1.rc1 19.0-v1 19" "c 19.0-v2.rc1")
candidate_tags() { # script
  local script=$1 tag
  accepts "$script: first candidate, with an empty repository" "$script"
  accepts "$script: first candidate, with a different tag" "$script" "$(images "$other_tag")"
  accepts "$script: first candidate of the second release" "$script" "$later" TAG=19.0-v2.rc1
  accepts "$script: first candidate with a new PostgreSQL" "$script" "$later" TAG=19.1-v2.rc1
  accepts "$script: tenth candidate" "$script" "$(images "4 19.0-v1.rc8" "5 19.0-v1.rc9" "6 19.0-v1.rc2")" TAG=19.0-v1.rc10
  accepts "$script: second candidate with a new PostgreSQL" "$script" "$listed" TAG=19.1-v1.rc2
  each_form authorize "tag" "The tag has a wrong format" TAG = "" latest 19 19.0 "$release" "candidate-$sha-7-1" 19.0-20261225T1114Z 19.0-v1.rc 19.0-v1.rc0 19.0-v0.rc1 19.0-v01.rc1 \
    19.0-v1.rc01 19-v1.rc1 19rc1-v1.rc1 19.0-v1-rc1 "$candidate"$'\n'
  each_form authorize "in an empty repository" "not the next one" TAG = 19.0-v1.rc2 19.0-v2.rc1 19.1-v3.rc1
  each_form authorize "after a release" "not the next one" "$later" TAG = 19.0-v1.rc3 19.0-v2.rc2 19.0-v3.rc1 19.1-v1.rc1 20.0-v1.rc3
  refuses "$script: existing tag" "exists already" "$script" "$listed"
  refuses "$script: the candidate has a release tag" "exists already" "$script" "$later"
  clear_list "$script" "$candidate" TAG=19.0-v1.rc2
  both_lists "$script" "$candidate" "$listed" TAG=19.0-v1.rc2
}

live_results() {
  local script=$1 row=${record#*$'\n'} unclear="live record is not clear"
  accepts "$script: cleanup command" "$script" "LIVE=${record/evidence/cleanup}"
  refuses "$script: changed record" "differs from" "$script" "PINNED=${record/evidence/cleanup}"
  refuses "$script: no record" "does not show the live record" "$script" LIVE=missing
  refuses "$script: other branch" "live record is not from main" "$script" LIVE_REF=other
  refuses "$script: missing run" "live run is missing" "$script" "LIVE=${record%$'\n'*}"
  refuses "$script: duplicate run" "$unclear" "$script" "LIVE=$record"$'\n'"${row%%$'\n'*}"
  refuses "$script: other run" "$unclear" "$script" "LIVE=${record/basic\/guard/basic\/other}"
  refuses "$script: other commit" "live result is for a different commit" "$script" "LIVE=${record/$sha/$other}"
  refuses "$script: other digest" "live result is for a different digest" "$script" "LIVE=${record/$digest/$wrong}"
  refuses "$script: failed" "live run did not pass" "$script" "LIVE=${record/$'\tpass\t'/$'\tfail\t'}"
  refuses "$script: no cleanup" "cleanup" "$script" "LIVE=${record/evidence/unknown}"
}

# GitHub refuses the Git tag and the release later, if the workflow files are different.
same_workflows() { # script
  local script=$1 differ="workflow files of the commit differ from main" changed
  changed="IMAGE_WORKFLOWS=$(workflow_folder "$sha" "$(repeat 6 40)")"
  accepts "$script: equal workflow files" "$script"
  [[ $(<"$work/log") != *::warning::* ]] || fail "$script: a warning about equal workflow files"
  refuses "$script: different workflow files" "::error::The $differ" "$script" "$changed"
  accepts "$script: different workflow files, by hand" "$script" "$changed" BY_HAND=true
  [[ $(<"$work/log") == *"::warning::The $differ"* ]] || fail "$script: no warning about different workflow files"
  refuses "$script: no workflow files of main" "does not show the workflow files" "$script" MAIN_WORKFLOWS=fails BY_HAND=true
  refuses "$script: no workflow files of the commit" "does not show the workflow files" "$script" IMAGE_WORKFLOWS=fails BY_HAND=true
  each_form release-check "workflow files" "about the workflow files is not clear" BY_HAND=true MAIN_WORKFLOWS = "" "{" null "[]" "$main_workflows$main_workflows" '{"message":"Not Found"}' \
    "$(workflow_folder "$sha" "$(repeat 5 40)")" "$(workflow_folder refs/heads/main short)" "${main_workflows/\"workflows\",\"type\":\"dir\"/\"workflows\",\"type\":\"file\"}"
}

# Both jobs refuse a wrong input, a wrong number, and each digest that is not the last candidate in the lists.
release_tags() { # script
  local script=$1 tag last="not the last candidate"
  each_form release-check "tag" "The tag has a wrong format" TAG = "" latest 19 19.0 "candidate-$sha-7-1" 19.0-20261225T1114Z 19beta1-v1 19.0-v0 19.0-v01 19.0-1 "$candidate" "$release-1" "$release"$'\n'
  refuses "$script: no digest" "digest has a wrong format" "$script" DIGEST=
  refuses "$script: a tag as the digest" "digest has a wrong format" "$script" "DIGEST=$release"
  accepts "$script: second candidate" "$script" "$(images "4 $candidate" "c 19.0-v1.rc2")"
  accepts "$script: second release" "$script" "$second" TAG=19.0-v2 "$(source_for 19.0-v2)"
  for tag in 19.0-v2 19.1-v3; do
    refuses "$script: $tag as the first release" "not the next one" "$script" "TAG=$tag"
  done
  refuses "$script: number of a release with a different PostgreSQL" "not the next one" "$script" "$(images "4 18.0-v1" "c $candidate")"
  refuses "$script: an older release" "not the next one" "$script" "$(images "c $candidate $release" "4 19.0-v2.rc1 19.0-v2 19")"
  refuses "$script: empty repository" "$last" "$script" "$(images)"
  refuses "$script: digest of an earlier candidate" "$last" "$script" "$(images "c $candidate" "4 19.0-v1.rc2")"
  refuses "$script: digest without a candidate tag" "$last" "$script" "$(images "4 $candidate" "c other")"
  refuses "$script: no candidate" "$last" "$script" "$(images "c other")"
  refuses "$script: digest is not in the list" "$last" "$script" "$(images "4 $candidate")"
  refuses "$script: the last candidate has a different PostgreSQL" "$last" "$script" "$(images "4 $candidate" "c 19.1-v1.rc2")"
  # The release tag can exist only with exactly this digest: in the list, in the registry, or in both.
  refuses "$script: existing tag in the list" "exists already" "$script" "$(images "4 $release" "c $candidate")"
  HAS="$release $wrong" refuses "$script: existing tag in the registry" "exists already, with a different digest" "$script"
  HAS="$release $wrong" refuses "$script: the list and the registry do not agree" "exists already, with a different digest" "$script" "$(images "c $candidate $release")"
  HAS="$release $digest" accepts "$script: an earlier run stopped" "$script" "$(images "c $candidate $release")"
  HAS="$release $digest" accepts "$script: an earlier run stopped, and the list is old" "$script"
  clear_list "$script" "$candidate"
  both_lists "$script" "$candidate"
  # If both lists are old, a direct question finds the next candidate with the same version of PostgreSQL.
  HAS="19.0-v1.rc2 $wrong" refuses "$script: both lists miss the next candidate with the same PostgreSQL" "$last" "$script" "REGISTRY_LIST=$(names "$candidate")"
  registry_answers "$script"
}

# A job after "Tag" refuses a wrong input, and each other answer about the two tags.
both="$release $digest"$'\n'"19 $digest"
after_tag() { # script
  local script=$1 HAS name tags="does not have the digest"
  while IFS='|' read -r name HAS; do
    HAS=${HAS/, /$'\n'} refuses "$script: $name" "$tags" "$script"
  done <<END
no tags|
no moving tag|$release $digest
no release tag|19 $digest
wrong digest of the release tag|$release $wrong, 19 $digest
wrong digest of the moving tag|$release $digest, 19 $wrong
END
  HAS=$both
  refuses "$script: no digest" "digest has a wrong format" "$script" DIGEST=
  refuses "$script: tag of a candidate" "The tag has a wrong format" "$script" "TAG=$candidate"
}

bad_facts() { # script, changes
  refuses "$1: no build time" "build time or its base" "$@" CREATED=0001-01-01T00:00:00Z
  refuses "$1: no base image" "build time or its base" "$@" 'LABELS={"org.opencontainers.image.revision":"x"}'
  refuses "$1: the image does not run" "does not show its versions" "$@" RUN_FAILS=yes
  refuses "$1: a version is missing" "are not clear" "$@" "VERSION_ROWS=${rows%$'\n'*}"
  refuses "$1: a version is empty" "are not clear" "$@" "VERSION_ROWS=${rows/pgBackRest 2.60.2/}"
}

# The README or the short text is not correct for the release. The scripts say it before a tag
# exists, because nobody can change the commit of an image.
bad_texts() { # script, text after the reason
  local script=$1 after=${2-} name reason last='' text broken=$work/broken
  text_fails() { # name, reason
    refuses "$script: $1" "$2" "$script" "SOURCE=$broken"
    [[ $(<"$work/log") == *"$after"* ]] || fail "$script: $1: it does not say what this means"
  }
  source_files "$broken"
  rm "$broken/README.md"
  text_fails "no README" "has no README"
  while IFS='|' read -r name reason text; do
    [[ $script == build || $reason != "$last" ]] || continue # As in "each_form".
    last=$reason
    source_files "$broken"
    printf '%b\n' "$text" >>"$broken/README.md"
    text_fails "$name" "$reason"
  done <<END
image of an older release|a different tag|docker run bunnyway/magic-postgres:19.0-v7
image with the moving tag|a different tag|docker run bunnyway/magic-postgres:19
text about a different release|a different tag|The image 19.0-v7 is older.
candidate|a different tag|Use $release.rc1.
address without TLS|has a link|[a](http://example.com)
path from the root|has a link|[a](/docs/a.md)
path outside|has a link|[a](docs/../../a.md)
link with a title|has a link|[a](a.md "Title")
link in angle brackets|has a link|[a](<a.md>)
definition of a link|has a link|[a][b]\\n\\n[b]: a.md
link in HTML|has a link|<a href="a.md">a</a>
image in HTML|has a link|<img src=a.png>
open code block|has a link|\`\`\`
copy into a different folder|copy of the repository|git clone https://github.com/BunnyWay/magic-postgres other
copy with an option|copy of the repository|git clone --depth 1 https://github.com/BunnyWay/magic-postgres
copy with a different tool|copy of the repository|gh repo clone BunnyWay/magic-postgres
copy as an archive|copy of the repository|https://github.com/BunnyWay/magic-postgres/archive/refs/heads/main.zip
END
  source_files "$broken"
  sed -i '/magic-postgres:/d; /19\.0-v/d' "$broken/README.md"
  text_fails "no image" "a different tag, or none"
  source_files "$broken"
  sed -i 's/^| Setting | Default /| Default | Setting /' "$broken/README.md"
  text_fails "different table" "no table of the settings"
  source_files "$broken"
  repeat a 25000 >>"$broken/README.md"
  text_fails "long README" "too long for Docker Hub"
  source_files "$broken"
  for text in "" "$(repeat a 101)" $'a"\norg.opencontainers.image.description="b'; do
    echo "LABEL org.opencontainers.image.description=\"$text\"" >"$broken/Dockerfile"
    text_fails "short text '$text'" "has no correct short text"
    [[ $script == build ]] || break
  done
}

# The live state of main and of the full suite, at the authorization and before the push.
moved=$(main_is "$next")
good_main=$(main_is "$sha")
other=$(repeat d 40)
none="no proof of the full suite"
red="full suite is not green"
live_state() { # script
  local script=$1 attempt
  for attempt in 2 1 10; do
    accepts "$script: newest commit, attempt $attempt" "$script" "GITHUB_RUN_ATTEMPT=$attempt"
    MAIN_NOW=$moved accepts "$script: older commit, attempt $attempt" "$script" "GITHUB_RUN_ATTEMPT=$attempt"
    MAIN_NOW=$moved SUITE_NOW='[]' refuses "$script: older commit without a status, attempt $attempt" "$none" "$script" "GITHUB_RUN_ATTEMPT=$attempt"
    MAIN_NOW=$moved refuses "$script: other history, attempt $attempt" "not in the history" "$script" "GITHUB_RUN_ATTEMPT=$attempt" "COMPARE_ANSWER=$(compare diverged 3 1 "$other")"
    [[ $script == authorize ]] || break
  done
  refuses "$script: GitHub fails" "does not show main" "$script" MAIN_FAILS=yes
  # shellcheck disable=SC2016
  each_form authorize "main answer" "about main is not clear" MAIN_NOW = "" "{" null "[]" "[$good_main]" "$good_main$good_main" '{"message":"Not Found"}' \
    "${good_main/heads\/main/heads/main2}" "${good_main/\"commit\"/\"tag\"}" "${good_main/$sha/${sha:1}}" \
    "${good_main/$sha/${sha^^}}" "${good_main/$sha/$sha\\n}" "${good_main/\"$sha\"/null}" "${good_main/\"$sha\"/7}" \
    "${good_main/$sha/::notice::\$(touch $work/owned)}"
  MAIN_NOW=$moved refuses "$script: main went back" "not in the history" "$script" "COMPARE_ANSWER=$(compare behind 0 2 "$next")"
  MAIN_NOW=$moved refuses "$script: comparison fails" "does not compare" "$script" COMPARE_FAILS=yes
  MAIN_NOW=$moved each_form authorize "comparison" "comparison with main is not clear" COMPARE_ANSWER = "" "{" null "[$ahead]" "$ahead$ahead" '{"message":"Not Found"}' "$(compare identical 0 0 "$sha")" "$(compare unknown 2 0 "$sha")" \
    "$(compare ahead 0 0 "$sha")" "$(compare ahead '"2"' 0 "$sha")" "$(compare ahead 2 1 "$sha")" "$(compare ahead 2 0 "$other")" \
    "$(compare diverged 2 1 "$sha")" "${ahead/\"base_commit\":\{\"sha\":\"$sha/\"base_commit\":\{\"sha\":\"$other}" "${ahead/...$next/...$other}"

  SUITE_NOW="[$(status 7 failure other/check),$green,$(status 4 failure)]" accepts "$script: green after a failure" "$script"
  SUITE_NOW='[]' refuses "$script: no status" "$none" "$script"
  if [[ $script == authorize ]]; then
    each_form authorize "account list" "account list is invalid" SUITE_AUTHORS = "" "{}" null '[]' "$authors$authors" \
      '[["suite-example",1234]]' '[null]' '["short"]' "$(jq -c '. + .' <<<"$authors")"
    accepts "multiple trusted accounts" authorize "SUITE_AUTHORS=$(jq -c --arg key "${wrong#*:}" '. + [$key]' <<<"$authors")"
  fi
  local untrusted="author of the full suite is not trusted"
  SUITE_NOW="[$(status 6 success '' '' 42),$green]" refuses "$script: new author after green" "$untrusted" "$script"
  SUITE_NOW="[${green/suite-example/other}]" refuses "$script: other login" "$untrusted" "$script"
  SUITE_NOW="[${green/creator/other}]" refuses "$script: no author" "about the full suite is not clear" "$script"
  SUITE_NOW="[$(status 5 success '' "$other")]" refuses "$script: wrong commit" "status is for a different commit" "$script"
  # Only the exact name counts.
  each_form authorize "other status" "$none" SUITE_NOW = \
    "[$(status 5 success other/full-suite)]" "[$(status 5 success full-suite-2)]" "[$(status 5 success Full-Suite)]"
  each_form authorize "full suite" "$red" SUITE_NOW = "[$(status 6 failure),$green]" "[$(status 6 error),$green]" "[$(status 6 pending),$green]" \
    "[$(status 5 failure)]" "[$(status 5 error)]" "[$(status 5 pending)]"
  refuses "$script: the statuses fail" "does not show the statuses" "$script" STATUSES_FAIL=yes
  each_form authorize "status answer" "about the full suite is not clear" SUITE_NOW = "" "[" null "{}" "$green" "[$green][$green]" '{"message":"Not Found"}' "[null]" "[$green,$green]" "[$green,$(status 6 failure)]" \
    "[$(status 5 SUCCESS)]" "[$(status 5 '')]" "[$(status '"5"' success)]" "[${green/success/::notice::}]" \
    "[${green/\"context\"/\"name\"}]" "[${green/\"state\"/\"name\"}]"
  [[ ! -e $work/owned ]] || fail "$script: an answer ran as code"
}

# A commit that is not on main can be on the branch of its release.
diverged=$(compare diverged 3 1 "$other")
off_main="COMPARE_ANSWER=$diverged"
on_release="RELEASE=$(branch_is release/v1 "$sha")"
release_ahead=$(compare ahead 2 0 "$sha" "$release_next")
release_history() { # script, changes for a tag of the second release
  local script=$1 answer
  shift
  local MAIN_NOW=$moved
  accepts "$script: newest commit of the release" "$script" "$off_main" "$on_release"
  accepts "$script: older commit of the release" "$script" "$off_main" "RELEASE_COMPARE=$release_ahead"
  accepts "$script: the release is ahead of main" "$script" "COMPARE_ANSWER=$(compare behind 0 2 "$next")" "$on_release"
  accepts "$script: on main, without a branch of the release" "$script" RELEASE=missing
  refuses "$script: commit of a different branch" "not in the history of the branch of the release" "$script" "$off_main"
  refuses "$script: no branch of the release" "does not show the branch of the release" "$script" "$off_main" RELEASE=missing
  refuses "$script: tag of a different release" "does not show the branch of the release" "$script" "$off_main" "$on_release" "$@"
  grep -q '/git/ref/heads/release/v2$' "$work/calls" || fail "$script: the tag does not decide the branch"
  SUITE_NOW='[]' refuses "$script: commit of the release without a status" "$none" "$script" "$off_main" "$on_release"
  # A clear branch of the release does not repair an unclear answer about main.
  each_form authorize "main, clear release" "comparison with main is not clear" "$on_release" COMPARE_ANSWER = "" "${diverged/,\"merge_base_commit\"*/\}}" "$(compare diverged 3 1 "")" "$(compare diverged 3 1 "$next")" "$(compare diverged 3 0 "$other")" \
    "$(compare diverged 0 1 "$other")" "$(compare diverged 3 null "$other")" "$(compare behind 0 2 "$other")" "$(compare behind 1 2 "$next")" "$(compare behind 0 0 "$next")"
  each_form authorize "release answer" "about the branch of the release is not clear" "$off_main" RELEASE = "" "[$(branch_is release/v1 "$sha")]" "$(main_is "$sha")" "$(branch_is release/v10 "$sha")"
  refuses "$script: release comparison fails" "does not compare the commit with the branch" "$script" "$off_main" RELEASE_COMPARE=fails
  each_form authorize "release comparison" "comparison with the branch of the release is not clear" "$off_main" RELEASE_COMPARE = "" "$ahead" "$(compare unknown 2 0 "$sha" "$release_next")"
}

remote=docker.io/bunnyway/magic-postgres

if [[ $group == publish || $group == release-tag ]]; then
  refuses "missing approval" "account list needs approval" "$group" SUITE_APPROVAL=
  refuses "changed accounts" "account list needs approval" "$group" "SUITE_AUTHORS=$(jq -c --arg key "${wrong#*:}" '. + [$key]' <<<"$authors")"
fi
case $group in
  authorize)
    starts authorize
    both_repositories authorize
    live_state authorize
    release_history authorize "$later" TAG=19.0-v2.rc1
    build_only() { "$1" "build only: $2" "${@:3}" PUBLISH=false; }
    MAIN_NOW=$moved
    build_only accepts "commit of main" authorize TAG=
    build_only accepts "commit of the release" authorize TAG= BRANCH=release/v1 "$off_main" "$on_release"
    build_only accepts "the branch agrees with the tag" authorize BRANCH=release/v1 "$off_main" "$on_release"
    build_only refuses "no branch means main" "The commit is not in the history of main." authorize TAG= "$off_main" "$on_release"
    build_only refuses "missing branch" "does not show the branch of the release" authorize TAG= BRANCH=release/v2 "$off_main" "$on_release"
    build_only refuses "wrong tag" "The tag has a wrong format" authorize TAG=latest
    unset MAIN_NOW
    refuses "the branch is not the one of the tag" "does not belong to the release" authorize BRANCH=release/v2
    script=authorize each_form authorize "branch" "The branch input has a wrong format" PUBLISH=false TAG= BRANCH = main feature release release/1 \
      release/v release/v0 release/v01 release/v1.1 release/v1/fix fix/release/v1 refs/heads/release/v1 refs/pull/1/head person:release/v1 release/v1$'\n'
    candidate_tags authorize
    for answer in "$private_repository" "$public_repository"; do
      accepts "build only, without Docker Hub" authorize "REPOSITORY_ANSWER=$answer" PUBLISH=false HUB_FAILS=yes
    done
    MAIN_NOW=$moved SUITE_NOW='[]' refuses "build only: no status" "$none" authorize PUBLISH=false
    refuses "unknown publish input" "wrong format" authorize PUBLISH=yes
    refuses "short commit" "wrong format" authorize COMMIT=aaaaaaa
    # shellcheck disable=SC2016
    refuses "code in the commit" "wrong format" authorize 'COMMIT=$(touch '"$work"'/owned)'
    [[ ! -e $work/owned ]] || fail "an input ran as code"
    ;;

  publish)
    starts publish
    both_repositories publish
    live_state publish
    release_history publish "$later" TAG=19.0-v2.rc1
    candidate_tags publish
    registry_answers publish
    HAS="$candidate $wrong" refuses "the list is behind a push" "exists already" publish
    HAS="$candidate $digest" refuses "the same image a second time" "exists already" publish
    for step in image login tag; do
      accepts "main moved forward at docker $step" publish "MAIN_MOVES_AT=$step"
      refuses "main lost the commit at docker $step" "not in the history" publish "MAIN_MOVES_AT=$step" "COMPARE_ANSWER=$(compare diverged 3 1 "$other")"
      refuses "the suite failed at docker $step" "$red" publish "SUITE_FAILS_AT=$step"
    done
    refuses "different image" "not the image of the build" publish "LOCAL_ID=$wrong"
    refuses "image of a different commit" "different commit" publish "LOCAL_REVISION=$scripts_sha"
    refuses "wrong login" "refuses the login" publish LOGIN_FAILS=yes
    refuses "no user name" "no user name or no token" publish DOCKERHUB_USERNAME=
    refuses "no token" "no user name or no token" publish DOCKERHUB_TOKEN=
    accepts "publish" publish
    # Only a release changes the page on Docker Hub.
    if grep -E '^curl .*(PATCH|PUT|POST|--data)' "$work/calls"; then fail "publish: changes the page"; fi
    [[ $(grep -E "$writes" "$work/calls") == "docker tag magic-postgres-build:$sha $remote:$candidate
docker push --quiet $remote:$candidate" ]] || fail "not exactly one push of the built image"
    [[ $(grep -B2 '^docker push' "$work/calls" | head -2) == "gh api --method GET repos/BunnyWay/magic-postgres/git/ref/heads/main
gh api --method GET repos/BunnyWay/magic-postgres/commits/$sha/statuses?per_page=100" ]] || fail "main and the full suite are not the last checks before the push"
    [[ $(cat "$work/output") == "tag=$candidate
digest=$digest" ]] || fail "wrong result"
    ;;

  verify)
    starts verify
    both_repositories verify
    clear_list verify "$candidate"
    for tag in "" "$release" "candidate-$sha-7-1" 19.0-v1.rc0; do
      refuses "verify: tag '$tag'" "The tag has a wrong format" verify "TAG=$tag"
    done
    refuses "verify: version of the image" "PostgreSQL version in the image is different" verify "$(images "c 19.1-v1.rc1")" TAG=19.1-v1.rc1
    refuses "digest is not in the list" "do not belong together" verify "$(images "$other_tag")"
    refuses "tag moved" "do not belong together" verify "$(images "d $candidate")"
    refuses "second tag on the digest" "do not belong together" verify "$(images "c $candidate latest")"
    refuses "downloaded image is different" "not the image of the build" verify "LOCAL_ID=$wrong"
    refuses "no download without a login" "cannot be downloaded" verify PULL_FAILS=yes
    bad_facts verify
    accepts "verify" verify
    reads_only verify
    grep -qx "docker pull --quiet $remote@$digest" "$work/calls" || fail "verify: wrong download"
    grep -qF "\`bunnyway/magic-postgres@$digest\`" "$work/summary" || fail "no digest in the summary"
    grep -qF "Commit \`$sha\`, tag \`$candidate\`." "$work/summary" || fail "wrong commit in the summary"
    for row in "Build time (UTC) | 2026-12-25T11:14:05Z" "Base image | postgres@$base" "Git revision | $sha" "Debian | Debian GNU"; do
      grep -qF "| $row" "$work/summary" || fail "no row in the summary: $row"
    done
    grep -q "^docker run .*--network none .*$remote@sha256:" "$work/calls" || fail "the versions are not from the downloaded image"
    ;;

  build) # It uses the source of the input commit, and runs no tests.
    bad_facts build
    accepts "build" build
    grep -q '^image-id=sha256:' "$work/output" || fail "build: no image ID"
    if grep -qE '^docker (push|login)|^gh|^go|^curl' "$work/calls"; then fail "build: used the registry, or ran tests"; fi
    [[ $(grep -c '^docker build .*/source$' "$work/calls") == 2 && $(grep -c '^docker build' "$work/calls") == 2 ]] || fail "build: not from the source"
    grep -q "^docker build .*image.revision=$sha .*image.base.digest=$base -t magic-postgres-build:$sha $work/source$" "$work/calls" || fail "build: wrong labels or tag"
    grep -qxF "All 4 packages are the same as in the full suite." "$work/summary" || fail "build: equal packages are not in the summary"
    # A new version, a package only in the image, and a package only in the suite.
    changed=${packages/gdal-data 3.13.4/gdal-data 3.13.3}
    changed=${changed/libc6 *deb13u3/libc-old 1:2.0-1}
    changed=${changed/ncurses 6.4/ncurses 6.40}
    accepts "build with other packages" build "PACKAGES=$changed"
    [[ $(sed -n '/^|---/,$p' "$work/summary") == "|---|---|---|
| gdal-data | 3.13.3+dfsg-1 | 3.13.4+dfsg-1 |
| libc-old | 1:2.0-1 | none |
| libc6 | none | 2.41-12+deb13u3 |
| ncurses | 6.40 | 6.4 |" ]] || { fail "build: wrong package differences"; cat "$work/summary"; }
    grep -qxF "Packages that are different from the full suite: 4" "$work/summary" || fail "build: wrong number of package differences"
    script=build each_form build "package list" "full suite is not for this commit" PACKAGES = \
      "" "${packages#*$'\n'}" "${packages/$sha/$scripts_sha}" "commit $sha"
    script=build each_form build "package list" "package list of the full suite is not clear" PACKAGES = \
      "commit $sha"$'\n' "$packages"$'\nzlib1g' "$packages"$'\nzlib1g <b>' "$packages"$'\nabc 1.0' "$packages"$'\nlibgdal39 3.13.3+dfsg-1'
    refuses "the image does not show its packages" "does not show its packages" build LIST_FAILS=yes
    refuses "the image has no packages" "package list of the image is not clear" build INSTALLED=
    with_list=("${good[@]}")
    good=("${good[@]/#PACKAGES=*/OTHER=}")
    accepts "build in CI, without a package list" build TAG=
    [[ ! -s $work/summary ]] || fail "build: a comparison without a package list"
    good=("${with_list[@]}")
    accepts "build without a tag" build TAG=
    accepts "build without a tag, from the work for a later release" build TAG= "$(source_for 19.0-v2)"
    bad_texts build
    for tag in 18.0-v1.rc1 19.1-v1.rc1; do
      refuses "build: version of $tag" "PostgreSQL version in the image is different" build "TAG=$tag" "$(source_for "${tag%.rc1}")"
    done
    refuses "source of a different commit" "source is from a different commit" build "SOURCE_COMMIT=$scripts_sha"
    refuses "no commit" "wrong format" build COMMIT=
    refuses "the build fails" "build failed" build BUILD_FAILS=yes
    refuses "no base image" "show its base image" build 'METADATA={}'
    refuses "base image changed" "changed during the build" build "SECOND_METADATA=$(metadata "$(repeat 0 64)")"
    accepts "gates" gates
    for command in "mod verify" "vet ./..." "test -short -count=1 ./..." "test -count=1 -timeout=45m ./..."; do
      refuses "go $command fails" "go failed" gates "GO_FAILS=$command"
    done
    ;;

  release-check) # The tag must agree with the content of the image.
    starts release-check
    only_public_repository release-check
    live_state release-check
    live_results release-check
    same_workflows release-check
    release_history release-check "$second" TAG=19.0-v2
    release_tags release-check
    bad_facts release-check
    bad_texts release-check
    refuses "source of a different commit" "source is from a different commit" release-check "SOURCE_COMMIT=$scripts_sha"
    for tag in 18.0-v1 19.1-v1 1.0-v1; do
      refuses "version of $tag" "PostgreSQL version in the image is different" release-check "$(images "c $tag.rc1")" "TAG=$tag" "$(source_for "$tag")"
    done
    for version in 19beta1 19rc1 20devel; do
      refuses "version $version" "no stable PostgreSQL version" release-check "VERSION_ROWS=${rows/(PostgreSQL) 19.0/(PostgreSQL) $version}"
    done
    refuses "release of a different commit" "from a different commit" release-check "LOCAL_REVISION=$scripts_sha"
    refuses "no download" "cannot be downloaded" release-check PULL_FAILS=yes
    accepts "release check" release-check
    reads_only "release check"
    ;;

  release-tag)
    starts release-tag
    only_public_repository release-tag
    live_state release-tag
    live_results release-tag
    same_workflows release-tag
    release_history release-tag "$second" TAG=19.0-v2
    release_tags release-tag
    refuses "release: wrong login" "refuses the login" release-tag LOGIN_FAILS=yes
    create="docker buildx imagetools create --prefer-index=false --tag"
    look="docker buildx imagetools inspect --format {{.Manifest.Digest}}"
    accepts "release" release-tag
    [[ $(grep '^docker' "$work/calls") == "docker login --username bunnyway --password-stdin
$look $remote:19.0-v1.rc2
$look $remote:$release
$create $remote:$release $remote@$digest
$look $remote:$release
$create $remote:19 $remote@$digest
$look $remote:19" ]] || fail "the release does more than two tags, or in a different order"
    [[ $(grep -B2 "^docker buildx imagetools create .*$release" "$work/calls" | head -2) == "gh api --method GET repos/BunnyWay/magic-postgres/contents/docs/maintainers/live-$release.tsv?ref=refs/heads/main
gh api --method GET repos/BunnyWay/magic-postgres/commits/$sha/statuses?per_page=100" ]] \
      || fail "the live record and full suite are not the last checks before the tag"
    HAS="19 $wrong" accepts "the moving tag moves" release-tag "$second" TAG=19.0-v2
    [[ $(cat "$work/calls.registry/19") == "$digest" ]] || fail "the moving tag did not move"

    stops() { # message, tags after the stop, change
      fails "$3" "$1" release-tag "$3"
      [[ $(cd "$work/calls.registry" && echo *) == "$2" ]] || fail "$3: wrong tags"
    }
    stops "does not confirm a tag" "*" "STOPS_AT=$release"
    stops "different digest" "$release" "WRITTEN=$wrong"
    stops "digest in the registry has a wrong format" "$release" WRITTEN=none
    # The second run finishes the first one, and writes only the moving tag.
    stops "does not confirm a tag" "$release" STOPS_AT=19
    HAS="$release $(cat "$work/calls.registry/$release")"
    accepts "the second run" release-tag "$(images "c $candidate $release")"
    [[ $(grep '^docker buildx imagetools create' "$work/calls") == "$create $remote:19 $remote@$digest" ]] || fail "the second run writes more than the moving tag"

    # The last job reads both tags without a login.
    after_tag release-verify
    HAS=$both
    starts release-verify
    accepts "release verify" release-verify
    reads_only "release verify"
    grep -qF "\`bunnyway/magic-postgres:$release@$digest\`" "$work/summary" || fail "no release in the summary"
    ;;

  release-github)
    refuses "notes: no limits" "one value for Known limits" release-check "GATES=${gates%| Known limits*}"
    refuses "notes: wrong candidate" "does not identify this image" release-check "GATES=${gates/$digest/$wrong}"
    refuses "notes: wrong run" "run link" release-check "GATES=${gates/runs\/42/runs\/43}"
    sed -i 's/^## 19.0-v1$/## 19.0-v2/' "$work/source/CHANGELOG.md"
    refuses "notes: no upgrade" "needs upgrade steps" release-check
    source_files "$work/source"
    accepts "prepare notes" release-check
    notes="$(<"$work/output")"
    [[ $notes == notes=?* ]] || fail "Check supplies no notes"
    HAS=$both
    good+=("NOTES=${notes#notes=}" DOCKERHUB_USERNAME= DOCKERHUB_TOKEN=)
    refuses "GitHub: no notes" "did not supply" release-github NOTES=
    refuses "GitHub: missing record" "does not show the live record" release-github LIVE=missing
    refuses "GitHub: different record" "differs from" release-github "PINNED=${record/evidence/cleanup}"
    SUITE_NOW='[]' refuses "GitHub: no suite" "$none" release-github
    after_tag release-github
    echo "[{\"ref\":\"refs/tags/$release\",\"object\":{\"type\":\"commit\",\"sha\":\"$scripts_sha\"}}]" >"$work/ref"
    for script in release-check release-github; do
      refuses "$script: conflicting tag" "free Git tag" "$script"
    done
    rm "$work/ref"
    echo '[{}]' >"$work/releases"
    refuses "GitHub: unclear release list" "clear release state" release-github
    rm "$work/releases"

    # The selected person is the author, so the job never publishes, also with equal workflow files.
    by_hand="A person must create the Git tag and the GitHub Release"
    refuses "GitHub: by hand, nothing exists" "$by_hand" release-github BY_HAND=true
    echo "[{\"ref\":\"refs/tags/$release\",\"object\":{\"type\":\"commit\",\"sha\":\"$sha\"}}]" >"$work/ref"
    refuses "GitHub: by hand, only the Git tag exists" "$by_hand" release-github BY_HAND=true
    rm "$work/ref"

    accepts "publish GitHub Release" release-github
    [[ $(grep -c 'gh api --method POST' "$work/calls") == 2 ]] || fail "GitHub: expected one tag and one release"
    body=$(jq -r '.[0].body' "$work/releases")
    for part in "[\`bunnyway/magic-postgres:$release\`](https://hub.docker.com/r/bunnyway/magic-postgres/tags?name=$release)" \
      "$digest" "$rows" "Recheck [TLS]($url/blob/$scripts_sha/docs/outside.md) first." "$url/actions/runs/42" "$url/actions/runs/7" \
      "## Local results" "full suite passes" "$url/commit/$sha" "## Platform results" "required runs pass" \
      "$url/blob/$scripts_sha/docs/maintainers/live-$release.tsv" "$url/blob/$scripts_sha/docs/maintainers/release-gates.md" \
      "TestOptional" "soak/24h" "production-renewal" "Renewal uses a test authority."; do
      [[ $body == *"$part"* ]] || fail "GitHub: no $part"
    done
    [[ $body != *"Old steps"* && $body != *"Other changes"* ]] || fail "GitHub: the notes include unrelated text"
    accepts "repeat GitHub Release" release-github GITHUB_RUN_ID=8
    if grep -q 'gh api --method POST' "$work/calls"; then fail "GitHub: writes again"; fi
    accepts "GitHub: confirm the release by hand" release-github BY_HAND=true
    rm "$work/releases"
    accepts "resume after the Git tag" release-github
    [[ $(grep -c 'gh api --method POST' "$work/calls") == 1 && -s $work/releases ]] || fail "GitHub: cannot resume"
    ;;

  release-page) # The page changes only after both tags have the correct digest.
    after_tag release-page
    HAS=$both
    starts release-page
    only_public_repository release-page
    refuses "page: no user name" "no user name or no token" release-page DOCKERHUB_USERNAME=
    refuses "page: no token" "no user name or no token" release-page DOCKERHUB_TOKEN=
    refuses "page: source of a different commit" "source is from a different commit" release-page "SOURCE_COMMIT=$scripts_sha"

    # Each failure of the page is visible, and says that the image is ready.
    ready="The image has both tags. The page on Docker Hub is not ready."
    bad_texts release-page "$ready The commit has no correct text for it."
    refuses "page: no session" "$ready Docker Hub does not accept the token" release-page HUB_FAILS=session
    page_fails() { # name, message, change
      fails "page: $1" "::error::$ready $2" release-page "$3"
      [[ ! -s $work/summary ]] || fail "page: $1: wrote a result"
      reads_only "page: $1"
    }
    page_fails "no right to edit" "Docker Hub does not accept the text" HUB_FAILS=page
    page_fails "old text" "It does not show the new text" 'SHOWN={"description":"old","full_description":"old"}'
    page_fails "unclear answer" "It does not show the new text" 'SHOWN={}'

    # The summary has the README at the commit of the release, also if this README has a clone.
    summary_links() {
      grep -qxF "https://hub.docker.com/r/bunnyway/magic-postgres has the [README of \`$release\`]($files/README.md)." "$work/summary" || fail "page: the summary has no link to the README $1"
    }
    accepts "page" release-page
    page=$(jq -r .full_description "$work/calls.page")
    files=https://github.com/BunnyWay/magic-postgres/blob/$sha
    # Only the links to files change, and each of them does.
    [[ ${page//"]($files/"/"]("} == "$(<"$work/source/README.md")" ]] || fail "page: more than the links is different"
    if grep -oE '\]\([^)]*\)' <<<"$page" | grep -vE '^\]\((https://[^ ]+|#[a-z0-9-]+)\)$'; then fail "page: a link does not work on Docker Hub"; fi
    # Each form of a link, and a code block. These lines are our own, so the README can change its links.
    source_files "$work/forms"
    printf '%s\n' '![a](docs/a.png) [![b](b.png)](docs/b.md#c-d) [e](https://example.com/e) [g](#g-h)' '```sh' 'echo [f](docs/f.md)' '```' '- a copy: `git clone https://github.com/BunnyWay/magic-postgres`;' >>"$work/forms/README.md"
    accepts "page: forms of links" release-page "SOURCE=$work/forms"
    images=https://raw.githubusercontent.com/BunnyWay/magic-postgres/$sha
    [[ $(jq -r .full_description "$work/calls.page" | tail -6) == "![a]($images/docs/a.png) [![b]($images/b.png)]($files/docs/b.md#c-d) [e](https://example.com/e) [g](#g-h)
\`\`\`sh
echo [f](docs/f.md)
\`\`\`
- a copy: \`git clone https://github.com/BunnyWay/magic-postgres && git -C magic-postgres checkout $sha\`;" ]] || fail "page: wrong form of a link"
    summary_links "with a clone"
    accepts "page" release-page
    [[ $(<"$work/source/README.md") != *"git clone"* ]] || fail "page: no test of a README without a clone"
    summary_links "without a clone"
    grep -qF "image.description=\"$(jq -r .description "$work/calls.page")\"" ../../Dockerfile || fail "page: a different short text"
    [[ $(jq -c keys "$work/calls.page") == '["description","full_description"]' ]] || fail "page: it changes more than the texts"
    reads_only page
    [[ $(grep -c -- '-X PATCH' "$work/calls") == 1 && $(grep -n -- '-X PATCH' "$work/calls" | cut -d: -f1) -gt $(grep -n '^docker buildx imagetools inspect' "$work/calls" | tail -1 | cut -d: -f1) ]] \
      || fail "page: not one change after the check of both tags"
    ;;

  check) # The check of the token only reads.
    starts hub-check
    refuses "check: wrong login" "refuses the login" hub-check LOGIN_FAILS=yes
    refuses "check: no token" "no user name or no token" hub-check DOCKERHUB_TOKEN=
    refuses "check: no answer about the rights" "gives no answer about the rights" hub-check HUB_FAILS=rights
    script=hub-check each_form hub-check "rights" "about the rights is not clear" RIGHTS = "" "{" null '{"token":7}' '{"token":"a"}' '{"token":"a.%.c"}' "$(rights '{}')" "$(rights '{"access":null}')" "$(rights '{"access":[{}]}')" \
      "$(rights "$can_push")$(rights "$can_push")"
    # The token service gives fewer rights without an error.
    for answer in '{"access":[]}' "${can_push/,\"push\"/}" "${can_push/magic-postgres/other}" "${can_push/\"repository\"/\"registry\"}"; do
      fails "check: $answer" "cannot push" hub-check "RIGHTS=$(rights "$answer")"
      grep -qxF "| Push an image | no |" "$work/summary" || fail "check: no clear answer for $answer"
    done
    page() { # answer, changes
      local answer=$1
      shift
      accepts "check: page $answer" hub-check "$@"
      { grep -qxF "| Push an image | yes |" "$work/summary" && grep -qxF "| Change the text of the page | $answer |" "$work/summary"; } \
        || fail "check: wrong answer about the page, not $answer"
    }
    page likely
    # The right to push is not the right to change the page.
    page unknown 'PAGE={"permissions":{"read":true,"write":true,"admin":false}}'
    page unknown 'PAGE={"permissions":{"read":true,"write":false,"admin":false}}'
    page unknown 'PAGE={"permissions":{"read":true,"write":true,"admin":"true"}}'
    page unknown 'PAGE={"message":"forbidden"}'
    page unknown PAGE=
    page unknown HUB_FAILS=session
    accepts "check" hub-check
    hub=https://hub.docker.com/v2 always="curl -q -sS --fail --max-time 20 --retry 3"
    [[ $(cat "$work/calls") == "docker login --username bunnyway --password-stdin
$always -H @- https://auth.docker.io/token?service=registry.docker.io&scope=repository:bunnyway/magic-postgres:pull,push
$always -H Content-Type: application/json --data @- $hub/auth/token
$always -H @- $hub/namespaces/bunnyway/repositories/magic-postgres" ]] || { fail "the check does more than read"; cat "$work/calls"; }
    ;;

  workflows) # Rules of the workflows.
    cd ../workflows
    forbid() { # name, pattern
      if grep -nHE -e "$2" ./*.yml; then fail "$1"; elif [[ $? != 1 ]]; then fail "$1: the search failed"; fi
    }
    # Only the last step of a job can read the secrets, and only in the environment that permits only main.
    [[ $(for file in *; do
      awk -v file="$file" '
        function step() { if (secret) print file ": " environment ": " run; secret = 0; run = "" }
        /^  [a-z]/ {step(); environment = "none"}
        /^    environment: / {environment = $2}
        /^      - / {if (secret) print file ": not the last step"; secret = 0; run = ""}
        / run: / {run = $NF}
        /secrets\./ {secret = 1}
        END {step()}' "$file"
    done) == \
"candidate.yml: docker-hub: .github/scripts/publish.sh
docker-hub-check.yml: docker-hub: .github/scripts/hub-check.sh
release.yml: docker-hub: .github/scripts/release-tag.sh
release.yml: docker-hub: .github/scripts/release-page.sh" ]] || fail "a different step can read a secret"
    if grep -nHE 'secrets|DOCKERHUB' ./*.yml | grep -vE ':[0-9]+:#|:          (DOCKERHUB_(USERNAME|TOKEN)|SUITE_APPROVAL): \$\{\{ secrets\.\1 \}\}$'; then fail "a secret has a different name or a different place"; fi
    [[ $(cat ./*.yml | grep -c 'secrets\.') == 10 && $(cat ./*.yml | grep -c 'environment:') == 4 ]] || fail "unexpected deployment secrets"
    [[ $(grep -hFc 'SUITE_APPROVAL: ${{ secrets.SUITE_APPROVAL }}' candidate.yml release.yml) == $'1\n1' ]] || fail "missing account approval"
    [[ $(grep -hFc 'SUITE_AUTHORS: ${{ vars.SUITE_AUTHORS }}' candidate.yml release.yml) == $'2\n3' ]] || fail "missing suite accounts"
    forbid "a workflow uses the packages of GitHub" 'packages:|ghcr'
    [[ $(awk '
      /^  [a-zA-Z0-9_-]+:/ {job = $1}
      /:[[:space:]]*["\047]?write|write-all/ {print FILENAME, job, $0}' ./*.yml) == \
      "./release.yml github-release:       contents: write" ]] || fail "only GitHub Release can write contents"
    forbid "a trigger runs foreign code with rights" 'pull_request_target|workflow_run|repository_dispatch|issue_comment'
    forbid "a workflow runs on a private runner" 'self-hosted'
    # In a public repository, others can download an artifact, and a pull request can read a cache.
    forbid "a workflow has an artifact or a cache" '-artifact|actions/cache|cache: *true'
    forbid "each step of a job gets the token" '^ {0,9}[A-Za-z_]*(TOKEN|token):'
    if awk '/^      - /{build = 0} /build\.sh/{build = 1} build && /TOKEN|github\.token/' ./*.yml | grep .; then fail "a build gets the token"; fi
    # A pull request from a fork runs its own version of ci.yml and gates.yml. These two get
    # only the right to read the code. A new workflow needs a new line here.
    keys() { sed -n "/^$1:/,/^[a-z]/p" "$2" | grep -oE '^  [a-z_]+:' | tr -d ' :' | xargs; }
    rights() { grep -oE '^ *[a-z-]+: *(read|write|none)( |$)|(read|write)-all|permissions: *\{ *[a-z].*' "$1" | tr -d ' ' | sort -u | xargs; }
    [[ $(for file in *; do echo "$file: $(keys on "$file"): $(rights "$file")"; done) == \
"candidate.yml: workflow_dispatch: contents:read statuses:read
ci.yml: pull_request push: contents:read
docker-hub-check.yml: workflow_dispatch: contents:read
gates.yml: workflow_call: contents:read
release.yml: workflow_dispatch: contents:read contents:write statuses:read
weekly.yml: schedule workflow_dispatch: contents:read" ]] || fail "a workflow has a different start, or different rights"
    if grep -nHE 'github\.token|GITHUB_TOKEN|GH_TOKEN|environment:' ci.yml gates.yml weekly.yml; then
      fail "a workflow for a pull request has a token or an environment"
    fi
    if grep -hE '^ *(- )?uses:' ./*.yml | grep -vE 'uses: (\./\.github/workflows/[a-z]+\.yml|actions/[a-z-]+@[0-9a-f]{40} # v[0-9.]+)$'; then fail "an action has no fixed commit"; fi
    if grep -hE '^ *(- )?run:.*\$\{\{|^ {10,}[^ :#]+ .*\$\{\{' ./*.yml | grep -vE '^ *[A-Za-z0-9_-]+: \$\{\{'; then fail "a script contains an expression"; fi
    [[ $(cat ./*.yml | grep -cE '^      statuses: read( |$)') == 5 ]] || fail "not exactly five rights to read statuses"
    for file in candidate.yml release.yml docker-hub-check.yml; do
      [[ $(sed -n '/^on:/,/^permissions:/p' "$file" | grep -E '^  [a-z]') == "  workflow_dispatch:" ]] || fail "$file: a person is not the only start"
    done
    job() { sed -n "/^  $2:/,/^  [a-z]/p" "$1"; } # file, job
    # The jobs that read as a customer have no token.
    for file in candidate.yml release.yml; do
      if job "$file" verify | grep -E 'TOKEN|github\.token'; then fail "$file: a job that must work without a login has a token"; fi
    done
    # GITHUB_SHA is the commit of the scripts, and not the commit of the image.
    if grep -niE 'github[._]sha' candidate.yml release.yml ../scripts/{lib,authorize,build,publish,verify,release-check,release-tag,release-verify,release-page,release-github,page-text}.sh | grep -vE ':[0-9]+:#|[$]GITHUB_SHA[:/]docs/maintainers/|[$]GITHUB_SHA:CHANGELOG\.md|fixed_links "[$]GITHUB_SHA"'; then fail "a candidate uses the commit of the run"; fi
    [[ $(grep -A2 'ref: ${{ inputs.commit }}' candidate.yml | grep -c 'path: source') == 2 && $(grep -c ' ref:' candidate.yml) == 2 ]] || fail "the source is not the input commit"
    # All scripts of a workflow get the same inputs, and no step changes them.
    [[ $(sed -n '/^env:/,/^$/p' candidate.yml; grep -E '^ {3,}COMMIT:' candidate.yml) == 'env:
  COMMIT: ${{ inputs.commit }}' ]] || fail "a candidate script does not get the input commit"
    [[ $(sed -n '/^env:/,/^$/p' release.yml; grep -E '^ {3,}(COMMIT|DIGEST|TAG|BY_HAND):' release.yml) == 'env:
  COMMIT: ${{ inputs.commit }}
  DIGEST: ${{ inputs.digest }}
  TAG: ${{ inputs.tag }}
  BY_HAND: ${{ inputs.by-hand }}' ]] || fail "a release script does not get the inputs"
    if grep -nE '(gates|build)\.(sh|yml)|setup-go|go (test|run|vet)' candidate.yml release.yml | grep -v '^candidate.yml:.* run: bash .github/scripts/build.sh$'; then fail "a candidate or a release runs the tests again, or a release builds"; fi
    [[ $(grep -c '^          TAG: ${{ inputs.tag }}$' candidate.yml) == 3 ]] || fail "a candidate script does not get the tag"
    [[ $(grep -c '^          PACKAGES: ${{ inputs.package-list }}$' candidate.yml) == 2 ]] || fail "a build does not get the package list of the full suite"
    # The branch input counts only in the first job. All other checks take the branch from the tag.
    [[ $(grep -h 'inputs\.branch' ./*.yml) == '          BRANCH: ${{ inputs.branch }}' ]] || fail "the branch input has a different place"
    [[ $(grep -lx '  group: image-tags' ./*.yml | xargs) == "./candidate.yml ./release.yml" ]] || fail "a candidate and a release can run together"
    [[ $(grep -c ' run:' release.yml) == 5 ]] || fail "the release has a different number of steps"
    [[ $(job release.yml check | grep -cE '^          ref: \$\{\{ inputs\.commit \}\}$|^          path: source$|^          SOURCE: source$') == 3 ]] || fail "the check of a release reads a different README"
    # The page is a separate job after the check of both tags. Its text comes from the commit of the image.
    [[ $(job release.yml page | grep -cE '^    needs: verify$|^          ref: \$\{\{ inputs\.commit \}\}$|^          path: source$|^          SOURCE: source$') == 4 ]] || fail "the page has a different place or source"
    github=$(job release.yml github-release)
    for line in '      - run: bash .github/scripts/release-github.sh' '    needs: [check, verify]' "    if: github.ref == 'refs/heads/main'" \
      '          NOTES: ${{ needs.check.outputs.notes }}'; do
      grep -qxF -- "$line" <<<"$github" || fail "GitHub Release needs the line '$line'"
    done
    grep -qxF '      notes: ${{ steps.check.outputs.notes }}' release.yml || fail "Check must supply the notes"
    if grep -E 'environment:|secrets|DOCKERHUB' <<<"$github"; then fail "GitHub Release can use Docker Hub secrets"; fi
    if grep -q 'continue-on-error' release.yml; then fail "Release can ignore a failure"; fi
    for file in ./*.yml; do
      grep -qx 'permissions: {}' "$file" || fail "$file: rights by default"
      [[ $(grep -c 'uses: actions/checkout@' "$file") == $(grep -c 'persist-credentials: false' "$file") ]] || fail "$file: checkout keeps the token"
      [[ $(grep -c 'runs-on:' "$file") == $(grep -c 'timeout-minutes:' "$file") ]] || fail "$file: a job has no time limit"
    done
    [[ $(grep -lE '^  schedule:' ./*.yml) == ./weekly.yml ]] || fail "a different workflow has a schedule"
    [[ $(grep -HE '^ *(concurrency|group):' ci.yml gates.yml) == 'ci.yml:concurrency:
ci.yml:  group: ci-${{ github.event_name }}-${{ github.event.pull_request.number || github.run_id }}' ]] \
      || fail "CI needs one group per push and one per pull request"
    [[ $(grep -E '^ *cancel-in-progress:' ci.yml) == "  cancel-in-progress: \${{ github.event_name == 'pull_request' }}" ]] \
      || fail "only a pull request update must cancel the previous CI run"
    if grep -nE '^ *(- )?if:|vars\.' ci.yml gates.yml weekly.yml; then fail "CI or the weekly check has a condition, so a result can be missing"; fi
    if grep -nE '^ *(export|environment):' weekly.yml ci.yml; then fail "a check can export or publish"; fi
    ;;

  *) fail "There is no group $group." ;;
esac

[[ $failures == 0 ]] || { echo "$group: $failures failures"; exit 1; }
