#!/usr/bin/env bash
# Writes the short text and the page of the repository on Docker Hub. It runs only after
# both tags have the digest of the release. The texts come from the commit of the image,
# so the page describes this image. It does not change a tag.
# Input: COMMIT, DIGEST, TAG, SOURCE (a checkout of COMMIT), GH_TOKEN, DOCKERHUB_USERNAME,
# DOCKERHUB_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_release_input
need_secrets
need_source
# The links of the page go to the repository on GitHub.
need_public_repository
need_release_tags

# From here, a failure says nothing about the image.
readonly READY="The image has both tags. The page on Docker Hub is not ready."

texts=$(bash "$SCRIPTS/page-text.sh") || refuse "$READY The commit has no correct text for it."

session=$(hub_session) || refuse "$READY Docker Hub does not accept the token."
bearer "$session" \
  | ask -X PATCH -H @- -H 'Content-Type: application/json' --data @<(echo "$texts") "$HUB_REPOSITORY" >/dev/null \
  || refuse "$READY Docker Hub does not accept the text. The token needs the right to edit the repository."

# Without a login, as a reader.
shows_texts() {
  ask "$HUB_REPOSITORY" | jq -e --argjson texts "$texts" '
    def shown: [.description, .full_description | gsub("\r"; "") | sub("\\s+\\z"; "")];
    shown == ($texts | shown)' >/dev/null 2>&1
}
wait_for "$READY It does not show the new text." shows_texts

cat >>"$GITHUB_STEP_SUMMARY" <<END
### Page on Docker Hub

https://hub.docker.com/r/$IMAGE has the [README of \`$TAG\`]($GITHUB/blob/$COMMIT/README.md).
END
