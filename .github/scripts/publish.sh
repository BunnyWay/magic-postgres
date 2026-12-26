#!/usr/bin/env bash
# Pushes the built image one time, under a new candidate tag, to Docker Hub.
# It runs no code of the image, and builds nothing.
# The image comes from build.sh in the same job. It never becomes an artifact, so that
# the pushed image is the only copy that others can get.
# Input: COMMIT, TAG, IMAGE_ID, GH_TOKEN, DOCKERHUB_USERNAME, DOCKERHUB_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_format "${IMAGE_ID:-}" 'sha256:[0-9a-f]{64}' "The image ID"
need_format "${TAG:-}" "$CANDIDATE_TAG" "The tag"

candidate=$LOCAL:$COMMIT
need_image "$candidate"

login
# A new attempt refuses the tag of an earlier push, so no push can move a tag.
need_next_tag
need_free_tag

docker tag "$candidate" "$REMOTE:$TAG"
# The last checks before the push. Keep nothing between these lines.
need_main_history
need_full_suite
docker push --quiet "$REMOTE:$TAG" >/dev/null
digest=$(docker image inspect "$REMOTE:$TAG" \
  | jq -er --arg image "$IMAGE@" '[.[0].RepoDigests[] | select(startswith($image)) | ltrimstr($image)] | if length == 1 then .[0] else error("not one digest") end') \
  || refuse "The push gave no clear digest."
need_format "$digest" 'sha256:[0-9a-f]{64}' "The digest"
{
  echo "tag=$TAG"
  echo "digest=$digest"
} >>"$GITHUB_OUTPUT"
