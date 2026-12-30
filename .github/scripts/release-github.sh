#!/usr/bin/env bash
# Publish the notes from Check only after Verify. Never update a ref or an existing release.
# If BY_HAND is true, a person publishes, and this script only confirms the result.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_release_input
notes=$(printf '%s' "${NOTES:-}" | base64 -d) && [[ $notes == *"\`$IMAGE:$TAG\`"* && $notes == *"\`$DIGEST\`"* ]] \
  || refuse "Check did not supply the release notes for this image."
need_public_repository
need_release_tags
need_live_results pinned
need_full_suite

tag=$(git_tag_state)
# An empty list means no release. A failed request never does.
releases="repos/$REPOSITORY/releases"
state=$(gh api --paginate "$releases?per_page=100" | jq -ser --arg tag "$TAG" --arg digest "$DIGEST" '
  if length == 0 or any(.[]; type != "array") then error("list") else add end
  | if any(.[]; .tag_name | type != "string") then error("tag") else map(select(.tag_name == $tag)) end
  | if length == 0 then "free"
    elif length == 1 and (.[0] | .draft == false and .prerelease == false and .assets == []
      and (.body | contains($digest))) then "published"
    else error("release") end' 2>/dev/null) || refuse "GitHub does not show a clear release state."

if [[ $state == published ]]; then
  [[ $tag == same ]] || refuse "The GitHub Release has no Git tag."
  exit 0
fi
[[ ${BY_HAND:-} != true ]] \
  || refuse "A person must create the Git tag and the GitHub Release. Read \"Finish the release by hand\" in docs/maintainers/publishing.md."
if [[ $tag == free ]]; then
  gh api --method POST "repos/$REPOSITORY/git/refs" -f "ref=refs/tags/$TAG" -f "sha=$COMMIT" >/dev/null \
    || refuse "GitHub does not confirm the Git tag."
  [[ $(git_tag_state) == same ]] || refuse "The new Git tag must point to the image commit."
fi
gh api --method POST "$releases" -f "tag_name=$TAG" -f "target_commitish=$COMMIT" -f "name=$TAG" -F body=@- <<<"$notes" >/dev/null \
  || refuse "GitHub does not confirm the release."
