#!/usr/bin/env bash
# Reads both tags of a release without a login, as a customer does. Only this script
# reports a release as usable.
# Input: COMMIT, DIGEST, TAG.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_format "${DIGEST:-}" 'sha256:[0-9a-f]{64}' "The digest"
need_format "${TAG:-}" "$RELEASE_TAG" "The tag"

need_release_tags

{
  echo "### Release"
  echo
  echo "\`$IMAGE:$TAG@$DIGEST\`"
  echo
  echo "The tag \`${TAG%%.*}\` has the same digest. Commit \`$COMMIT\`."
} >>"$GITHUB_STEP_SUMMARY"
