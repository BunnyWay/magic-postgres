#!/usr/bin/env bash
# Downloads the candidate by its digest on a new computer, without a login, and
# compares it with the built image. Only this script reports a candidate as usable.
# Input: COMMIT, TAG, DIGEST, IMAGE_ID.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_format "${TAG:-}" "$CANDIDATE_TAG" "The tag"
need_format "${DIGEST:-}" 'sha256:[0-9a-f]{64}' "The digest"
need_format "${IMAGE_ID:-}" 'sha256:[0-9a-f]{64}' "The image ID"

# The list can be a moment behind the push.
for try in 1 2 3 4 5 6; do
  existing=$(hub_tags) || exit 1
  if jq -e --arg tag "$TAG" --arg digest "$DIGEST" \
    'map(select(.digest == $digest or .tag == $tag)) == [{tag: $tag, digest: $digest}]' <<<"$existing" >/dev/null; then
    break
  fi
  [[ $try != 6 ]] || refuse "The tag and the digest do not belong together."
  sleep "${VERIFY_PAUSE:-10}"
done

docker pull --quiet "$REMOTE@$DIGEST" >/dev/null || refuse "The candidate cannot be downloaded."
need_image "$REMOTE@$DIGEST"
facts=$(image_facts "$REMOTE@$DIGEST") || exit 1
need_version "$facts"

{
  echo "### Candidate"
  echo
  echo "This is a public image for tests, and not a release. Use only the digest:"
  echo
  echo "\`$IMAGE@$DIGEST\`"
  echo
  echo "Commit \`$COMMIT\`, tag \`$TAG\`."
  echo
  echo "| Evidence | Value in the image |"
  echo "|---|---|"
  echo "$facts"
} >>"$GITHUB_STEP_SUMMARY"
