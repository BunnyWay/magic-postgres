#!/usr/bin/env bash
# Pushes the built image one time, under a new tag, to the private package.
# It runs no code of the image, and builds nothing.
# Input: COMMIT, ARCHIVE, ARCHIVE_SHA256, IMAGE_ID, PUBLISH_SWITCH, GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_switch
need_format "${ARCHIVE_SHA256:-}" '[0-9a-f]{64}' "The checksum"
need_format "${IMAGE_ID:-}" 'sha256:[0-9a-f]{64}' "The image ID"
need_format "${GITHUB_RUN_ID:-}" '[0-9]+' "The run"
need_format "${GITHUB_RUN_ATTEMPT:-}" '[0-9]+' "The attempt"

sha256sum --check --strict --quiet <<<"$ARCHIVE_SHA256  $ARCHIVE" || refuse "The archive changed after the build."
docker load --quiet --input "$ARCHIVE" >/dev/null
candidate=$PACKAGE:$COMMIT
need_image "$candidate"

# A new tag for each attempt, so no push can move a tag.
tag=candidate-$COMMIT-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT
login
# The last check of the privacy.
need_private_package
existing=$(versions) || refuse "GitHub does not show the versions of the package."
jq -se --arg tag "$tag" 'all(.[]; .tags | index($tag) == null)' <<<"$existing" >/dev/null \
  || refuse "The tag exists already."

docker tag "$candidate" "$REMOTE:$tag"
# The last checks before the push. Keep nothing between these lines.
need_main_history
need_full_suite
docker push --quiet "$REMOTE:$tag" >/dev/null
digest=$(docker image inspect "$REMOTE:$tag" \
  | jq -er --arg remote "$REMOTE@" '[.[0].RepoDigests[] | select(startswith($remote)) | ltrimstr($remote)] | if length == 1 then .[0] else error("not one digest") end') \
  || refuse "The push gave no clear digest."
need_format "$digest" 'sha256:[0-9a-f]{64}' "The digest"
{
  echo "tag=$tag"
  echo "digest=$digest"
} >>"$GITHUB_OUTPUT"
