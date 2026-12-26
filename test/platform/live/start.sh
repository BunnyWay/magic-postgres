#!/bin/bash
# start.sh update|drill|tls|acme|tls-cleanup NAME=VALUE...
# Makes the specification of one tool, and starts this tool. For tls, it also makes the second
# computer, and removes it. tests.json has the calls. The READMEs of the tools explain each value.
set -euo pipefail
umask 077
what=$1; shift
for pair in "$@"; do declare "$pair"; done
repo=$(cd "$(dirname "$0")/../../.." && pwd)
spec=$folder/spec.json runs=$folder/runs witness=$folder/witness pause=${LIVE_PAUSE:-10}
name=$witness/name pod=$witness/pod

json() { timeout 60 "$cli" "$@" --profile default --output json </dev/null 2>/dev/null; }

# The second computer: an app in UK without an endpoint. Its name is on the disk before the deploy.
witness_id() { jq -er .id "$witness/.bunny/app.json" 2>/dev/null; }
make_witness() {
  mkdir "$witness"
  echo "mpg-tls-witness-$(od -An -N4 -tx1 /dev/urandom | tr -d ' ')" >"$name"
  jq -n --arg name "$(<"$name")" '{version: "2026-05-11", app: {name: $name, regions: ["UK"], scaling: {min: 1, max: 1},
    containers: {go: {registry: "1155", command: ["sleep", "infinity"],
      image: "docker.io/library/golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a"}}}}' >"$witness/bunny.jsonc"
  echo "makes the second computer $(<"$name")"
  (cd "$witness" && json apps deploy --container go >/dev/null) || return 1
  local try
  for try in {1..60}; do
    json apps show --id "$(witness_id)" | jq -er '.containerInstances[0].podId' >"$pod" 2>/dev/null && break
    sleep "$pause"
  done
  tar -C "$repo" -czf "$witness/src.tar.gz" --exclude='*_test.go' --exclude='*.md' --exclude=testdata \
    go.mod go.sum internal/tlsconfig test/manualrestore/host test/platform test/scale test/writer
  send "$witness/src.tar.gz" /root/src.tar.gz &&
    limit=600 inside 'mkdir -p /root/src && cd /root/src && tar -xzf ../src.tar.gz && go build -o /root/tls ./test/platform/tls/cmd/tls' >/dev/null &&
    echo "the second computer is ready"
}
inside() { # A session can close too early, so it tries three times.
  local try
  for try in 1 2 3; do
    timeout "${limit:-30}" "$cli" apps exec --id "$(witness_id)" --pod "$(<"$pod")" --container go --profile default -- sh -c "$1" </dev/null 2>/dev/null && return
  done
  return 1
}
send() { # A line of apps exec has 4096 characters at most.
  local n=1000 part sum
  inside "rm -rf $2.d; mkdir $2.d" || return 1
  for part in $(base64 -w 3600 "$1"); do n=$((n + 1)); inside "printf %s $part > $2.d/$n" || return 1; done
  sum=$(sha256sum <"$1")
  inside "cat $2.d/* | base64 -d > $2; sha256sum < $2" | grep -q "${sum%% *}"
}
answer() { # The port is open only for a short time.
  local dir
  until dir=$(dirname "$(ls "$runs"/*/witness/request.json 2>/dev/null)") && [ -s "$dir/request.json" ]; do
    kill -0 "$tool" 2>/dev/null || return 0
    sleep 1
  done
  send "$dir/request.json" /root/request.json
  inside 'rm -f /root/answer.json; /root/tls witness -request /root/request.json -out /root/answer.json' >/dev/null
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
  "$cli" apps endpoints add --help >"$folder/add.txt"
  "$cli" apps endpoints remove --help >"$folder/remove.txt"
  jq -n --arg image "$image" --arg canary "$canary" --arg allow "$(curl -4 -q -sS https://api.ipify.org)" --arg folder "$folder" \
    --argjson usd "$usd" --argjson outside "$outside" --argjson minutes "$1" '
    {profile: "default", registry: "1249", minutes: 45, allowance_usd: $usd, outside_usd: $outside, image: $image, canary: $canary,
     allow: $allow, publish: "anycast", witness_minutes: $minutes, help: {add: ($folder + "/add.txt"), remove: ($folder + "/remove.txt")}}' >"$spec"
}

case $what in
update)
  # The answer to a reader without a login. The tool wants 401 or 403.
  code=$(curl -q -sS -o /dev/null -w '%{http_code}' "https://ghcr.io/token?service=ghcr.io&scope=repository:bunnyway/magic-postgres-candidate:pull")
  jq -n --arg initial "$previous" --arg target "$image" --argjson code "$code" --arg now "$(date -u +%FT%TZ)" \
    --arg one "$previous_canary" --arg two "$canary" --argjson usd "$usd" --argjson outside "$outside" '
    {profile: "default", registry: "1249", minutes: 60, allowance_usd: $usd, outside_usd: $outside, rollback: $initial,
     initial: {image: $initial, manifest: "", anonymous_status: $code, checked_at: $now, canary: $one},
     target: {image: $target, manifest: "", anonymous_status: $code, checked_at: $now, canary: $two}}' >"$spec"
  options=(); [ "$case" = plain ] || options=(-backups)
  exec "$bin/update" run "${options[@]}" -spec "$spec" -root "$runs" -cli "$cli" -home "$home"
  ;;
drill)
  jq --arg image "$image" --arg size "$size" --arg volume "$volume" --argjson hours "$hours" --argjson usd "$usd" --argjson outside "$outside" '
    .image = $image | .size = $size | .source_volume = $volume | .restore_volume = $volume | .max_hours = $hours | .budget.spent = $outside |
    .budget.spent_source = "The sum of the command live" | .budget.allowance = {usd: $usd, source: "The list of the live tests"}' \
    "$repo/test/manualrestore/host/scale-10gb.example.json" >"$spec"
  exec "$bin/drill" run -dir "$runs/run" -spec "$spec" -cli "$cli" -home "$home" -repo "$repo" -profile default -registry 1249
  ;;
acme)
  trap 'stopped=1; [ -z "$tool" ] || kill -TERM "$tool" 2>/dev/null || true' TERM INT HUP
  trap 'rm -f "$spec"' EXIT
  public 0
  "$bin/tls" acme -spec "$spec" -root "$runs" -cli "$cli" -home "$home" &
  tool=$!
  wait_for
  ;;
tls)
  trap 'stopped=1; [ -z "$tool" ] || { pkill -TERM -P "$tool"; kill -TERM "$tool"; } 2>/dev/null || true' TERM INT HUP
  trap 'rm -f "$spec"' EXIT
  code=0
  make_witness &
  tool=$!
  wait_for || code=$?
  if [ "$code" = 0 ] && [ -z "$stopped" ]; then
    trap 'stopped=1; kill -TERM "$tool" 2>/dev/null || true' TERM INT HUP
    public 20
    "$bin/tls" run -spec "$spec" -root "$runs" -cli "$cli" -home "$home" &
    tool=$!
    answer &
    helper=$!
    wait_for || code=$?
    kill "$helper" 2>/dev/null || true
  fi
  remove_witness || code=1
  exit "$code"
  ;;
tls-cleanup)
  code=0
  rm -f "$spec"
  for ledger in "$runs"/*/ledger.json; do
    [ -e "$ledger" ] || continue
    "$bin/tls" cleanup -dir "$(dirname "$ledger")" -cli "$cli" -home "$home" || code=1
  done
  remove_witness || code=1
  exit "$code"
  ;;
*) exit 2 ;;
esac
