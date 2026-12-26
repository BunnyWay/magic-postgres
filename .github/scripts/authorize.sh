#!/usr/bin/env bash
# The first job of a candidate. It is cheap, and it runs before the build.
# Input: COMMIT, PUBLISH, TAG (only to publish), BRANCH (only without a tag), GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
[[ -z ${TAG:-} ]] || need_format "$TAG" "$CANDIDATE_TAG" "The tag"
need_history
need_full_suite
case ${PUBLISH:-} in
  true)
    need_format "${TAG:-}" "$CANDIDATE_TAG" "The tag"
    need_next_tag
    echo "Authorized: one build, and one push to Docker Hub. The image is public immediately."
    ;;
  false) echo "Authorized: only the build." ;;
  *) refuse "The publish input has a wrong format." ;;
esac
