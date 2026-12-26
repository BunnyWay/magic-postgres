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
for ((n = 0; n < parts; n++)); do
  step off on off "$n" >"$out/$n" 2>&1 &
done
for ((n = 0; n < parts; n++)); do
  code=0
  wait -n || code=$?
  if ((code != 0)); then # The others do not go on for hours.
    cat -- "$out"/*
    exit "$code"
  fi
done
sort -t = -k 2n -- "$out"/* # The lines of the chunks, by their number.
step off off on 0
