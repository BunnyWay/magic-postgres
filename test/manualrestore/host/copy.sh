#!/usr/bin/env bash
# Starts the copy that "recover.sh latest" restored one more time, only with a private
# socket, and checks all of its data with check.sql. job.sh starts it as root.
#
# Lines with "log=" are from the log of the recovery. They have its times.
set +xv
set -euo pipefail
umask 077
export LC_ALL=C

run='' server=''
fail() {
  printf 'result=fail\nreason=%s\n' "$1"
  exit 1
}
cleanup() {
  local code=$?
  trap '' INT TERM HUP
  if [[ -n $server ]] && kill -QUIT "$server" 2>/dev/null; then wait "$server" || true; fi
  [[ -z $run ]] || rm -rf -- "$run"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

here=${0%/*} copy=/var/lib/postgresql/drill/latest
data=$copy/data
[[ -f $copy/evidence && -f $data/global/pg_control && ! -e $data/postmaster.pid && ! -e $data/recovery.signal ]] || fail 'there is no complete copy'

grep -E '^[^ ]+ [^ ]+ UTC \[[0-9]+\] LOG:  (starting (PostgreSQL|backup|archive|point-in-time) |archive recovery complete|database system is ready to accept connections)' \
  "$copy/postgres.log" | sed 's/^/log=/' || fail 'the log of the recovery is not readable'

run=$(mktemp -d /run/drill-XXXXXXXX)
echo 'local all all peer' >"$run/hba"
: >"$run/ident"
: >"$run/postgresql.conf"
chown -R postgres:postgres "$run"
as_postgres() { exec env -i "PATH=$PATH" LC_ALL=C gosu postgres "$@"; }
sql() { (as_postgres psql -X -h "$run" -p 5432 -U postgres -d postgres "$@"); }

# The options of the command are stronger than all files from the source.
arguments=()
for option in config_file="$run/postgresql.conf" hba_file="$run/hba" ident_file="$run/ident" external_pid_file= \
  listen_addresses= unix_socket_directories="$run" unix_socket_permissions=0700 port=5432 ssl=off \
  archive_mode=off archive_command= archive_library= restore_command= primary_conninfo= max_prepared_transactions=1000 \
  shared_preload_libraries= session_preload_libraries= local_preload_libraries= event_triggers=off \
  cron.launch_active_jobs=off max_logical_replication_workers=0 fsync=on full_page_writes=on \
  logging_collector=off log_destination=stderr log_timezone=UTC TimeZone=UTC lc_messages=C; do
  arguments+=(-c "$option")
done
as_postgres postgres -D "$data" "${arguments[@]}" >"$copy/check.log" 2>&1 &
server=$!
begin=$SECONDS
until [[ $(sql -Atqc 'select pg_is_in_recovery()' 2>/dev/null) == f ]]; do
  kill -0 "$server" 2>/dev/null || { server=''; fail 'the copy does not start'; }
  ((SECONDS - begin < 300)) || fail 'the copy does not answer'
  sleep 0.2
done

sql -f - <"$here/check.sql" || fail 'the check of the copy did not end'

kill -INT "$server"
begin=$SECONDS
while kill -0 "$server" 2>/dev/null; do
  ((SECONDS - begin < 120)) || fail 'the copy does not stop'
  sleep 0.1
done
code=0
wait "$server" || code=$?
server=''
[[ $code == 0 ]] || fail 'the copy did not stop cleanly'
