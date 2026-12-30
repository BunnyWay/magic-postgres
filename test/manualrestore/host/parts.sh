#!/usr/bin/env bash
# Runs one SQL file of the large run with several connections: first its first step, then
# its middle step in all parts at the same time, and then its last step. The package
# scale makes the files. job.sh starts this script, and ends all that is left of it.
set -euo pipefail
umask 077
export LC_ALL=C

file=$1 parts=$2
out=$(mktemp -d)
trap 'rm -rf -- "$out"' EXIT
step() {
  psql -X -U postgres -d postgres -v "first=$1" -v "middle=$2" -v "last=$3" -v "parts=$parts" -v "part=$4" -f "$file"
}

step on off off 0
pids=()
for ((n = 0; n < parts; n++)); do
  step off on off "$n" >"$out/$n" 2>&1 &
  pids+=("$!")
done
# "wait -n" only tells that a part ended. In Bash 5.2 its code can be 127 without an error, if
# the last part ends during the call. "wait" with the ID returns the code of that part.
while ((${#pids[@]} > 0)); do
  wait -n || true
  for n in "${!pids[@]}"; do
    ! kill -0 "${pids[n]}" 2>/dev/null || continue
    code=0
    wait "${pids[n]}" || code=$?
    unset "pids[n]"
    if ((code != 0)); then # The others do not go on for hours.
      cat -- "$out"/*
      exit "$code"
    fi
  done
done
sort -t = -k 2n -- "$out"/* # The lines of the chunks, by their number.
step off off on 0
