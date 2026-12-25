#!/usr/bin/env bash
# Tests the release scripts and the rules of the workflows. It replaces gh,
# docker, curl, and go with local stand-ins, so it needs no network and no token.
# The bodies of the stand-ins expand later, on purpose:
# shellcheck disable=SC2016
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/bin"
stand_in() { printf '#!/usr/bin/env bash\necho "%s $*" >>"$CALLS"\n%s\n' "$1" "$2" >"$work/bin/$1" && chmod +x "$work/bin/$1"; }

stand_in gh '
case "$*" in
  *"/versions?per_page=100"*) printf "%s" "$VERSIONS" ;;
  *"orgs/BunnyWay/packages/container/magic-postgres-candidate"*) [[ $PACKAGE_ANSWER != none ]] && printf "%s" "$PACKAGE_ANSWER" ;;
  *"repos/BunnyWay/magic-postgres"*) [[ $REPOSITORY_ANSWER != none ]] && printf "%s" "$REPOSITORY_ANSWER" ;;
  *) exit 9 ;;
esac'
stand_in curl 'printf "%s" "$ANONYMOUS"; [[ $ANONYMOUS != 000 ]]'
stand_in go '[[ "$*" != "$GO_FAILS" ]] || { echo "go failed"; exit 1; }'
stand_in docker '
case "$1" in
  login) [[ $(cat) == "$GH_TOKEN" ]] ;;
  build)
    if [[ "$*" == *magic-postgres-test* ]]; then
      echo build >>"$CALLS.tested"
      [[ $(wc -l <"$CALLS.tested") == 1 ]] && echo sha256:one || echo "$SECOND_BUILD"
    fi ;;
  save) echo image >"$3" ;;
  image)
    case "$*" in
      *.Id*) echo "$LOCAL_ID" ;;
      *revision*) echo "$LOCAL_REVISION" ;;
      *sha256:one) echo "[{\"RootFS\":{\"Layers\":[\"a\"]},\"Config\":{\"Labels\":{\"x\":\"y\"}}}]" ;;
      *ghcr.io*) echo "[{\"RepoDigests\":[\"other@sha256:1\",\"ghcr.io/bunnyway/magic-postgres-candidate@$DIGEST\"]}]" ;;
      *) echo "[{\"RootFS\":{\"Layers\":[\"$CANDIDATE_LAYER\"]},\"Config\":{\"Labels\":null}}]" ;;
    esac ;;
esac'

repeat() { printf "%0.s$1" $(seq "$2"); }
sha=$(repeat a 40)
echo image >"$work/archive"
archive_sum=$(sha256sum "$work/archive")

# The good state. Each case changes one thing.
good=(
  "PATH=$work/bin:$PATH" "CALLS=$work/calls" "HOME=$work" "TMPDIR=$work"
  GITHUB_REPOSITORY=BunnyWay/magic-postgres GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main
  "GITHUB_SHA=$sha" GITHUB_RUN_ID=7 GITHUB_RUN_ATTEMPT=1 GITHUB_ACTOR=person GH_TOKEN=token-for-tests
  "GITHUB_OUTPUT=$work/output" "GITHUB_STEP_SUMMARY=$work/summary"
  "COMMIT=$sha" PUBLISH=true PUBLISH_SWITCH=enabled
  'REPOSITORY_ANSWER={"full_name":"BunnyWay/magic-postgres","private":true,"visibility":"private"}'
  'PACKAGE_ANSWER={"name":"magic-postgres-candidate","package_type":"container","visibility":"private","owner":{"login":"BunnyWay"},"repository":{"full_name":"BunnyWay/magic-postgres","private":true}}'
  ANONYMOUS=403 VERSIONS= GO_FAILS= SECOND_BUILD=sha256:one CANDIDATE_LAYER=a
  "ARCHIVE_SHA256=${archive_sum%% *}" "IMAGE_ID=sha256:$(repeat b 64)" "LOCAL_ID=sha256:$(repeat b 64)" "LOCAL_REVISION=$sha"
  "DIGEST=sha256:$(repeat c 64)" "TAG=candidate-$sha-7-1" VERIFY_PAUSE=0
)
listed='VERSIONS={"digest":"sha256:'$(repeat c 64)'","tags":["candidate-'$sha'-7-1"]}'

failures=0
fail() { echo "FAIL: $1"; failures=$((failures + 1)); }

run() { # script, changes
  local script=$1 archive=$work/archive
  shift
  [[ $script != gates ]] || archive=$work/exported
  rm -f "$work/calls" "$work/calls.tested" "$work/output" "$work/summary" "$work/exported"
  : >"$work/calls"
  env -i "${good[@]}" "ARCHIVE=$archive" "$@" bash "./$script.sh" >"$work/log" 2>&1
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
  if grep -q '^docker push' "$work/calls"; then fail "$name: pushed"; fi
  [[ ! -s $work/output && ! -s $work/summary ]] || fail "$name: wrote a result"
}

# Privacy: each script with package rights has the same refusals.
for script in authorize publish verify; do
  accepts "$script: good state" "$script" "$([[ $script == verify ]] && echo "$listed" || echo X=)"
  refuses "$script: public repository" "repository is not private" "$script" 'REPOSITORY_ANSWER={"full_name":"BunnyWay/magic-postgres","private":false,"visibility":"public"}'
  refuses "$script: internal repository" "repository is not private" "$script" 'REPOSITORY_ANSWER={"full_name":"BunnyWay/magic-postgres","private":true,"visibility":"internal"}'
  refuses "$script: empty repository answer" "repository is not private" "$script" 'REPOSITORY_ANSWER='
  refuses "$script: no repository answer" "does not show the repository" "$script" REPOSITORY_ANSWER=none
  refuses "$script: no package" "does not show the package" "$script" PACKAGE_ANSWER=none
  for change in 's/"visibility":"private"/"visibility":"public"/' 's/"visibility":"private"/"visibility":"internal"/' \
    's/"visibility":"private",//' 's/magic-postgres-candidate/magic-postgres/' 's/BunnyWay\/magic-postgres/BunnyWay\/other/' \
    's/"private":true/"private":false/' 's/,"repository":.*/}/' 's/"login":"BunnyWay"/"login":"Other"/' 's/container/npm/'; do
    answer=$(printf '%s\n' "${good[@]}" | sed -n 's/^PACKAGE_ANSWER=//p' | sed "$change")
    refuses "$script: package $change" "package is not private" "$script" "PACKAGE_ANSWER=$answer"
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
accepts "tests only, before the bootstrap" authorize PUBLISH=false PUBLISH_SWITCH= PACKAGE_ANSWER=none
refuses "switch off" "Publication is off" authorize PUBLISH_SWITCH=
refuses "unknown publish input" "wrong format" authorize PUBLISH=yes
refuses "different commit" "not the newest commit" authorize "COMMIT=$(repeat b 40)"
refuses "short commit" "wrong format" authorize COMMIT=aaaaaaa
# shellcheck disable=SC2016
refuses "code in the commit" "wrong format" authorize 'COMMIT=$(touch '"$work"'/owned)'
[[ ! -e $work/owned ]] || fail "an input ran as code"

# Publication.
refuses "switch off before a second attempt" "Publication is off" publish PUBLISH_SWITCH=
refuses "changed archive" "archive changed" publish "ARCHIVE_SHA256=$(repeat 0 64)"
refuses "different image" "passed the gates" publish "LOCAL_ID=sha256:$(repeat d 64)"
refuses "image of a different commit" "different commit" publish "LOCAL_REVISION=$(repeat b 40)"
refuses "existing tag" "exists already" publish "$listed"
run publish X= || fail "publish"
[[ $(grep -c '^docker push' "$work/calls") == 1 ]] || fail "not exactly one push"
grep -qx "docker push --quiet ghcr.io/bunnyway/magic-postgres-candidate:candidate-$sha-7-1" "$work/calls" || fail "wrong push"
last_check=$(grep -n '^curl' "$work/calls" | tail -1 | cut -d: -f1)
[[ $last_check -lt $(grep -n '^docker push' "$work/calls" | cut -d: -f1) ]] || fail "no privacy check before the push"
if grep -q token-for-tests "$work/calls" "$work/log" "$work/output"; then fail "the token leaked"; fi
[[ -z $(find "$work" -mindepth 1 -name 'tmp.*') ]] || fail "the login stays on the disk"

# Verification.
refuses "digest is not in the list" "do not belong together" verify
refuses "tag moved" "do not belong together" verify "${listed/cccc/dddd}"
refuses "second tag on the digest" "do not belong together" verify "${listed/\"]/\",\"latest\"]}"
refuses "downloaded image is different" "passed the gates" verify "$listed" "LOCAL_ID=sha256:$(repeat d 64)"
run verify "$listed" || fail "verify"
grep -q "magic-postgres-candidate@sha256:$(repeat c 64)" "$work/summary" || fail "no digest in the summary"

# Gates.
run gates X= || { fail "gates"; cat "$work/log"; }
grep -q '^image-id=sha256:' "$work/output" || fail "gates: no image ID"
[[ -s $work/exported ]] || fail "gates: no archive"
if grep -qE '^docker (push|login)|^gh' "$work/calls"; then fail "gates: used the registry"; fi
run gates ARCHIVE= || fail "gates without an archive"
if grep -q '^docker save' "$work/calls"; then fail "gates: exported without a request"; fi
refuses "image changed" "changed during the tests" gates SECOND_BUILD=sha256:two
refuses "candidate is different" "different from the tested image" gates CANDIDATE_LAYER=b
for command in "mod verify" "vet ./..." "test -short -count=1 ./..." "test -count=1 -timeout=45m ./..."; do
  refuses "go $command fails" "go failed" gates "GO_FAILS=$command"
  [[ ! -e $work/exported ]] || fail "go $command fails: exported"
done

# Rules of the workflows.
cd ../workflows
forbid() { # name, pattern
  if grep -nHE "$2" ./*.yml; then fail "$1"; fi
}
forbid "a workflow uses a secret" 'secrets[.[]|secrets: *inherit'
forbid "a trigger runs foreign code with rights" 'pull_request_target|workflow_run|repository_dispatch|issue_comment'
forbid "a workflow runs on a private runner" 'self-hosted'
if grep -hE '^ *(- )?uses:' ./*.yml | grep -vE 'uses: (\./\.github/workflows/[a-z]+\.yml|actions/[a-z-]+@[0-9a-f]{40} # v[0-9.]+)$'; then fail "an action has no fixed commit"; fi
if grep -hE '^ *(- )?run:.*\$\{\{|^ {10,}[^ :#]+ .*\$\{\{' ./*.yml | grep -vE '^ *[A-Za-z0-9_-]+: \$\{\{'; then fail "a script contains an expression"; fi
[[ $(cat ./*.yml | grep -cE ': *write') == 1 ]] || fail "not exactly one write right"
grep -q '^      packages: write' candidate.yml || fail "the write right is in a different workflow"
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
