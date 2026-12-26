#!/usr/bin/env bash
# Shows what the token of Docker Hub can do. It only reads: it pushes nothing, and
# changes nothing. It fails if the token cannot push to the repository.
# Input: DOCKERHUB_USERNAME, DOCKERHUB_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

# The headers and the body come from a pipe, so no secret is in the list of processes.
ask() { curl -q -sS --fail --max-time 20 --retry 3 "$@"; }

need_start
login

# The answer of the token service contains the rights that it gave. It gives fewer
# rights than we ask for without an error, so only its content counts.
answer=$(printf 'Authorization: Basic %s\n' "$(printf '%s:%s' "$DOCKERHUB_USERNAME" "$DOCKERHUB_TOKEN" | base64 -w0)" \
  | ask -H @- "https://auth.docker.io/token?service=registry.docker.io&scope=repository:$IMAGE:pull,push") \
  || refuse "The token service of Docker gives no answer about the rights."
push=$(jq -ser --arg name "$IMAGE" '
  if length == 1 then .[0].token | split(".")[1] else error("not clear") end
  | gsub("-"; "+") | gsub("_"; "/") | . + ("=" * ((4 - length % 4) % 4) // "") | @base64d | fromjson | .access
  | if type == "array" and all(.[]; (.type | type == "string") and (.name | type == "string") and (.actions | type == "array"))
    then any(.[]; .type == "repository" and .name == $name and (.actions | index("push") != null)) | tostring
    else error("not clear") end' <<<"$answer" 2>/dev/null) \
  || refuse "The answer about the rights is not clear."

# The page is not a condition for a push, so this part never fails the check. For Docker
# Hub, "write" is only the right to push, and the text of the page needs "admin". A token
# of an organization can also have the scope Repository Edit, and the documentation names
# no field that shows it. So there is no clear "yes" or "no" here.
page=unknown
if session=$(jq -n '{identifier: env.DOCKERHUB_USERNAME, secret: env.DOCKERHUB_TOKEN}' \
  | ask -H 'Content-Type: application/json' --data @- "$HUB/auth/token" | jq -er '.access_token | strings' 2>/dev/null); then
  page=$(printf 'Authorization: Bearer %s\n' "$session" \
    | ask -H @- "$HUB/namespaces/${IMAGE%/*}/repositories/${IMAGE#*/}" \
    | jq -er '.permissions | if .admin == true then "likely" else "unknown" end' 2>/dev/null) || page=unknown
fi

{
  echo "### Rights of the Docker Hub token"
  echo
  echo "| Right | Answer |"
  echo "|---|---|"
  echo "| Log in | yes |"
  echo "| Push an image | $([[ $push == true ]] && echo yes || echo no) |"
  echo "| Change the text of the page | $page |"
  echo
  echo "The answer about the page is only a hint. Look for the scope Repository Edit in the settings of the token. Only a change proves the right."
} | tee -a "$GITHUB_STEP_SUMMARY"
[[ $push == true ]] || refuse "The token cannot push to the repository on Docker Hub."
