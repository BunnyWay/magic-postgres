#!/usr/bin/env bash
# Reads both tags of a release without a login, as a customer does. Only this script
# reports a release as usable.
# Input: COMMIT, DIGEST, TAG.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_format "${DIGEST:-}" 'sha256:[0-9a-f]{64}' "The digest"
need_format "${TAG:-}" "$RELEASE_TAG" "The tag"

for tag in "$TAG" "${TAG%%.*}"; do
  # A reader can see a new tag a moment later.
  for try in 1 2 3 4 5 6; do
    tagged=$(registry_digest "$tag") || exit 1
    [[ $tagged != "$DIGEST" ]] || break
    [[ $try != 6 ]] || refuse "A tag of the release does not have the digest of the release. Do not use it."
    sleep "${VERIFY_PAUSE:-10}"
  done
done

{
  echo "### Release"
  echo
  echo "\`$IMAGE:$TAG@$DIGEST\`"
  echo
  echo "The tag \`${TAG%%.*}\` has the same digest. Commit \`$COMMIT\`."
} >>"$GITHUB_STEP_SUMMARY"
