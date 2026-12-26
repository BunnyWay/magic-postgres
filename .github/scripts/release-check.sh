#!/usr/bin/env bash
# The first job of a release tag. It compares the tag with the content of the
# image, and has no right to write.
# Input: COMMIT, DIGEST, TAG, PUBLISH_SWITCH, GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_release
login
image=$REMOTE@$DIGEST
docker pull --quiet "$image" >/dev/null || refuse "The image cannot be downloaded."
need_revision "$image"
facts=$(image_facts "$image") || exit 1
need_version "$facts"
echo "$facts"
