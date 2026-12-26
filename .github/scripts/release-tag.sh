#!/usr/bin/env bash
# Gives the release tag to the checked digest. It builds nothing, and runs no
# code of the image.
# Input: COMMIT, DIGEST, TAG, PUBLISH_SWITCH, GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_format "${TAG:-}" "$RELEASE_TAG" "The tag"
login
need_free_tag
# The last checks before the tag. Keep nothing between these lines.
need_release
# Without this option, the registry gets a new index with a different digest.
docker buildx imagetools create --prefer-index=false --tag "$REMOTE:$TAG" "$REMOTE@$DIGEST" >/dev/null \
  || refuse "The registry does not confirm the tag. Look at the package before a new run."

# From here, a refusal means that the tag exists, but nobody can use it.
tagged=$(docker buildx imagetools inspect --format '{{.Manifest.Digest}}' "$REMOTE:$TAG") \
  || refuse "The registry does not show the new tag. Do not use it."
[[ $tagged == "$DIGEST" ]] || refuse "The new tag has a different digest. Do not use it."
need_private_package

{
  echo "### Private release tag"
  echo
  echo "\`$REMOTE:$TAG@$DIGEST\`"
  echo
  echo "Commit \`$COMMIT\`. The package is private: this is not a public release."
} >>"$GITHUB_STEP_SUMMARY"
