#!/usr/bin/env bash
# Downloads the candidate by its digest on a new computer, without a login, and
# compares it with the built image. Only this script reports a candidate as usable.
# Input: COMMIT, TAG, DIGEST, IMAGE_ID.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_candidate_input
need_format "${DIGEST:-}" "$SHA256" "The digest"

only_pair() {
  local existing
  existing=$(hub_tags) || exit 1
  jq -e --arg tag "$TAG" --arg digest "$DIGEST" \
    'map(select(.digest == $digest or .tag == $tag)) == [{tag: $tag, digest: $digest}]' <<<"$existing" >/dev/null
}
wait_for "The tag and the digest do not belong together." only_pair

image=$REMOTE@$DIGEST
docker pull --quiet "$image" >/dev/null || refuse "The candidate cannot be downloaded."
need_image "$image"
facts=$(image_facts "$image") || exit 1
need_version "$facts"

cat >>"$GITHUB_STEP_SUMMARY" <<END
### Candidate

This is a public image for tests, and not a release. Use only the digest:

\`$IMAGE@$DIGEST\`

Commit \`$COMMIT\`, tag \`$TAG\`.

| Evidence | Value in the image |
|---|---|
$facts
END
