#!/bin/bash
# start.sh update|drill|tls|acme|tls-cleanup|access NAME=VALUE...
# Makes the specification of one tool, and starts this tool. access only proves who can read the images. For tls, and for the case production
# of acme, it also makes the second computer, and removes it. The folder tests has the calls. The READMEs of the tools explain each value.
set -euo pipefail
umask 077
what=$1; shift
for pair in "$@"; do declare "$pair"; done
repo=$(cd "$(dirname "$0")/../../.." && pwd)
spec=$folder/spec.json runs=$folder/runs witness=$folder/witness pause=${LIVE_PAUSE:-10} tries=${LIVE_TRIES:-60}
name=$witness/name pod=$witness/pod
golang=docker.io/library/golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a
bunny=(env -i HOME="$home" NO_COLOR=1 PATH=/usr/bin:/bin "$cli") # Like the tools: only the login in the folder home.

json() { timeout 60 "${bunny[@]}" "$@" --profile "$profile" --output json </dev/null 2>/dev/null; }

# The second computer: an app without an endpoint. The command live selects its region. Its name is on the disk before the deploy.
witness_id() { jq -er .id "$witness/.bunny/app.json" 2>/dev/null; }
make_witness() {
  local want have # The tool compares the version too, but only after this deploy.
  read -r want _ <"$repo/test/platform/testdata/help/version.txt"
  have=$(timeout 60 "${bunny[@]}" --version </dev/null 2>/dev/null) && read -r have _ <<<"$have" && [ "$have" = "$want" ] || { echo "the CLI does not have the version $want"; return 1; }
  [ -n "${witness_region:-}" ] || { echo "the second computer has no region"; return 1; }
  mkdir "$witness"
  echo "mpg-tls-witness-$(od -An -N4 -tx1 /dev/urandom | tr -d ' ')" >"$name"
  jq -n --arg name "$(<"$name")" --arg registry "$public_registry" --arg image "$golang" --arg region "$witness_region" '{version: "2026-05-11", app: {name: $name, regions: [$region], scaling: {min: 1, max: 1},
    containers: {go: {registry: $registry, command: ["sleep", "infinity"],
      image: $image}}}}' >"$witness/bunny.jsonc"
  echo "makes the second computer $(<"$name")"
  (cd "$witness" && json apps deploy --container go >/dev/null) || return 1
  local try
  for ((try = 0; try < tries; try++)); do # The platform must show that it runs in the selected region, and only there.
    json apps show --id "$(witness_id)" | jq -er --arg region "$witness_region" '.containerInstances[0].podId as $pod | .overview.regions as $all |
      select($pod != null and ([.regionSettings | .allowedRegionIds[], .requiredRegionIds[]] | unique) == [$region] and
        ([$all[] | select(.pods | length > 0) | .region] | unique) == [$region] and any($all[].pods[]?; .name == $pod)) | $pod' >"$pod" 2>/dev/null && break
    sleep "$pause"
  done
  [ -s "$pod" ] || { echo "no proof that the second computer runs in $witness_region"; return 1; }
  echo "the second computer runs in $witness_region"
  tar -C "$repo" -czf "$witness/src.tar.gz" --exclude='*_test.go' go.mod go.sum internal/tlsconfig test/platform/tls/witness test/platform/tls/cmd/witness
  send "$witness/src.tar.gz" /root/src.tar.gz &&
    limit=600 inside 'mkdir -p /root/src && cd /root/src && tar -xzf ../src.tar.gz && go build -o /root/witness ./test/platform/tls/cmd/witness' >/dev/null &&
    inside '/root/witness -key /root/key' | grep -oE 'key=[0-9a-f]{64}' | tail -n 1 | cut -c 5- >"$witness/public-key" && [ -s "$witness/public-key" ] &&
    echo "the second computer is ready"
}
inside() { # A session can close too early, so it tries three times.
  local try
  for try in 1 2 3; do
    timeout "${limit:-30}" "${bunny[@]}" apps console --id "$(witness_id)" --pod "$(<"$pod")" --container go --profile "$profile" -- sh -c "$1" </dev/null 2>/dev/null && return
  done
  return 1
}
send() { # A command of apps console has 1024 bytes at most, and each one needs some seconds.
  local n=1000 part sum
  inside "rm -rf $2.d; mkdir $2.d" || return 1
  for part in $(base64 -w 850 "$1"); do
    n=$((n + 1))
    inside "printf %s $part > $2.d/$n" &
    [ $((n % 6)) != 0 ] || wait
  done
  wait
  sum=$(sha256sum <"$1") # A lost part changes the sum.
  inside "cat $2.d/* | base64 -d > $2; sha256sum < $2" | grep -q "${sum%% *}"
}
answer() { # The port is open only for a short time.
  local dir
  until dir=$(dirname "$(ls "$runs"/*/witness/request.json 2>/dev/null)") && [ -s "$dir/request.json" ]; do
    kill -0 "$tool" 2>/dev/null || return 0
    sleep 1
  done
  send "$dir/request.json" /root/request.json
  inside 'rm -f /root/answer.json; /root/witness -key /root/key -request /root/request.json -out /root/answer.json' >/dev/null
  inside 'base64 -w 0 /root/answer.json' | base64 -d >"$dir/.answer" && mv "$dir/.answer" "$dir/answer.json"
}
# Ends well only with a proof: no app has the name or the ID. After a deploy without an answer, the
# app can appear late, so it looks for 15 minutes.
remove_witness() {
  [ -s "$name" ] || return 0
  local id='' ids x good=0 need=3 try
  id=$(witness_id) || need=90
  for ((try = 0; try < need + 90; try++)); do
    if ids=$(json apps list | jq -er --arg name "$(<"$name")" --arg id "$id" '[.[] | select(.name == $name or .id == $id) | .id] | join(" ")' 2>/dev/null); then
      good=$((good + 1))
      for x in $ids; do good=0; json apps delete --id "$x" --force >/dev/null || true; done
      if [ -n "$id" ] && ! { json api GET "/mc/apps/$id" || true; } | jq -e '.status == 404' >/dev/null; then good=0; fi
      if [ "$good" -ge "$need" ]; then echo "second computer: gone"; return; fi
    fi
    sleep "$pause"
  done
  echo "second computer: NOT REMOVED"
  return 1
}

# Waits for the process $tool, and passes on a signal. It returns the code of the process.
stopped='' tool=''
wait_for() {
  local code=0
  [ -z "$stopped" ] || kill -TERM "$tool" 2>/dev/null || true
  wait "$tool" || code=$?
  while kill -0 "$tool" 2>/dev/null; do code=0; wait "$tool" || code=$?; done
  return "$code"
}

public() { # The specification has the address of this computer, so it does not stay.
  local authority=null limit=45
  if [ "${case:-}" = renewal ]; then # The image waits up to 19 minutes after a failed renewal.
    limit=60
    tar -C "$repo" -czf "$folder/authority.tar.gz" go.mod go.sum test/platform/tls/authority/main.go
    authority=$(jq -n --arg image "$golang" --arg registry "$public_registry" --arg source "$folder/authority.tar.gz" '{image: $image, registry: $registry, source: $source}')
  fi
  "${bunny[@]}" apps endpoints add --help >"$folder/add.txt"
  "${bunny[@]}" apps endpoints remove --help >"$folder/remove.txt"
  jq -n --arg image "$image" --arg canary "$canary" --arg allow "$(curl -4 -q -sS https://api.ipify.org)" --arg folder "$folder" \
    --arg staging "${staging:-}" --arg profile "$profile" --arg registry "$registry" --argjson usd "$usd" --argjson minutes "$1" --argjson limit "$limit" --argjson authority "$authority" \
    --arg key "$(cat "$witness/public-key" 2>/dev/null)" --arg region "$region" '
    {profile: $profile, registry: $registry, region: $region, minutes: $limit, allowance_usd: $usd, image: $image, canary: $canary, staging: $staging,
     allow: $allow, publish: "anycast", witness_minutes: $minutes, help: {add: ($folder + "/add.txt"), remove: ($folder + "/remove.txt")}} +
    if $authority then {authority: $authority} else {} end + if $key != "" then {witness_key: $key} else {} end' >"$spec"
}

# image_of NAME IMAGE CANARY makes the part of the specification for one image, with the answer of
# Docker Hub to a reader without a login. It asks for the tag, so a digest of a different tag does
# not pass. The tool decides.
image_of() {
  local code token manifest=$folder/$1-manifest.json tag=${2%@*}
  token=$(curl -q -sS "https://auth.docker.io/token?service=registry.docker.io&scope=repository:bunnyway/magic-postgres:pull" | jq -r .token)
  code=$(curl -q -sS -o "$manifest" -w '%{http_code}' -H "Authorization: Bearer $token" \
    -H 'Accept: application/vnd.oci.image.index.v1+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.docker.distribution.manifest.v2+json' \
    "https://registry-1.docker.io/v2/bunnyway/magic-postgres/manifests/${tag#*:}")
  jq -n --arg image "$2" --arg canary "$3" --arg manifest "$manifest" --argjson code "$code" --arg now "$(date -u +%FT%TZ)" \
    '{image: $image, manifest: $manifest, anonymous_status: $code, checked_at: $now, canary: $canary}'
}

access() {
  local one
  for one in "$image" ${previous:+"$previous"}; do
    [ "$(image_of access "$one" '' | jq .anonymous_status)" = 200 ] || { echo "A reader without a login does not get $one"; return 1; }
    [ "$(sha256sum <"$folder/access-manifest.json")" = "${one#*@sha256:}  -" ] || { echo "Docker Hub has a different digest for $one"; return 1; }
  done
  json apps registries list | jq -e --arg id "$public_registry" \
    'any(.[]; (.id | tostring) == $id and .public and .username == null and .hostname == "docker.io")' >/dev/null ||
    { echo "The public registry is not the one of Docker Hub without a login"; return 1; }
}

# with_witness MINUTES COMMAND... starts the tool with a second computer, which gets MINUTES for its answer.
with_witness() {
  local code helper minutes=$1; shift
  trap 'stopped=1; [ -z "$tool" ] || { pkill -TERM -P "$tool"; kill -TERM "$tool"; } 2>/dev/null || true' TERM INT HUP
  trap 'rm -f "$spec"' EXIT
  code=0
  make_witness &
  tool=$!
  wait_for || code=$?
  if [ "$code" = 0 ] && [ -z "$stopped" ]; then
    trap 'stopped=1; kill -TERM "$tool" 2>/dev/null || true' TERM INT HUP
    public "$minutes"
    "$bin/tls" "$@" -spec "$spec" -root "$runs" -cli "$cli" -home "$home" &
    tool=$!
    answer &
    helper=$!
    wait_for || code=$?
    kill "$helper" 2>/dev/null || true
  fi
  remove_witness || code=1
  exit "$code"
}

case $what in
access) access ;;
update)
  initial=$(image_of initial "$previous" "$previous_canary")
  target=$(image_of target "$image" "$canary")
  jq -n --argjson initial "$initial" --argjson target "$target" --arg profile "$profile" --arg registry "$registry" --argjson usd "$usd" --arg region "$region" \
    '{profile: $profile, registry: $registry, region: $region, minutes: 60, allowance_usd: $usd, rollback: $initial.image, initial: $initial, target: $target}' >"$spec"
  exec "$bin/update" run -case "$case" -spec "$spec" -root "$runs" -cli "$cli" -home "$home"
  ;;
drill)
  jq --arg image "$image" --arg size "$size" --arg volume "$volume" --argjson hours "$hours" --argjson usd "$usd" --arg region "$region" '
    .image = $image | .region = $region | .size = $size | .source_volume = $volume | .restore_volume = $volume | .max_hours = $hours |
    .budget.limit = $usd | .budget.allowance = {usd: $usd, source: "The list of the live tests"} |
    if $size == "80GB" then .full_volume = true else . end' \
    "$repo/test/manualrestore/host/scale.example.json" >"$spec"
  exec "$bin/drill" run -dir "$runs/run" -spec "$spec" -cli "$cli" -home "$home" -repo "$repo" -profile "$profile" -registry "$registry"
  ;;
acme)
  # Its app is open to everybody, so the wait is short.
  if [ "$case" = production ]; then with_witness 5 acme -case "$case"; fi
  trap 'stopped=1; [ -z "$tool" ] || kill -TERM "$tool" 2>/dev/null || true' TERM INT HUP
  trap 'rm -f "$spec"' EXIT
  public 0
  "$bin/tls" acme -case "$case" -spec "$spec" -root "$runs" -cli "$cli" -home "$home" &
  tool=$!
  wait_for
  ;;
tls) with_witness 20 run ;;
tls-cleanup)
  code=0
  rm -f "$spec"
  for app in authority database; do # The authority goes first: later, somebody else can have the address of the database.
    for ledger in "$runs"/*/ledger.json; do
      [ -e "$ledger" ] || continue
      if grep -qs '"ports"' "${ledger%/*}/state.json"; then is=authority; else is=database; fi
      [ "$is" = "$app" ] || continue
      "$bin/tls" cleanup -dir "${ledger%/*}" -cli "$cli" -home "$home" || code=1
    done
  done
  remove_witness || code=1
  exit "$code"
  ;;
*) exit 2 ;;
esac
