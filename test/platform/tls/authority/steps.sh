#!/bin/bash
# steps.sh run|cleanup FOLDER
# run: the image gets a certificate of the test authority, and renews it two times. It opens
# public ports, and always cleans up. cleanup: removes what a dead run left.
# The README has the variables: profile, image, registry, and public_registry.
set -euo pipefail
umask 077 # The folder gets the password of the database for a moment.
[ $# = 2 ] && [[ $1 =~ ^(run|cleanup)$ && $2 = /* ]] || { echo "usage: steps.sh run|cleanup /EMPTY/FOLDER"; exit 2; }
folder=$2 cli=$(command -v bunny) repo=$(cd "$(dirname "$0")/../../../.." && pwd) roots=/var/lib/postgresql/test-roots

fail() { echo "steps: $*" >&2; exit 1; }
json() { timeout 120 "$cli" "$@" --profile "$profile" --output json </dev/null 2>/dev/null; }
random() { od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'; }
# Each app has a folder with the ledger and the state of a run of "tls", so "tls cleanup" works there.
dir() { echo "$folder/$(<"$folder/$1.run")"; }
change() { jq "${@:2}" "$1" >"$1.new" && mv "$1.new" "$1"; }
id() { jq -er .app.id "$(dir "$1")/ledger.json"; }
host() { jq -er .endpoint.address "$(dir "$1")/state.json"; }
in_app() { # A session can close too early, so it tries three times.
  local pod out
  for _ in 1 2 3; do
    if pod=$(json apps show --id "$(id "$1")" | jq -er '.containerInstances[0].podId') &&
      out=$(timeout "${limit:-30}" "$cli" apps console --id "$(id "$1")" --pod "$pod" --container "$1" --profile "$profile" -- bash -c "$2" </dev/null 2>/dev/null); then
      printf '%s\n' "$out" | tr -d '\r'
      return
    fi
    sleep 2
  done
  return 1
}
wait_for() { # Up to 5 minutes.
  for _ in {1..60}; do "$@" >/dev/null && return; sleep 5; done
  fail "no success in 5 minutes: ${*:1:2}"
}
address() { # The first public address of the app goes into the state.
  local found
  found=$(json apps endpoints list --id "$(id "$1")" | jq -ce --arg port ":$2" '.[0] | select(.host | test("^[0-9.]+" + $port + "$")) | {id, address: (.host | sub(":.*"; ""))}') &&
    change "$(dir "$1")/state.json" --argjson found "$found" '.endpoint += $found + {state: "owned", seen: true}'
}
book() { # book CONTAINER planned|creating. "planned" says that no command to create the app started.
  local run now at
  run=$(random 4) now=$(date -u +%FT%TZ) at=$folder/$run
  mkdir -p "$at/empty"
  jq -n --arg run "$run" --arg now "$now" --arg state "$2" --arg profile "$profile" --arg image "$image" --arg registry "$registry" '
    {run: $run, class: "platform", began: $now, closed: false, app: {kind: "app", name: "mpg-rel-\($run)-persistence", state: $state, began: $now},
     config: {track: "persistence", profile: $profile, image: $image, registry: $registry, minutes: 45, allowance_usd: 2}}' >"$at/ledger.json"
  jq -n --arg run "$run" --arg now "$now" --arg state "$2" '{run: $run, server_name: "db-\($run).test", acme: true, endpoint: {state: $state, began: $now}}' >"$at/state.json"
  echo "$run" >"$folder/$1.run"
}
deploy() { # deploy CONTAINER SETTINGS [SECRET]. The name is on the disk before the start.
  local at found
  book "$1" creating
  at=$(dir "$1")
  mkdir -p "$at/private/app"
  jq -n --arg name "$(jq -r .app.name "$at/ledger.json")" --arg container "$1" --argjson settings "$2" '
    {version: "2026-05-11", app: {name: $name, regions: ["DE"], scaling: {min: 1, max: 1}, containers: {($container): $settings}}}' >"$at/private/app/bunny.jsonc"
  [ -z "${3:-}" ] || echo "$3" >"$at/private/app/.env"
  (cd "$at/private/app" && json apps deploy --container "$1" >/dev/null) || fail "the deploy of $1 has no good answer"
  found=$(jq -er .id "$at/private/app/.bunny/app.json")
  change "$at/ledger.json" --arg id "$found" '.app += {id: $id, state: "owned"}'
  rm -r "$at/private" # It has the password.
}
remove() { # remove CONTAINER PORT... "tls cleanup" looks only at port 5432, so the ports follow here.
  local app=$1 at found port looks
  shift
  at=$(dir "$app") && profile=$(jq -er .config.profile "$at/ledger.json") || return 1
  # After a lost answer or an interruption, the ID or the address can be unknown.
  for _ in {1..12}; do
    ! host "$app" >/dev/null && jq -e '.closed | not' "$at/ledger.json" >/dev/null || break
    id "$app" >/dev/null || { found=$(json apps list | jq -er --slurpfile book "$at/ledger.json" '.[] | select(.name == $book[0].app.name) | .id') &&
      change "$at/ledger.json" --arg id "$found" '.app += {id: $id, state: "owned"}'; } && address "$app" "$1" || sleep 5
  done
  "$folder/tls" cleanup -dir "$at" -cli "$cli" -home "$HOME" || return 1
  id "$app" >/dev/null || return 0 # The app never existed.
  host "$app" >/dev/null || { echo "$app: nobody read its address, so nobody looked at its ports"; return 1; }
  for port in "$@"; do
    looks=0
    for _ in {1..24}; do
      if timeout 5 bash -c "exec 3<>/dev/tcp/$(host "$app")/$port" 2>/dev/null; then looks=0; else looks=$((looks + 1)); fi
      [ "$looks" -lt 3 ] || break
      sleep 5
    done
    [ "$looks" = 3 ] || { echo "$app: port $port is OPEN"; return 1; }
    echo "$app: port $port is closed"
  done
}
cleanup() { # The authority goes first: later, the address of the database can belong to somebody else.
  local app code=0
  rm -f "$folder/order.env"
  for app in "authority 14000" "db 5432 80"; do
    [ -s "$folder/${app%% *}.run" ] || continue
    # shellcheck disable=SC2086 # The name and its ports are several arguments.
    if remove $app; then echo "${app%% *}: gone"; else echo "${app%% *}: NOT PROVEN. Use: steps.sh cleanup $folder"; code=1; fi
  done
  return "$code"
}
# The certificate that an app sees, or an error. This computer is no good place for the look: the
# platform had nodes without a way from here, but with one from the other app.
look() { in_app "$1" "openssl s_client $3 -connect $2 -CAfile $4 -verify_ip ${2%:*} -verify_return_error </dev/null 2>/dev/null | openssl x509 -noout -serial"; }

if [ "$1" = cleanup ]; then cleanup; exit; fi
[ -d "$folder" ] && [ -z "$(ls -A "$folder")" ] || fail "the folder must exist and be empty"
[ -n "$profile" ] && [ -n "$image" ] && [ -n "$registry" ] && [ -n "$public_registry" ]
cd "$repo" && go build -o "$folder/tls" ./test/platform/tls/cmd/tls
# The cleanup must accept the ledger before an app exists. Here it has nothing to remove.
book check planned
"$folder/tls" cleanup -dir "$(dir check)" -cli "$cli" -home "$HOME" || fail "the cleanup does not accept the image, the registry, or the profile, so there is no deploy"
trap 'exit 1' INT TERM HUP
trap 'code=$?; trap "" INT TERM HUP; cleanup || code=1; exit "$code"' EXIT

echo "# 1. Both apps. Nothing listens on the public ports yet."
deploy authority "$(jq -n --arg registry "$public_registry" '{registry: $registry, command: ["sleep", "infinity"],
  image: "docker.io/library/golang:1.27.5@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a",
  endpoints: [{type: "anycast", name: "directory", ssl: false, ports: [{public: 14000, container: 14000}]}]}')"
wait_for address authority 14000 # The cleanup needs it, also if the next step fails.
deploy db "$(jq -n --arg registry "$registry" --arg image "$image" '{registry: $registry, image: $image, env: {POSTGRES_PASSWORD: "SECRET_POSTGRES_PASSWORD", BACKUPS: "off"},
  endpoints: [{type: "anycast", name: "outside", ssl: false, ports: [{public: 5432, container: 5432}, {public: 80, container: 80}]}],
  volumes: [{name: "postgres-data", mount: "/var/lib/postgresql", size: 1}]}')" "SECRET_POSTGRES_PASSWORD=$(random 24)"
wait_for address db 5432
wait_for in_app authority true
wait_for in_app db 'pg_isready -q'
directory=$(host authority) at=$(host db) allowed=$(curl -4 -q -fsS https://api.ipify.org)

echo "# 2. The authority, only for the address of the database"
n=1000
for part in $(tar -cz go.mod go.sum test/platform/tls/authority/main.go | base64 -w 850); do
  n=$((n + 1))
  in_app authority "mkdir -p /root/parts && printf %s $part >/root/parts/$n" >/dev/null
done
limit=600 in_app authority 'mkdir -p /root/src && cd /root/src && cat ../parts/* | base64 -d | tar -xz && go build -o /root/authority ./test/platform/tls/authority' >/dev/null
in_app authority "cd /root && { pgrep -x authority || (setsid nohup ./authority -address $directory -only $at -life 3m >log 2>&1 &); }; sleep 2; grep directory: log"
in_app authority 'base64 -w 0 /root/trust.pem' | base64 -d >"$folder/trust.pem"

echo "# 3. The trust, one certificate for each command, because a command has 1024 bytes at most"
csplit -s -z -f "$folder/trust-" "$folder/trust.pem" '/BEGIN/' '{*}'
for file in "$folder"/trust-*; do
  in_app db "mkdir -p $roots && echo $(base64 -w 0 "$file") | base64 -d >$roots/${file##*/}.pem" >/dev/null
done
in_app db "cat $roots/*" | cmp - "$folder/trust.pem" || fail "the trust is not on the volume, so there is no request"
wait_for look db "$directory:14000" '' "$roots/trust-00.pem"

echo "# 4. The first request. From here on, port 5432 is open for this computer."
printf '%s\n' "ALLOWED_IPS=$allowed" "ACME_DIRECTORY=https://$directory:14000/dir" ACME_ACCEPT_TERMS=yes \
  ACME_LISTEN=0.0.0.0:80 "ACME_PUBLIC_IPS=$at" ACME_PROFILE=shortlived "SSL_CERT_DIR=$roots" >"$folder/order.env"
json apps env push "$folder/order.env" --id "$(id db)" --container db >/dev/null
rm "$folder/order.env"

echo "# 5. Three different certificates that a client accepts"
serials=''
for _ in {1..32}; do
  sleep 15
  serial=$(look authority "$at:5432" '-starttls postgres' /root/trust.pem) || continue
  [[ $serials = *"$serial "* ]] || { serials+="$serial "; echo "$(date -u +%T) $serial"; }
  [ "$(wc -w <<<"$serials")" -lt 3 ] || break
done
in_app authority 'grep -E "Attempting to validate|Issued|INVALID" /root/log | cut -c1-90' || true
if [ "$(wc -w <<<"$serials")" != 3 ]; then
  json api GET "/mc/apps/$(id db)/logs?search=reason&limit=100" | jq -r '.. | strings' | grep -F '[magic] - The reason' | sort -u || true
  in_app db "cat $roots/*" | cmp - "$folder/trust.pem" && echo "the trust is still on the volume" || true
  fail "too few certificates: $serials"
fi
echo "# 6. The end"
