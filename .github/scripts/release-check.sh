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

# A beta or a release candidate has no point in its version.
version=$(sed -nE 's/^\| PostgreSQL \| postgres \(PostgreSQL\) ([0-9]+\.[0-9]+) .*/\1/p' <<<"$facts")
[[ -n $version ]] || refuse "The image has no stable PostgreSQL version."
[[ ${TAG%%-*} == "$version" ]] || refuse "The PostgreSQL version in the image is different from the tag."
# Seconds are only for two builds in the same minute.
time=$(sed -n 's/^| Build time (UTC) | \(.*\) |$/\1/p' <<<"$facts" | tr -d ':-')
[[ ${TAG#*-} == "$time" || ${TAG#*-} == "${time%??Z}Z" ]] || refuse "The build time of the image is different from the tag."
echo "$facts"
