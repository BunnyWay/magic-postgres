#!/usr/bin/env bash
# Builds the candidate from the source of COMMIT. It runs no tests: the full
# suite ran on this commit before. It needs no token, and it never pushes.
# Input: COMMIT, SOURCE (a checkout of COMMIT). With ARCHIVE, it writes the image to
# this file, and TAG must agree with the image.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_commit
[[ $(git -C "$SOURCE" rev-parse HEAD) == "$COMMIT" ]] || refuse "The source is from a different commit."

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
candidate=$PACKAGE:$COMMIT
base=$(build) || exit 1
labeled=$(build --label "org.opencontainers.image.revision=$COMMIT" \
  --label "org.opencontainers.image.base.digest=sha256:$base" -t "$candidate") || exit 1
[[ $labeled == "$base" ]] || refuse "The base image changed during the build."
# "Verify" needs these values after the push, so a missing one must stop here.
facts=$(image_facts "$candidate") || exit 1
echo "$facts"

if [[ -n ${ARCHIVE:-} ]]; then
  need_version "$facts"
  docker save --output "$ARCHIVE" "$candidate"
  sum=$(sha256sum "$ARCHIVE")
  id=$(docker image inspect --format '{{.Id}}' "$candidate")
  {
    echo "archive-sha256=${sum%% *}"
    echo "image-id=$id"
  } >>"$GITHUB_OUTPUT"
fi
