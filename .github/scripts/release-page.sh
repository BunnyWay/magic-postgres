#!/usr/bin/env bash
# Writes the short text and the page of the repository on Docker Hub. It runs only after
# both tags have the digest of the release. The texts come from the commit of the image,
# so the page shows the settings of this image. It does not change a tag.
# Input: COMMIT, DIGEST, TAG, SOURCE (a checkout of COMMIT), GH_TOKEN, DOCKERHUB_USERNAME,
# DOCKERHUB_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_format "${DIGEST:-}" 'sha256:[0-9a-f]{64}' "The digest"
need_format "${TAG:-}" "$RELEASE_TAG" "The tag"
need_secrets
[[ $(git -C "$SOURCE" rev-parse HEAD) == "$COMMIT" ]] || refuse "The source is from a different commit."
# The links of the page go to the repository on GitHub.
need_public_repository
need_release_tags

# From here, a failure says nothing about the image.
readonly READY="The image has both tags, and is ready. Only the page on Docker Hub is not."

short=$(sed -nE 's/^.*org\.opencontainers\.image\.description="([^"]*)".*$/\1/p' "$SOURCE/Dockerfile") \
  && [[ $short =~ ^[[:print:]]{1,100}$ ]] || refuse "$READY The commit has no correct short text."
texts=$(jq -n --arg short "$short" --rawfile page "$SOURCE/docs/docker-hub.md" '{description: $short, full_description: $page}') \
  || refuse "$READY The commit has no page."

page=$HUB/namespaces/${IMAGE%/*}/repositories/${IMAGE#*/}
session=$(hub_session) || refuse "$READY Docker Hub does not accept the token."
printf 'Authorization: Bearer %s\n' "$session" \
  | ask -X PATCH -H @- -H 'Content-Type: application/json' --data @<(echo "$texts") "$page" >/dev/null \
  || refuse "$READY Docker Hub does not accept the text. The token needs the right to edit the repository."

# Without a login, as a reader. A reader can see a new text a moment later.
for try in 1 2 3 4 5 6; do
  if ask "$page" | jq -e --argjson texts "$texts" '
      def shown: [.description, .full_description | gsub("\r"; "") | sub("\\s+\\z"; "")];
      shown == ($texts | shown)' >/dev/null 2>&1; then break; fi
  [[ $try != 6 ]] || refuse "$READY It does not show the new text."
  sleep "${VERIFY_PAUSE:-10}"
done

{
  echo "### Page on Docker Hub"
  echo
  echo "The page has the text of commit \`$COMMIT\`: https://hub.docker.com/r/$IMAGE"
} >>"$GITHUB_STEP_SUMMARY"
