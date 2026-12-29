#!/usr/bin/env bash
# Builds the candidate from the source of COMMIT. It runs no tests: the full
# suite ran on this commit before. It needs no token, and it never pushes.
# Input: COMMIT, SOURCE (a checkout of COMMIT). With TAG, the image is for publish.sh
# in the same job, and the tag must agree with it. With PACKAGES, the package list
# of the full suite, the summary shows the differences.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_commit
need_source
tested=
# CI ran the tests itself, and has no list. "Candidate" always sets PACKAGES, and an empty one is a refusal.
if [[ -v PACKAGES ]]; then tested=$(suite_packages) || exit 1; fi
# A release is its last candidate, so the README must already be the one of the release.
[[ -z ${TAG:-} ]] || TAG=${TAG%.rc*} bash "$(dirname "${BASH_SOURCE[0]}")/page-text.sh" >/dev/null

# An attestation contains the time, so each build would have a different ID.
export BUILDX_NO_DEFAULT_ATTESTATIONS=1
metadata=$(mktemp)
trap 'rm -f "$metadata"' EXIT

# Only the record of the build shows which base image it used.
build() { # options. It prints the digest of the base image.
  docker build -q --metadata-file "$metadata" "$@" "$SOURCE" >/dev/null || refuse "The build failed."
  jq -er '[.. | objects | select(.uri? | strings | startswith("pkg:docker/postgres@")) | .digest.sha256] | unique
    | if length == 1 and (.[0] | test("\\A[0-9a-f]{64}\\z")) then .[0] else error("not one digest") end' "$metadata" 2>/dev/null \
    || refuse "The build does not show its base image."
}

# The second build comes from the cache, and adds the labels.
candidate=$LOCAL:$COMMIT
base=$(build) || exit 1
labeled=$(build --label "org.opencontainers.image.revision=$COMMIT" \
  --label "org.opencontainers.image.base.digest=sha256:$base" -t "$candidate") || exit 1
[[ $labeled == "$base" ]] || refuse "The base image changed during the build."
# "Verify" needs these values after the push, so a missing one must stop here.
facts=$(image_facts "$candidate") || exit 1
echo "$facts"
if [[ -n $tested ]]; then packages=$(image_packages "$candidate") || exit 1; fi

if [[ -n ${TAG:-} ]]; then
  need_version "$facts"
  id=$(docker image inspect --format '{{.Id}}' "$candidate")
  echo "image-id=$id" >>"$GITHUB_OUTPUT"
fi
# A difference stops nothing: the image must get security updates. The summary shows it.
if [[ -n $tested ]]; then package_differences "$tested" "$packages" | tee -a "$GITHUB_STEP_SUMMARY"; fi
