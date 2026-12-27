#!/usr/bin/env bash
# The first job of a release. It compares the tag with the content of the image. It
# has no login at Docker Hub.
# Input: COMMIT, DIGEST, TAG, SOURCE (a checkout of COMMIT), GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_release
# After the tags, nobody can correct the README of this commit.
bash "$(dirname "${BASH_SOURCE[0]}")/page-text.sh" >/dev/null
image=$REMOTE@$DIGEST
docker pull --quiet "$image" >/dev/null || refuse "The image cannot be downloaded."
need_revision "$image"
facts=$(image_facts "$image") || exit 1
need_version "$facts"
echo "$facts"
