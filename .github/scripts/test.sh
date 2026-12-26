#!/usr/bin/env bash
# Tests the release scripts and the rules of the workflows. It replaces gh,
# docker, curl, git, and go with local stand-ins, so it needs no network and no token.
# The bodies of the stand-ins expand later, on purpose:
# shellcheck disable=SC2016
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
stand_in() { printf '#!/usr/bin/env bash\necho "%s $*" >>"$CALLS"\n%s\n' "$1" "$2" >"$work/bin/$1" && chmod +x "$work/bin/$1"; }

# Main and the statuses live in files, so they can change during a script.
stand_in gh '
case "$*" in
  "api --method GET repos/BunnyWay/magic-postgres/git/ref/heads/main") cat "$MAIN"; [[ $MAIN_FAILS == no ]] ;;
  "api --method GET repos/BunnyWay/magic-postgres/compare/$COMMIT...$NEXT") printf "%s" "$COMPARE_ANSWER"; [[ $COMPARE_FAILS == no ]] ;;
  "api --method GET repos/BunnyWay/magic-postgres/commits/$COMMIT/statuses?per_page=100") cat "$STATUSES"; [[ $STATUSES_FAIL == no ]] ;;
  *"/git/"* | *"/compare/"* | *"/commits/"*) exit 9 ;;
  *"/versions?per_page=100"*) printf "%s" "$VERSIONS"; [[ $VERSIONS_FAIL == no ]] ;;
  *"orgs/BunnyWay/packages/container/magic-postgres-candidate"*) [[ ! -e $CALLS.public ]] || PACKAGE_ANSWER=${PACKAGE_ANSWER/\"private\"/\"public\"}
    [[ $PACKAGE_ANSWER != none ]] && printf "%s" "$PACKAGE_ANSWER" ;;
  *"repos/BunnyWay/magic-postgres"*) [[ $REPOSITORY_ANSWER != none ]] && printf "%s" "$REPOSITORY_ANSWER" ;;
  *) exit 9 ;;
esac'
stand_in curl 'printf "%s" "$ANONYMOUS"; [[ $ANONYMOUS != 000 ]]'
stand_in git '[[ "$*" == "-C source rev-parse HEAD" ]] && echo "$SOURCE_COMMIT"'
stand_in go '[[ "$*" != "$GO_FAILS" ]] || { echo "go failed"; exit 1; }'
stand_in docker '
[[ $1 != "$MAIN_MOVES_AT" ]] || cp "$MOVED" "$MAIN"
[[ $1 != "$SUITE_FAILS_AT" ]] || cp "$RED" "$STATUSES"
case "$1" in
  login) [[ $(cat) == "$GH_TOKEN" ]] ;;
  build)
    echo build >>"$CALLS.builds"
    [[ $3 == --metadata-file ]] && printf "%s" "$METADATA" >"$4"
    [[ $(wc -l <"$CALLS.builds") == 1 || -z $SECOND_METADATA ]] || printf "%s" "$SECOND_METADATA" >"$4"
    [[ $BUILD_FAILS == no ]] ;;
  pull) [[ $PULL_FAILS == no ]] ;;
  buildx)
    if [[ $3 == inspect && $4 != --format ]]; then echo "${REGISTRY_ANSWER/TAG/$4}" >&2; [[ $REGISTRY_ANSWER == Name:* ]]; exit; fi
    [[ $3 != "$TAG_FAILS_AT" ]] || exit 1
    [[ $3 != create || $OPENS == no ]] || touch "$CALLS.public"
    [[ $3 != inspect ]] || echo "$TAGGED" ;;
  run) printf "%s" "$VERSION_ROWS"; [[ $RUN_FAILS == no ]] ;;
  image)
    case "$*" in
      *.Id*) echo "$LOCAL_ID" ;;
      *revision*) echo "$LOCAL_REVISION" ;;
      *ghcr.io*) echo "[{\"Created\":\"$CREATED\",\"Config\":{\"Labels\":$LABELS},\"RepoDigests\":[\"other@sha256:1\",\"ghcr.io/bunnyway/magic-postgres-candidate@$DIGEST\"]}]" ;;
      *) echo "[{\"Created\":\"$CREATED\",\"Config\":{\"Labels\":$LABELS}}]" ;;
    esac ;;
esac'

repeat() { printf "%0.s$1" $(seq "$2"); }
sha=$(repeat a 40)
# The commit of the scripts. Each use of it for the image fails a case.
scripts_sha=$(repeat 9 40)
next=$(repeat b 40)
base=sha256:$(repeat e 64)
main_is() { printf '{"ref":"refs/heads/main","object":{"type":"commit","sha":"%s"}}' "$1"; }
main_is "$next" >"$work/moved"
compare() { # status, ahead, behind, merge base
  printf '{"url":"https://api.github.com/repos/BunnyWay/magic-postgres/compare/%s...%s","status":"%s","ahead_by":%s,"behind_by":%s,"base_commit":{"sha":"%s"},"merge_base_commit":{"sha":"%s"}}' \
    "$sha" "$next" "$1" "$2" "$3" "$sha" "$4"
}
ahead=$(compare ahead 2 0 "$sha")
status() { # ID, state, context, commit
  printf '{"id":%s,"state":"%s","context":"%s","url":"https://api.github.com/repos/BunnyWay/magic-postgres/statuses/%s"}' \
    "$1" "$2" "${3:-factory/full-suite}" "${4:-$sha}"
}
green=$(status 5 success)
echo "[$(status 6 failure),$green]" >"$work/red"
rows='| PostgreSQL | postgres (PostgreSQL) 19.0 (Debian 19.0-2.pgdg13+1) |
| Debian | Debian GNU/Linux 13 (trixie), 13.8 |
| Extension packages | postgresql-19-cron 1.6.8-2.pgdg13+1, postgresql-19-pgvector 1.0.0-1.pgdg13+1 |
| pgBackRest | pgBackRest 2.60.2 |'

metadata() { # digest of the base image
  printf '{"buildx.build.provenance":{"materials":[{"uri":"pkg:docker/golang@1","digest":{"sha256":"%s"}},{"uri":"pkg:docker/postgres@19-trixie?platform=linux%%2Famd64","digest":{"sha256":"%s"}}]}}' "$(repeat f 64)" "$1"
}

# The answer for a person. The token of a workflow gets no "repository".
package='{"name":"magic-postgres-candidate","package_type":"container","visibility":"private","owner":{"login":"BunnyWay"},"repository":{"full_name":"BunnyWay/magic-postgres","private":true}}'
workflow_package=${package%,\"repository\"*}\}
private_repository='{"full_name":"BunnyWay/magic-postgres","private":true,"visibility":"private"}'
public_repository='{"full_name":"BunnyWay/magic-postgres","private":false,"visibility":"public"}'

# The versions of the package: "DIGEST TAG..." for each one. The digest is one letter.
versions() {
  local version digest tags
  printf 'VERSIONS='
  for version in "$@"; do
    read -r digest tags <<<"$version"
    printf '{"digest":"sha256:%s","tags":["%s"]}' "$(repeat "$digest" 64)" "${tags// /\",\"}"
  done
}
old="1 candidate-$sha-7-1" canary="2 canary-e8159a0-7" # Tags from before the numbers.
candidate=19.0-v1.rc1 release=19.0-v1

# The good state. Each case changes one thing.
good=(
  "PATH=$work/bin:$PATH" "CALLS=$work/calls" "HOME=$work" "TMPDIR=$work"
  GITHUB_REPOSITORY=BunnyWay/magic-postgres GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
  "GITHUB_SHA=$scripts_sha" GITHUB_RUN_ID=7 GITHUB_RUN_ATTEMPT=1 GITHUB_ACTOR=person GH_TOKEN=token-for-tests
  "GITHUB_OUTPUT=$work/output" "GITHUB_STEP_SUMMARY=$work/summary"
  "COMMIT=$sha" PUBLISH=true PUBLISH_SWITCH=enabled
  "REPOSITORY_ANSWER=$private_repository"
  "PACKAGE_ANSWER=$package"
  "MAIN=$work/main" "MOVED=$work/moved" "NEXT=$next" MAIN_MOVES_AT=never MAIN_FAILS=no "COMPARE_ANSWER=$ahead" COMPARE_FAILS=no
  "STATUSES=$work/statuses" "RED=$work/red" STATUSES_FAIL=no SUITE_FAILS_AT=never "SOURCE_COMMIT=$sha" SOURCE=source
  CREATED=2026-12-25T11:14:05.123456789Z "VERSION_ROWS=$rows" RUN_FAILS=no
  "LABELS={\"org.opencontainers.image.revision\":\"$sha\",\"org.opencontainers.image.base.digest\":\"$base\"}"
  "METADATA=$(metadata "${base#*:}")"
  ANONYMOUS=403 VERSIONS_FAIL=no "REGISTRY_ANSWER=ERROR: TAG: not found" GO_FAILS= SECOND_METADATA= BUILD_FAILS=no
  "IMAGE_ID=sha256:$(repeat b 64)" "LOCAL_ID=sha256:$(repeat b 64)" "LOCAL_REVISION=$sha"
  "DIGEST=sha256:$(repeat c 64)" "TAG=$candidate" VERIFY_PAUSE=0
  "$(versions "3 bootstrap" "$canary" "$old")"
  PULL_FAILS=no TAG_FAILS_AT=never OPENS=no "TAGGED=sha256:$(repeat c 64)"
)
listed=$(versions "$old" "c $candidate")

failures=0
fail() { echo "FAIL: $1"; failures=$((failures + 1)); }

run() { # script, changes. MAIN_NOW and SUITE_NOW are the answers about main and the full suite.
  printf '%s' "${SUITE_NOW-[$green]}" >"$work/statuses"
  printf '%s' "${MAIN_NOW-$(main_is "$sha")}" >"$work/main"
  local script=$1
  shift
  [[ $script != release-* ]] || set -- "$listed" "TAG=$release" "$@"
  rm -f "$work/calls" "$work/calls.public" "$work/calls.builds" "$work/output" "$work/summary"
  : >"$work/calls"
  env -i "${good[@]}" "$@" bash "./$script.sh" >"$work/log" 2>&1
}

accepts() { # name, script, changes
  local name=$1
  shift
  run "$@" || { fail "$name"; cat "$work/log"; }
}

refuses() { # name, message, script, changes
  local name=$1 message=$2
  shift 2
  if run "$@"; then fail "$name: accepted"; fi
  grep -qF -- "$message" "$work/log" || { fail "$name: wrong reason"; cat "$work/log"; }
  if grep -qE '^docker (push|buildx imagetools create)' "$work/calls"; then fail "$name: pushed"; fi
  [[ ! -s $work/output && ! -s $work/summary ]] || fail "$name: wrote a result"
  if grep -q token-for-tests "$work/calls" "$work/log"; then fail "$name: the token leaked"; fi
}

# Privacy: each script with package rights has the same refusals. Only a
# private repository can use the package, and the package can only be private.
for script in authorize publish verify release-check release-tag; do
  accepts "$script: good state" "$script" "$([[ $script == verify ]] && echo "$listed" || echo X=)"
  # Also with a good answer about the package, and before a login or a push.
  for answer in "$package" "$workflow_package" "${package/\"private\":true/\"private\":false}" "${package/\"private\"/\"public\"}"; do
    refuses "$script: public repository" "public repository cannot use the private package" "$script" "REPOSITORY_ANSWER=$public_repository" "PACKAGE_ANSWER=$answer" "$([[ $script == verify ]] && echo "$listed" || echo X=)"
    if grep -q 'orgs/BunnyWay/packages/' "$work/calls"; then fail "$script: a public repository asked for the package"; fi
  done
  for answer in "" "{" null "[$private_repository]" "$private_repository$public_repository" "${private_repository/\"private\"\}/\"internal\"\}}" \
    "${private_repository/true/false}" "${public_repository/false/true}" "${public_repository/false/null}" "${public_repository/,\"visibility\"*/\}}" \
    "${public_repository/magic-postgres/other}"; do
    refuses "$script: repository answer '$answer'" "about the repository is not clear" "$script" "REPOSITORY_ANSWER=$answer"
  done
  refuses "$script: no repository answer" "does not show the repository" "$script" REPOSITORY_ANSWER=none
  refuses "$script: no package" "does not show the package" "$script" PACKAGE_ANSWER=none
  accepts "$script: answer for the workflow token" "$script" "PACKAGE_ANSWER=$workflow_package" "$([[ $script == verify ]] && echo "$listed" || echo X=)"
  for answer in "$package" "$workflow_package"; do
    for change in 'name s/"name":"[^"]*"/"name":"magic-postgres"/' 'name s/"name":"[^"]*",//' \
      'package_type s/"container"/"npm"/' 'package_type s/"package_type":"container",//' \
      'visibility s/"visibility":"private"/"visibility":"public"/' 'visibility s/"visibility":"private"/"visibility":"internal"/' \
      'visibility s/"visibility":"private",//' 'owner.login s/"login":"BunnyWay"/"login":"Other"/' 'owner.login s/"login":"BunnyWay"//'; do
      refuses "$script: package $change" "Wrong field: ${change%% *}." "$script" "PACKAGE_ANSWER=$(sed "${change#* }" <<<"$answer")"
    done
  done
  for change in 'full_name s/"repository":.*/"repository":null}/' 'full_name s/"repository":.*/"repository":{}}/' \
    'full_name s/BunnyWay\/magic-postgres/BunnyWay\/other/' 'private s/"private":true/"private":false/' 'private s/,"private":true//'; do
    refuses "$script: package $change" "Wrong field: repository.${change%% *}." "$script" "PACKAGE_ANSWER=$(sed "${change#* }" <<<"$package")"
  done
  for answer in "" "{" null "[$workflow_package]" "$package$package"; do
    refuses "$script: package answer '$answer'" "about the package is not clear" "$script" "PACKAGE_ANSWER=$answer"
  done
  refuses "$script: anonymous reader" "anonymous reader" "$script" ANONYMOUS=200
  refuses "$script: registry error" "anonymous reader" "$script" ANONYMOUS=500
  refuses "$script: no registry" "does not answer" "$script" ANONYMOUS=000
  refuses "$script: fork" "different repository" "$script" GITHUB_REPOSITORY=person/magic-postgres
  refuses "$script: pull request" "Only a person" "$script" GITHUB_EVENT_NAME=pull_request
  refuses "$script: schedule" "Only a person" "$script" GITHUB_EVENT_NAME=schedule
  refuses "$script: other branch" "Only main" "$script" GITHUB_REF=refs/heads/other
done

# Authorization.
for answer in "$private_repository" "$public_repository"; do
  accepts "build only, without the package" authorize "REPOSITORY_ANSWER=$answer" PUBLISH=false PUBLISH_SWITCH= PACKAGE_ANSWER=none
done
refuses "switch off" "Publication is off" authorize PUBLISH_SWITCH=
refuses "unknown publish input" "wrong format" authorize PUBLISH=yes
refuses "short commit" "wrong format" authorize COMMIT=aaaaaaa
# shellcheck disable=SC2016
refuses "code in the commit" "wrong format" authorize 'COMMIT=$(touch '"$work"'/owned)'
[[ ! -e $work/owned ]] || fail "an input ran as code"

# The live state of main and of the full suite, at the authorization and before the push.
moved=$(main_is "$next")
good_main=$(main_is "$sha")
other=$(repeat d 40)
none="no proof of the full suite"
red="full suite is not green"
for script in authorize publish release-check release-tag; do
  for attempt in 1 2 10; do
    accepts "$script: newest commit, attempt $attempt" "$script" "GITHUB_RUN_ATTEMPT=$attempt"
    MAIN_NOW=$moved accepts "$script: older commit, attempt $attempt" "$script" "GITHUB_RUN_ATTEMPT=$attempt"
    MAIN_NOW=$moved SUITE_NOW='[]' refuses "$script: older commit without a status, attempt $attempt" "$none" "$script" "GITHUB_RUN_ATTEMPT=$attempt"
    MAIN_NOW=$moved refuses "$script: other history, attempt $attempt" "not in the history" "$script" "GITHUB_RUN_ATTEMPT=$attempt" "COMPARE_ANSWER=$(compare diverged 3 1 "$other")"
  done
  refuses "$script: GitHub fails" "does not show main" "$script" MAIN_FAILS=yes
  # shellcheck disable=SC2016
  for answer in "" "{" null "[]" "[$good_main]" "$good_main$good_main" '{"message":"Not Found"}' \
    "${good_main/heads\/main/heads/main2}" "${good_main/\"commit\"/\"tag\"}" "${good_main/$sha/${sha:1}}" \
    "${good_main/$sha/${sha^^}}" "${good_main/$sha/$sha\\n}" "${good_main/\"$sha\"/null}" "${good_main/\"$sha\"/7}" \
    "${good_main/$sha/::notice::\$(touch $work/owned)}"; do
    MAIN_NOW=$answer refuses "$script: main answer '$answer'" "about main is not clear" "$script" X=
    if grep -qF '::notice::' "$work/log"; then fail "$script: printed an answer"; fi
  done
  MAIN_NOW=$moved refuses "$script: main went back" "not in the history" "$script" "COMPARE_ANSWER=$(compare behind 0 2 "$next")"
  MAIN_NOW=$moved refuses "$script: comparison fails" "does not compare" "$script" COMPARE_FAILS=yes
  for answer in "" "{" null "[$ahead]" "$ahead$ahead" '{"message":"Not Found"}' "$(compare identical 0 0 "$sha")" "$(compare unknown 2 0 "$sha")" \
    "$(compare ahead 0 0 "$sha")" "$(compare ahead '"2"' 0 "$sha")" "$(compare ahead 2 1 "$sha")" "$(compare ahead 2 0 "$other")" \
    "$(compare diverged 2 1 "$sha")" "${ahead/\"base_commit\":\{\"sha\":\"$sha/\"base_commit\":\{\"sha\":\"$other}" "${ahead/...$next/...$other}"; do
    MAIN_NOW=$moved refuses "$script: comparison '$answer'" "comparison with main is not clear" "$script" "COMPARE_ANSWER=$answer"
  done

  SUITE_NOW="[$(status 7 failure other/check),$green,$(status 4 failure)]" accepts "$script: green after a failure" "$script" X=
  SUITE_NOW='[]' refuses "$script: no status" "$none" "$script" X=
  SUITE_NOW="[$(status 5 success factory/full-suite-2)]" refuses "$script: only a different check" "$none" "$script" X=
  for state in failure error pending; do
    SUITE_NOW="[$(status 5 "$state")]" refuses "$script: full suite $state" "$red" "$script" X=
    SUITE_NOW="[$(status 6 "$state"),$green]" refuses "$script: $state after green" "$red" "$script" X=
  done
  refuses "$script: the statuses fail" "does not show the statuses" "$script" STATUSES_FAIL=yes
  for answer in "" "[" null "{}" "$green" "[$green][$green]" '{"message":"Not Found"}' "[null]" "[$green,$green]" "[$green,$(status 6 failure)]" \
    "[$(status 5 SUCCESS)]" "[$(status 5 '')]" "[$(status '"5"' success)]" "[$(status 5 success '' "$other")]" "[${green/success/::notice::}]" \
    "[${green/\"context\"/\"name\"}]" "[${green/\"state\"/\"name\"}]"; do
    SUITE_NOW=$answer refuses "$script: status answer '$answer'" "about the full suite is not clear" "$script" X=
    if grep -qF '::notice::' "$work/log"; then fail "$script: printed an answer"; fi
  done
done
MAIN_NOW=$moved SUITE_NOW='[]' refuses "build only: no status" "$none" authorize PUBLISH=false PUBLISH_SWITCH= PACKAGE_ANSWER=none
[[ ! -e $work/owned ]] || fail "an answer ran as code"
for step in image login tag; do
  accepts "main moved forward at docker $step" publish "MAIN_MOVES_AT=$step"
  refuses "main lost the commit at docker $step" "not in the history" publish "MAIN_MOVES_AT=$step" "COMPARE_ANSWER=$(compare diverged 3 1 "$other")"
  refuses "the suite failed at docker $step" "$red" publish "SUITE_FAILS_AT=$step"
done

# Publication.
refuses "switch off before a second attempt" "Publication is off" publish PUBLISH_SWITCH=
refuses "different image" "not the image of the build" publish "LOCAL_ID=sha256:$(repeat d 64)"
refuses "image of a different commit" "different commit" publish "LOCAL_REVISION=$scripts_sha"
run publish X= || fail "publish"
[[ $(grep -c '^docker push' "$work/calls") == 1 ]] || fail "not exactly one push"
grep -qx "docker push --quiet ghcr.io/bunnyway/magic-postgres-candidate:$candidate" "$work/calls" || fail "wrong push"
last_check=$(grep -n '^curl' "$work/calls" | tail -1 | cut -d: -f1)
[[ $last_check -lt $(grep -n '^docker push' "$work/calls" | cut -d: -f1) ]] || fail "no privacy check before the push"
before_push=$(grep -B2 '^docker push' "$work/calls" | head -2)
[[ $before_push == "gh api --method GET repos/BunnyWay/magic-postgres/git/ref/heads/main
gh api --method GET repos/BunnyWay/magic-postgres/commits/$sha/statuses?per_page=100" ]] || fail "main and the full suite are not the last checks before the push"
if grep -q token-for-tests "$work/calls" "$work/log" "$work/output"; then fail "the token leaked"; fi
[[ -z $(find "$work" -mindepth 1 -name 'tmp.*') ]] || fail "the login stays on the disk"

# Verification.
for tag in "" "$release" "candidate-$sha-7-1" 19.0-v1.rc0; do
  refuses "verify: tag '$tag'" "The tag has a wrong format" verify "$listed" "TAG=$tag"
done
refuses "verify: version of the image" "PostgreSQL version in the image is different" verify "$(versions "c 19.1-v1.rc1")" TAG=19.1-v1.rc1
refuses "digest is not in the list" "do not belong together" verify
refuses "tag moved" "do not belong together" verify "${listed/cccc/dddd}"
refuses "second tag on the digest" "do not belong together" verify "$(versions "$old" "c $candidate latest")"
refuses "downloaded image is different" "not the image of the build" verify "$listed" "LOCAL_ID=sha256:$(repeat d 64)"
run verify "$listed" || fail "verify"
grep -q "magic-postgres-candidate@sha256:$(repeat c 64)" "$work/summary" || fail "no digest in the summary"
grep -qF "Commit \`$sha\`, tag \`$candidate\`." "$work/summary" || fail "wrong commit in the summary"
for row in "Build time (UTC) | 2026-12-25T11:14:05Z" "Base image | postgres@$base" "Git revision | $sha" "Debian | Debian GNU"; do
  grep -qF "| $row" "$work/summary" || fail "no row in the summary: $row"
done
grep -q '^docker run .*--network none .*magic-postgres-candidate@sha256:' "$work/calls" || fail "the versions are not from the downloaded image"
bad_facts() { # script, changes
  refuses "$1: no build time" "build time or its base" "$@" CREATED=0001-01-01T00:00:00Z
  refuses "$1: no base image" "build time or its base" "$@" 'LABELS={"org.opencontainers.image.revision":"x"}'
  refuses "$1: the image does not run" "does not show its versions" "$@" RUN_FAILS=yes
  refuses "$1: a version is missing" "are not clear" "$@" "VERSION_ROWS=${rows%$'\n'*}"
  refuses "$1: a version is empty" "are not clear" "$@" "VERSION_ROWS=${rows/pgBackRest 2.60.2/}"
}
bad_facts verify "$listed"
bad_facts build

# Build. It uses the source of the input commit, and runs no tests.
run build X= || { fail "build"; cat "$work/log"; }
grep -q '^image-id=sha256:' "$work/output" || fail "build: no image ID"
if grep -qE '^docker (push|login)|^gh|^go' "$work/calls"; then fail "build: used the registry, or ran tests"; fi
[[ $(grep -c '^docker build .* source$' "$work/calls") == 2 && $(grep -c '^docker build' "$work/calls") == 2 ]] || fail "build: not from the source"
grep -q "^docker build .*image.revision=$sha .*image.base.digest=$base -t magic-postgres-candidate:$sha source$" "$work/calls" || fail "build: wrong labels or tag"
run build TAG= || fail "build without a tag"
for tag in 18.0-v1.rc1 19.1-v1.rc1; do
  refuses "build: version of $tag" "PostgreSQL version in the image is different" build "TAG=$tag"
done
refuses "source of a different commit" "source is from a different commit" build "SOURCE_COMMIT=$scripts_sha"
refuses "no commit" "wrong format" build COMMIT=
refuses "the build fails" "build failed" build BUILD_FAILS=yes
refuses "no base image" "show its base image" build 'METADATA={}'
refuses "base image changed" "changed during the build" build "SECOND_METADATA=$(metadata "$(repeat 0 64)")"

# The candidate tag: the package decides which one is next.
later=$(versions "$old" "4 19.0-v1.rc1" "5 19.0-v1.rc2 19.0-v1")
for script in authorize publish; do
  accepts "$script: first candidate of the second release" "$script" "$later" TAG=19.0-v2.rc1
  accepts "$script: first candidate with a new PostgreSQL" "$script" "$later" TAG=19.1-v2.rc1
  accepts "$script: tenth candidate" "$script" "$(versions "4 19.0-v1.rc8" "5 19.0-v1.rc9" "6 19.0-v1.rc2")" TAG=19.0-v1.rc10
  accepts "$script: second candidate with a new PostgreSQL" "$script" "$listed" TAG=19.1-v1.rc2
  for tag in "" latest 19 19.0 "$release" "candidate-$sha-7-1" 19.0-20261225T1114Z 19.0-v1.rc 19.0-v1.rc0 19.0-v0.rc1 19.0-v01.rc1 \
    19.0-v1.rc01 19-v1.rc1 19rc1-v1.rc1 19.0-v1-rc1 "$candidate"$'\n'; do
    refuses "$script: tag '$tag'" "The tag has a wrong format" "$script" "TAG=$tag"
  done
  for tag in 19.0-v1.rc2 19.0-v2.rc1 19.1-v3.rc1; do
    refuses "$script: $tag is not the first one" "not the next one" "$script" "TAG=$tag"
  done
  for tag in 19.0-v1.rc3 19.0-v2.rc2 19.0-v3.rc1 19.1-v1.rc1 20.0-v1.rc3; do
    refuses "$script: $tag after a release" "not the next one" "$script" "$later" "TAG=$tag"
  done
  refuses "$script: existing tag" "exists already" "$script" "$listed"
  refuses "$script: the candidate has a release tag" "exists already" "$script" "$later"
  refuses "$script: the list fails" "does not show the versions" "$script" VERSIONS_FAIL=yes
done
refuses "wrong list before a push" "list of the versions is not clear" publish VERSIONS=

# The release tag: both jobs refuse a wrong input, an existing tag, a wrong number,
# and each digest that is not the last candidate.
for script in release-check release-tag; do
  refuses "$script: switch off" "Publication is off" "$script" PUBLISH_SWITCH=
  for tag in "" latest 19 19.0 "candidate-$sha-7-1" 19.0-20261225T1114Z 19beta1-v1 19.0-v0 19.0-v01 19.0-1 "$candidate" "$release-1" "$release"$'\n'; do
    refuses "$script: tag '$tag'" "The tag has a wrong format" "$script" "TAG=$tag"
  done
  refuses "$script: no digest" "digest has a wrong format" "$script" DIGEST=
  refuses "$script: a tag as the digest" "digest has a wrong format" "$script" "DIGEST=$release"
  accepts "$script: second candidate" "$script" "$(versions "4 $candidate" "c 19.0-v1.rc2")"
  accepts "$script: second release" "$script" "$(versions "5 19.0-v1.rc1 19.0-v1" "c 19.0-v2.rc1")" TAG=19.0-v2
  refuses "$script: existing tag" "exists already" "$script" "$(versions "4 $release" "c $candidate")"
  refuses "$script: existing tag on this digest" "exists already" "$script" "$(versions "c $candidate $release")"
  for tag in 19.0-v2 19.1-v3; do
    refuses "$script: $tag as the first release" "not the next one" "$script" "TAG=$tag"
  done
  refuses "$script: number of a release with a different PostgreSQL" "not the next one" "$script" "$(versions "4 18.0-v1" "c $candidate")"
  last="not the last candidate"
  refuses "$script: digest of an earlier candidate" "$last" "$script" "$(versions "c $candidate" "4 19.0-v1.rc2")"
  refuses "$script: digest without a candidate tag" "$last" "$script" "$(versions "4 $candidate" "c other")"
  refuses "$script: no candidate" "$last" "$script" "$(versions "$old" "c candidate-$sha-8-1")"
  refuses "$script: digest is not in the list" "$last" "$script" "$(versions "4 $candidate")"
  refuses "$script: the last candidate has a different PostgreSQL" "$last" "$script" "$(versions "4 $candidate" "c 19.1-v1.rc2")"
  for list in VERSIONS= VERSIONS={ VERSIONS=null "$listed${listed#*=}" "$listed"'{"digest":"sha256:1","tags":null}' \
    "$listed"'{"digest":"sha256:1","tags":"'$release'"}' "$listed"'{"message":"Not Found"}'; do
    refuses "$script: list '$list'" "list of the versions is not clear" "$script" "$list"
  done
  refuses "$script: the list fails" "does not show the versions" "$script" VERSIONS_FAIL=yes
done

# The list of GitHub can be old, so the registry has the last word.
for script in publish release-tag; do
  refuses "$script: the registry has the tag" "exists already" "$script" "REGISTRY_ANSWER=Name: TAG"
  for answer in "" "ERROR: TAG: 401 Unauthorized" "ERROR: other: not found"; do
    refuses "$script: registry answer '$answer'" "does not say that the tag is free" "$script" "REGISTRY_ANSWER=$answer"
  done
done

# The tag must agree with the content of the image.
bad_facts release-check
for tag in 18.0-v1 19.1-v1 1.0-v1; do
  refuses "version of $tag" "PostgreSQL version in the image is different" release-check "$(versions "c $tag.rc1")" "TAG=$tag"
done
for version in 19beta1 19rc1 20devel; do
  refuses "version $version" "no stable PostgreSQL version" release-check "VERSION_ROWS=${rows/(PostgreSQL) 19.0/(PostgreSQL) $version}"
done
refuses "release of a different commit" "from a different commit" release-check "LOCAL_REVISION=$scripts_sha"
refuses "no download" "cannot be downloaded" release-check PULL_FAILS=yes
run release-check X= || fail "release check"
if grep -qE '^docker (push|build|buildx|tag)' "$work/calls"; then fail "the release check writes or builds"; fi

run release-tag X= || fail "release tag"
remote=ghcr.io/bunnyway/magic-postgres-candidate
[[ $(grep '^docker' "$work/calls") == "docker login ghcr.io --username person --password-stdin
docker buildx imagetools inspect $remote:$release
docker buildx imagetools create --prefer-index=false --tag $remote:$release $remote@sha256:$(repeat c 64)
docker buildx imagetools inspect --format {{.Manifest.Digest}} $remote:$release" ]] || fail "the release does more than one tag"
[[ $(grep -B1 '^docker buildx imagetools create' "$work/calls" | head -1) == *"/commits/$sha/statuses?per_page=100" ]] || fail "the full suite is not the last check before the tag"
[[ $(tail -1 "$work/calls") == curl* ]] || fail "no privacy check after the tag"
grep -qF "$remote:$release@sha256:$(repeat c 64)" "$work/summary" || fail "no release in the summary"
if grep -q token-for-tests "$work/calls" "$work/log" "$work/summary"; then fail "the token leaked"; fi
[[ -z $(find "$work" -mindepth 1 -name 'tmp.*') ]] || fail "the login stays on the disk"
bad_tag() { # message, change. The tag exists, but no result says that it is usable.
  if run release-tag "$2"; then fail "$2: accepted"; fi
  grep -qF "$1" "$work/log" || { fail "$2: wrong reason"; cat "$work/log"; }
  [[ ! -s $work/summary ]] || fail "$2: wrote a result"
}
bad_tag "does not confirm the tag" TAG_FAILS_AT=create
bad_tag "does not show the new tag" TAG_FAILS_AT=inspect
bad_tag "different digest" "TAGGED=sha256:$(repeat d 64)"
bad_tag "different digest" TAGGED=
bad_tag "Wrong field: visibility." OPENS=yes

# Gates.
accepts "gates" gates X=
for command in "mod verify" "vet ./..." "test -short -count=1 ./..." "test -count=1 -timeout=45m ./..."; do
  refuses "go $command fails" "go failed" gates "GO_FAILS=$command"
done

# Rules of the workflows.
cd ../workflows
forbid() { # name, pattern
  if grep -nHE -e "$2" ./*.yml; then fail "$1"; elif [[ $? != 1 ]]; then fail "$1: the search failed"; fi
}
forbid "a workflow uses a secret" 'secrets[.[]|secrets: *inherit|toJSON\(secrets'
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
"candidate.yml: workflow_dispatch: contents:read packages:read packages:write statuses:read
ci.yml: pull_request push: contents:read
gates.yml: workflow_call: contents:read
release.yml: workflow_dispatch: contents:read packages:read packages:write statuses:read
weekly.yml: schedule: contents:read" ]] || fail "a workflow has a different start, or different rights"
if grep -nHE 'github\.token|GITHUB_TOKEN|GH_TOKEN|environment:' ci.yml gates.yml weekly.yml; then
  fail "a workflow for a pull request has a token or an environment"
fi
if grep -hE '^ *(- )?uses:' ./*.yml | grep -vE 'uses: (\./\.github/workflows/[a-z]+\.yml|actions/[a-z-]+@[0-9a-f]{40} # v[0-9.]+)$'; then fail "an action has no fixed commit"; fi
if grep -hE '^ *(- )?run:.*\$\{\{|^ {10,}[^ :#]+ .*\$\{\{' ./*.yml | grep -vE '^ *[A-Za-z0-9_-]+: \$\{\{'; then fail "a script contains an expression"; fi
[[ $(cat ./*.yml | grep -cE ': *write') == 2 ]] || fail "not exactly two write rights"
[[ $(cat ./*.yml | grep -cE '^      statuses: read( |$)') == 4 ]] || fail "not exactly four rights to read statuses"
for file in candidate.yml release.yml; do
  [[ $(grep -c '^      packages: write' "$file") == 1 && $(grep -c 'statuses:' "$file") == 2 ]] || fail "$file: wrong rights"
  [[ $(sed -n '/^on:/,/^permissions:/p' "$file" | grep -E '^  [a-z]') == "  workflow_dispatch:" ]] || fail "$file: a person is not the only start"
done
# GITHUB_SHA is the commit of the scripts, and not the commit of the image.
if grep -niE 'github[._]sha' candidate.yml release.yml ../scripts/{lib,authorize,build,publish,verify,release-check,release-tag}.sh | grep -v ':[0-9]*:#'; then fail "a candidate uses the commit of the run"; fi
[[ $(grep -A2 'ref: ${{ inputs.commit }}' candidate.yml | grep -c 'path: source') == 2 && $(grep -c ' ref:' candidate.yml) == 2 ]] || fail "the source is not the input commit"
[[ $(grep -c '^          COMMIT: ${{ inputs.commit }}$' candidate.yml) == $(grep -c 'run: bash' candidate.yml) ]] || fail "a script does not get the input commit"
if grep -nE '(gates|build)\.(sh|yml)|setup-go|go (test|run|vet)' candidate.yml release.yml | grep -v '^candidate.yml:.* run: bash .github/scripts/build.sh$'; then fail "a candidate or a release runs the tests again, or a release builds"; fi
[[ $(grep -c '^          TAG: ${{ inputs.tag }}$' candidate.yml) == 3 ]] || fail "a candidate script does not get the tag"
[[ $(grep -lx '  group: image-tags' ./*.yml | xargs) == "./candidate.yml ./release.yml" ]] || fail "a candidate and a release can run together"
for name in commit digest tag; do
  [[ $(grep -c "^          ${name^^}: \${{ inputs.$name }}\$" release.yml) == 2 ]] || fail "a release script does not get the input $name"
done
[[ $(grep -c '^          PUBLISH_SWITCH: ${{ vars.PRIVATE_RELEASE_TAG }}$' release.yml) == 2 && $(grep -c 'run:' release.yml) == 2 ]] || fail "the release has no switch of its own"
for file in ./*.yml; do
  grep -qx 'permissions: {}' "$file" || fail "$file: rights by default"
  [[ $(grep -c 'uses: actions/checkout@' "$file") == $(grep -c 'persist-credentials: false' "$file") ]] || fail "$file: checkout keeps the token"
  [[ $(grep -c 'runs-on:' "$file") == $(grep -c 'timeout-minutes:' "$file") ]] || fail "$file: a job has no time limit"
done
[[ $(grep -lE '^  schedule:' ./*.yml) == ./weekly.yml ]] || fail "a different workflow has a schedule"
grep -qx "    if: vars.WEEKLY_CHECK == 'enabled'" weekly.yml || fail "the weekly check is on by default"
grep -qx "    if: vars.CI_CHECK == 'enabled'" ci.yml || fail "CI is on by default"
if grep -nE '^ *(export|packages|environment):' weekly.yml ci.yml; then fail "a check can export or publish"; fi

[[ $failures == 0 ]] || { echo "$failures failures"; exit 1; }
echo "The release scripts and workflows are correct."
