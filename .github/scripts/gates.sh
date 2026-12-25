#!/usr/bin/env bash
# Runs all tests, and proves that they tested the image of this commit.
# It needs no token, and it never pushes.
# With ARCHIVE, it writes the tested image to this file.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_format "${GITHUB_SHA:-}" '[0-9a-f]{40}' "The commit"
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

# These variables send tests to a real storage zone, or change recorded files.
unset BUNNY_S3_ENDPOINT BUNNY_S3_ZONE BUNNY_S3_KEY RECORD SCALE_DSN
# An attestation contains the time, so each build would have a different ID.
export BUILDX_NO_DEFAULT_ATTESTATIONS=1

go mod verify
go vet ./...
go test -short -count=1 ./...

# The same command as in test/docker, so the cache gives the same image.
tested() { docker build -q --label magic-postgres-test .; }
content() {
  docker image inspect "$1" \
    | jq -ceS '.[0] | {Os, Architecture, Layers: .RootFS.Layers, Config: (.Config | del(.Labels))}'
}

before=$(tested)
go test -count=1 -timeout=45m ./...
after=$(tested)
[[ -n $before && $before == "$after" ]] || refuse "The image changed during the tests."

# The test label marks things to delete, so a candidate must not have it.
candidate=$PACKAGE:$GITHUB_SHA
docker build -q --label "org.opencontainers.image.revision=$GITHUB_SHA" -t "$candidate" . >/dev/null
tested_content=$(content "$before")
candidate_content=$(content "$candidate")
[[ $tested_content == "$candidate_content" ]] || refuse "The candidate is different from the tested image."
echo "The candidate has the content of the tested image."

if [[ -n ${ARCHIVE:-} ]]; then
  docker save --output "$ARCHIVE" "$candidate"
  sum=$(sha256sum "$ARCHIVE")
  id=$(docker image inspect --format '{{.Id}}' "$candidate")
  {
    echo "archive-sha256=${sum%% *}"
    echo "image-id=$id"
  } >>"$GITHUB_OUTPUT"
fi
