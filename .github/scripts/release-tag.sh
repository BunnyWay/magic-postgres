#!/usr/bin/env bash
# Gives the checked digest its release tag, and then the moving tag of the major
# version. It builds nothing, and runs no code of the image.
# If a run stopped between the two tags, a new run writes only the moving tag.
# Input: COMMIT, DIGEST, TAG, GH_TOKEN, DOCKERHUB_USERNAME, DOCKERHUB_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

write_tag() { # tag
  local tagged
  # Without this option, the registry gets a new index with a different digest.
  docker buildx imagetools create --prefer-index=false --tag "$REMOTE:$1" "$REMOTE@$DIGEST" >/dev/null \
    || refuse "The registry does not confirm a tag. Start the same run again."
  tagged=$(registry_digest "$1") || exit 1
  [[ $tagged == "$DIGEST" ]] || refuse "A new tag has a different digest. Do not use it."
}

need_format "${TAG:-}" "$RELEASE_TAG" "The tag"
login
# The last checks before the tags. Keep nothing between these lines.
need_release
[[ -n $fixed ]] || write_tag "$TAG"
# The moving tag is last, so it never points to a digest without a release tag.
write_tag "${TAG%%.*}"
