#!/usr/bin/env bash
# Looks at the volume each 2 seconds, and keeps only the largest and smallest numbers.
# job.sh starts it in both containers of the large run, and "job.sh peak" shows the
# file. A peak between two looks is not in it, so the longest pause is there too.
set -euo pipefail
umask 077
export LC_ALL=C

job=$1 volume=/var/lib/postgresql
[[ -d $job && -d ${PGDATA:-} ]] || { echo 'reason=there is no database'; exit 1; }
first='' most=0 least='' wal=0 waiting=0 looks=0 pause=0 last=$SECONDS
began=$(date -u +%Y-%m-%dT%H:%M:%SZ)
shopt -s nullglob
while :; do
  read -r size used free < <(df --output=size,used,avail -B1 -- "$volume" | tail -n 1)
  # Files can disappear during the look, so an error of these tools is normal.
  folders=("$PGDATA/pg_wal" "$volume"/drill/*/data/pg_wal)
  now=$({ du -sb -- "${folders[@]}" 2>/dev/null || true; } | awk '{ s += $1 } END { printf "%.0f", s }')
  files=$({ find "$PGDATA/pg_wal/archive_status" -name '*.ready' 2>/dev/null || true; } | wc -l)
  first=${first:-$used} least=${least:-$free} looks=$((looks + 1))
  ((used <= most)) || most=$used
  ((free >= least)) || least=$free
  ((now <= wal)) || wal=$now
  ((files <= waiting)) || waiting=$files
  ((SECONDS - last <= pause)) || pause=$((SECONDS - last))
  last=$SECONDS
  cat >"$job/peak.new" <<PEAK
volume_bytes=$size
first_used_bytes=$first
most_used_bytes=$most
least_free_bytes=$least
most_wal_bytes=$wal
most_waiting_files=$waiting
looks=$looks
longest_pause_seconds=$pause
began=$began
ended=$(date -u +%Y-%m-%dT%H:%M:%SZ)
PEAK
  mv -T -- "$job/peak.new" "$job/peak"
  sleep 2
done
