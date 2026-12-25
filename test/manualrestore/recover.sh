#!/usr/bin/env bash
# Restores the drill database into a staging folder, and proves the result.
# Run it as root in the disposable destination. The guide is README.md.
#
#   recover.sh pitr|latest MANIFEST
#
# Only a complete recovery prints "result=pass", and gets the folder MODE. Any
# doubt ends with "result=fail", and the folder keeps the name MODE.partial.
set +xv
set -euo pipefail
umask 077
export LC_ALL=C

run='' server='' child=''
fail() {
  printf 'result=fail\nreason=%s\n' "$1" >&2
  exit 1
}
cleanup() {
  local code=$?
  trap '' INT TERM HUP
  if [[ -n $child ]] && kill -TERM "$child" 2>/dev/null; then wait "$child" || true; fi
  if [[ -n $server ]] && kill -QUIT "$server" 2>/dev/null; then wait "$server" || true; fi
  # The folder has the S3 key.
  [[ -z $run ]] || rm -rf -- "$run"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT TERM HUP

mode=${1:-} manifest=${2:-}
[[ $# == 2 && ($mode == pitr || $mode == latest) ]] || fail 'usage: recover.sh pitr|latest MANIFEST'
[[ $(id -u) == 0 ]] || fail 'run this as root'

# The destination -------------------------------------------------------------

[[ ${DRILL_SOURCE_STOPPED:-} == yes ]] || fail 'stop the source first, then set DRILL_SOURCE_STOPPED=yes'
[[ ${BACKUPS:-} == off ]] || fail 'the destination must have BACKUPS=off'
[[ -f ${PGDATA:-}/global/pg_control ]] || fail 'the destination must have its own empty database'
for name in S3_ENDPOINT S3_BUCKET S3_SECRET_KEY BACKUP_PASSPHRASE; do
  file=${name}_FILE
  [[ -z ${!name:-}${!file:-} ]] || fail "the destination must not have $name"
done

# secret reads NAME, or the file in NAME_FILE, into the variable "secret".
secret() {
  local name=$1 file=${1}_FILE
  if [[ -n ${!file:-} ]]; then
    [[ -z ${!name:-} ]] || fail "$name and $file are both set"
    [[ -f ${!file} && ! -L ${!file} && $(stat -c '%u %a' -- "${!file}") =~ ^0\ [46]00$ ]] || fail "$file must be a file of root with mode 600"
    secret=$(<"${!file}")
  else
    secret=${!name:-}
  fi
  # A new line in a value adds an option to the file of the tool.
  [[ $secret != *[[:cntrl:]]* && $secret != ' '* && $secret != *' ' ]] || fail "$name must be one line, without a space at the ends"
}
secret DRILL_S3_READ_KEY && key=$secret
secret DRILL_PASSPHRASE && passphrase=$secret
unset secret DRILL_S3_READ_KEY DRILL_PASSPHRASE
[[ -n $key ]] || fail 'DRILL_S3_READ_KEY is missing'

endpoint=${DRILL_S3_ENDPOINT:-} bucket=${DRILL_S3_BUCKET:-} name=${DRILL_BACKUP_NAME:-}
[[ $endpoint =~ ^([a-z0-9]+)-s3\.storage\.bunnycdn\.com(:([0-9]{1,5}))?$ ]] || fail 'DRILL_S3_ENDPOINT must be REGION-s3.storage.bunnycdn.com'
region=${BASH_REMATCH[1]} port=${BASH_REMATCH[3]:-443}
[[ $bucket =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || fail 'DRILL_S3_BUCKET is wrong'
[[ $name =~ ^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$ ]] || fail 'DRILL_BACKUP_NAME is wrong'
limit=${DRILL_LIMIT:-1800} patience=${DRILL_PATIENCE:-60} root=${DRILL_DIR:-/var/lib/postgresql/drill}
[[ $limit =~ ^[1-9][0-9]{0,4}$ && $patience =~ ^[0-9]{1,4}$ ]] || fail 'DRILL_LIMIT and DRILL_PATIENCE are seconds'
[[ $root =~ ^(/[A-Za-z0-9_-]+){2,}$ ]] || fail 'DRILL_DIR must be a full path'

# The bounded copy ------------------------------------------------------------

# Only the run with 80 GB on a volume of 100 GB uses this, with DRILL_BOUNDED. It has
# fixed numbers instead of the factor 2, and it needs a living job.sh with a floor. The
# restore writes each file to its last place, so there is one copy, and not two.
# full.go compares these two lines with its own numbers.
bound_floor=6000000000 bound_needs=90156495456 bound_tail=1353400000 bound_own=1073741824
bound_least=75000000000 bound_most=79452660000 bound_volume=95000000000 bound_limit=100000000000 bound_used=1000000000
bounded=${DRILL_BOUNDED:-} keeper=$PPID

# guarded fails without job.sh as the parent, or below this number of free bytes.
guarded() {
  local text parent session free
  read -r text <"/proc/$$/stat" || return 1
  read -r _ parent _ session _ <<<"${text##*) }"
  [[ $parent == "$keeper" && $session == "$keeper" ]] || return 1
  free=$(df --output=avail -B1 -- "$root" | tail -n 1) || return 1
  [[ $free =~ ^\ *[0-9]+$ ]] && ((free >= $1))
}
# keep proves that the parent is the job "latest" of job.sh, with its lock and floor.
keep() {
  local -a words=()
  local lock floor
  mapfile -d '' -t words <"/proc/$keeper/cmdline" || return 1
  [[ ${words[1]:-} == */job.sh && ${words[2]:-} == run && ${words[3]:-} == latest ]] || return 1
  lock=$(readlink -- "/proc/$keeper/fd/9") || return 1
  [[ $lock == /*/latest/lock && -e ${lock%/*}/began ]] || return 1
  ! flock -n "$lock" true || return 1
  # job.sh looks at the volume of its own folder.
  [[ $(stat -c %d -- "$lock") == "$(stat -c %d -- "$PGDATA")" ]] || return 1
  floor=$(tr '\0' '\n' <"/proc/$keeper/environ" | sed -n 's/^DRILL_FLOOR=//p') || return 1
  [[ $floor =~ ^[1-9][0-9]{0,14}$ ]] && ((floor >= bound_floor))
}
if [[ -n $bounded ]]; then
  [[ $mode == latest ]] || fail 'the bounded copy is only for latest'
  [[ $bounded == "$bound_needs" ]] || fail 'DRILL_BOUNDED is not the known number'
  [[ ! -e $root && ! -L $root ]] || fail 'the bounded copy needs a volume without a drill folder'
  keep 2>/dev/null || fail 'the bounded copy needs job.sh with its floor'
fi

# The manifest ----------------------------------------------------------------

lsn='[0-9A-F]{1,8}/[0-9A-F]{1,8}' wal='[0-9A-F]{24}' sum='[0-9a-f]{64}' count='[1-9][0-9]{0,8}'
declare -A m=() pattern=(
  [format]=1 [system_id]='[1-9][0-9]{0,19}' [major]='[1-9][0-9]' [run]='[0-9a-f-]{36}'
  [seed_lsn]=$lsn [wal_lsn]=$lsn [wal_file]=$wal [end_lsn]=$lsn [end_file]=$wal
  [target]='[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{6}\+00'
  [pitr_rows]=$count [pitr_sum]=$sum [latest_rows]=$count [latest_sum]=$sum [complete]=yes
)
[[ -f $manifest ]] || fail 'the manifest does not exist'
while IFS= read -r line || [[ -n $line ]]; do
  [[ $line =~ ^([a-z_]+)=(.*)$ ]] || fail 'the manifest has a wrong line'
  field=${BASH_REMATCH[1]} value=${BASH_REMATCH[2]}
  [[ -n ${pattern[$field]:-} && -z ${m[$field]:-} && $value =~ ^(${pattern[$field]})$ ]] || fail "the manifest has a wrong value for $field"
  m[$field]=$value
done <"$manifest"
for field in "${!pattern[@]}"; do [[ -n ${m[$field]:-} ]] || fail "the manifest has no $field"; done

position() { echo $(((16#${1%/*} << 32) | 16#${1#*/})); }
(($(position "${m[seed_lsn]}") < $(position "${m[wal_lsn]}") && $(position "${m[wal_lsn]}") < $(position "${m[end_lsn]}"))) ||
  fail 'the positions in the manifest have a wrong order'

# The tools -------------------------------------------------------------------

# The tools run as the user postgres, and get no setting of this container.
as_postgres() { exec env -i "PATH=$PATH" LC_ALL=C ${SSL_CERT_FILE:+"SSL_CERT_FILE=$SSL_CERT_FILE"} gosu postgres "$@"; }

# The numbers count, because two users can have the same one.
{ owner=$(id -u postgres) && group=$(id -g postgres); } 2>/dev/null || fail 'the user postgres does not exist'

# create makes one new folder, and never changes a folder that exists. A parent
# folder with the setgid bit adds this bit to a new one. The mode 700 keeps the bit,
# and 00700 removes it. After an error of chown, inspect shows the real owner.
create() {
  mkdir -m 00700 -- "$1" 2>/dev/null || fail "$2 cannot be created"
  chown -h "$owner:$group" -- "$1" 2>/dev/null || true
}
# inspect accepts only a real folder of postgres with mode 700. The reason has the
# numbers, and never the path. The host driver accepts no colon, slash, or bracket.
inspect() {
  local kind='' uid='' gid='' bits=''
  IFS='|' read -r kind uid gid bits < <(stat -c '%F|%u|%g|%a' -- "$1" 2>/dev/null) || true
  [[ "$kind|$uid|$gid|$bits" != "directory|$owner|$group|700" ]] || return 0
  case $kind in
    directory) ;;
    'symbolic link') kind=symlink ;;
    '') kind=unreadable ;;
    *) kind=other ;;
  esac
  fail "$2 must be a folder of postgres with mode 700, type=$kind uid=${uid:-none} gid=${gid:-none} mode=${bits:-none} new=$3 postgres=$owner.$group"
}

partial=$root/$mode.partial final=$root/$mode data=$partial/data
[[ ! -e $partial && ! -L $partial && ! -e $final && ! -L $final ]] || fail "$mode has a staging folder already"
new=no
if [[ ! -e $root && ! -L $root ]]; then
  # Postgres must be able to go through the folders above.
  (umask 022 && mkdir -p -- "${root%/*}") 2>/dev/null || fail 'the folder above DRILL_DIR cannot be created'
  create "$root" DRILL_DIR
  new=yes
fi
inspect "$root" DRILL_DIR "$new"
for folder in "$partial" "$data"; do
  create "$folder" 'the staging folder'
  inspect "$folder" 'the staging folder' yes
done
# Errors of the tools go only here, and never to the output.
log=$partial/tool.log
: >"$log"
# The run folder is not on the volume.
run=$(mktemp -d /run/drill-XXXXXXXX)

{
  printf '[global]\nrepo1-type=s3\nrepo1-path=/magic-postgres/%s/repo\n' "$name"
  printf 'repo1-s3-endpoint=%s\nrepo1-storage-port=%s\nrepo1-s3-region=%s\n' "${endpoint%:*}" "$port" "$region"
  printf 'repo1-s3-bucket=%s\nrepo1-s3-key=%s\nrepo1-s3-key-secret=%s\n' "$bucket" "$bucket" "$key"
  printf 'repo1-s3-uri-style=path\nrepo1-storage-verify-tls=y\n'
  if [[ -n $passphrase ]]; then
    printf 'repo1-cipher-type=aes-256-cbc\nrepo1-cipher-pass=%s\n' "$passphrase"
  fi
  printf 'lock-path=%s\nlog-level-console=off\nlog-level-stderr=warn\nlog-level-file=off\n' "$run"
  printf '\n[main]\npg1-path=%s\n' "$data"
} >"$run/pgbackrest.conf"
unset key passphrase

# Postgres reads each exit code from 1 to 125 as "there are no more changes".
# Only 1 means this. After any other problem, 255 stops Postgres.
cat >"$run/fetch" <<FETCH
#!/bin/sh
end=\$((\$(date +%s) + $patience))
while :; do
  pgbackrest --config=$run/pgbackrest.conf --stanza=main archive-get "\$1" "\$2"
  code=\$?
  [ \$code -le 1 ] && exit \$code
  [ \$(date +%s) -ge \$end ] && exit 255
  sleep 1
done
FETCH
echo 'local all all peer' >"$run/hba"
: >"$run/ident"
: >"$run/postgresql.conf"
chmod 700 "$run/fetch"
chown -R postgres:postgres "$run"

backrest() { (as_postgres timeout -k 10 "$limit" pgbackrest --config="$run/pgbackrest.conf" "$@"); }

# The backups -----------------------------------------------------------------

backrest --stanza=main info --output=json >"$run/info" 2>>"$log" || fail 'the backups are not readable'
found=$(perl -MJSON::PP -e '
  my ($id, $major, $seed, $wal) = splice @ARGV;
  sub at { my ($h, $l) = split "/", shift; (hex($h) << 32) | hex($l) }
  local $/; my $all = decode_json(<STDIN>);
  my $s = $all->[0];
  die if @$all != 1 || $s->{status}{code} != 0 || @{$s->{db}} != 1 || @{$s->{archive}} != 1;
  if ($s->{db}[0]{"system-id"} ne $id || $s->{db}[0]{version} ne $major) { print "other"; exit }
  my @good = grep { !$_->{error} && at($_->{lsn}{start}) >= at($seed) && at($_->{lsn}{stop}) <= at($wal) } @{$s->{backup}};
  if (!@good) { print "none"; exit }
  my $b = $good[-1];
  print join " ", $b->{label}, $b->{archive}{stop}, $b->{info}{size}, $s->{archive}[0]{max}, $b->{archive}{start};
' "${m[system_id]}" "${m[major]}" "${m[seed_lsn]}" "${m[wal_lsn]}" <"$run/info" 2>>"$log") || fail 'the backups are not readable'
[[ $found != other ]] || fail 'the backups are from a different database'
[[ $found != none ]] || fail 'no good backup is between seed.sql and after-backup.sql'
read -r label backup_file size newest begin_file <<<"$found"
[[ $label =~ ^[0-9]{8}-[0-9]{6}F(_[0-9]{8}-[0-9]{6}[DI])?$ && $backup_file =~ ^$wal$ && $size =~ ^[0-9]+$ && $newest =~ ^$wal$ ]] || fail 'the backups are not readable'
timeline=${m[end_file]:0:8}
[[ ${backup_file:0:8} == "$timeline" && ${m[wal_file]:0:8} == "$timeline" && ${newest:0:8} == "$timeline" ]] || fail 'the backups have more than one timeline'
[[ ${m[wal_file]} > $backup_file ]] || fail 'the change files are not after the backup'
[[ ! $newest < ${m[end_file]} ]] || fail 'the last change file is not in S3'

# The list of all files proves that nobody wrote during the recovery.
listing() { backrest --stanza=main repo-ls --recurse --output=json 2>>"$log" | sha256sum; }
before=$(listing) || fail 'the backups are not readable'

# An upload with this key must fail. The place is outside of all backups. Each
# other error proves nothing. The tool cannot try a deletion without a real file.
code=0
said=$(backrest --stanza=main --repo1-path="/magic-postgres-drill-probe/${run##*-}" --pg1-path="$PGDATA" --no-online stanza-create 2>&1) || code=$?
[[ $code != 0 ]] || fail 'the key can write. Use the read-only key.'
[[ $said =~ HTTP\ request\ failed\ with\ 40[13] ]] || fail 'there is no proof that the key is read-only'

# The copy --------------------------------------------------------------------

free=$(df --output=avail -B1 "$data" | tail -n 1)
if [[ -n $bounded ]]; then
  lost='the bounded copy lost job.sh or its free space'
  read -r volume used < <(df --output=size,used -B1 "$data" | tail -n 1)
  ((volume >= bound_volume && volume <= bound_limit)) || fail 'the volume is not the one of the bounded copy'
  ((used <= bound_used)) || fail 'the volume of the bounded copy is not empty'
  [[ $(stat -c %d -- "$data") == "$(stat -c %d -- "$PGDATA")" ]] || fail 'the staging folder is on a different volume'
  ((size >= bound_least && size <= bound_most)) || fail 'the backup does not have the size of the bounded copy'
  # All change files from the start of the backup can be on the volume together.
  segment=$( (as_postgres pg_controldata -D "$PGDATA") 2>>"$log" | sed -n 's/^Bytes per WAL segment: *//p')
  [[ $segment =~ ^[1-9][0-9]{6,9}$ && $begin_file =~ ^$wal$ && ${begin_file:0:8} == "$timeline" ]] || fail 'the size of the change files is not known'
  number() { echo $((16#${1:8:8} * (4294967296 / segment) + 16#${1:16:8})); }
  changes=$((($(number "$newest") - $(number "$begin_file") + 1) * segment))
  ((changes > 0)) || fail 'the size of the change files is not known'
  # This must stay free until the replay. The 1% is for the file system.
  reserve=$((bound_tail + changes + bound_own + bound_floor))
  needs=$((size + size / 100 + reserve))
  ((needs >= bound_needs)) || needs=$bound_needs
  ((free >= needs)) || fail 'the volume is too small for the bounded copy'
else
  ((free > size * 2 + 268435456)) || fail 'the volume is too small'
fi
target=()
if [[ $mode == pitr ]]; then target=(--type=time "--target=${m[target]}" --target-action=promote); fi
begin=$SECONDS
restore=(--stanza=main --set="$label" --target-timeline=current --archive-mode=off "${target[@]}" restore)
if [[ -n $bounded ]]; then
  guarded "$needs" || fail "$lost"
  # In the background, so this script can look each second and end it.
  as_postgres timeout -k 10 "$limit" pgbackrest --config="$run/pgbackrest.conf" "${restore[@]}" >>"$log" 2>"$run/said" &
  child=$!
  while kill -0 "$child" 2>/dev/null; do
    guarded "$reserve" || fail "$lost"
    sleep 1
  done
  code=0
  wait "$child" || code=$?
  child=''
  [[ $code == 0 ]] || { cat "$run/said" >>"$log"; fail 'the backup tool failed'; }
  guarded "$reserve" || fail "$lost"
else
  backrest "${restore[@]}" >>"$log" 2>"$run/said" ||
    { cat "$run/said" >>"$log"; fail 'the backup tool failed'; }
fi
if [[ -s $run/said ]]; then cat "$run/said" >>"$log"; fail 'the backup tool gave a warning'; fi
copied=$((SECONDS - begin))

control() { (as_postgres pg_controldata -D "$data") 2>>"$log" | sed -n "s/^$1: *//p"; }
[[ $(control 'Database system identifier') == "${m[system_id]}" ]] || fail 'the files are from a different database'
[[ -f $data/recovery.signal && -f $data/backup_label && ! -e $data/standby.signal ]] || fail 'the files are not ready for a recovery'
[[ -z $(ls -A "$data/pg_tblspc") ]] || fail 'the drill does not support tablespaces'

[[ -z $bounded || $(control 'Bytes per WAL segment') == "$segment" ]] || fail 'the change files have a different size'

# The replay ------------------------------------------------------------------

# The options of the command are stronger than all files from the source.
options=(
  config_file="$run/postgresql.conf" hba_file="$run/hba" ident_file="$run/ident" external_pid_file=
  listen_addresses= unix_socket_directories="$run" unix_socket_permissions=0700 port=5432 ssl=off
  archive_mode=off archive_command= archive_library= archive_cleanup_command= recovery_end_command=
  restore_command="$run/fetch %f \"%p\"" hot_standby=off primary_conninfo= max_prepared_transactions=1000
  shared_preload_libraries= session_preload_libraries= local_preload_libraries= event_triggers=off
  cron.launch_active_jobs=off max_logical_replication_workers=0
  fsync=on full_page_writes=on ignore_invalid_pages=off zero_damaged_pages=off
  logging_collector=off log_destination=stderr log_min_messages=warning 'log_line_prefix=%m [%p] '
  log_timezone=UTC TimeZone=UTC lc_messages=C
)
arguments=()
for option in "${options[@]}"; do arguments+=(-c "$option"); done
sql() { (as_postgres timeout 60 psql -XAtq -v ON_ERROR_STOP=1 -h "$run" -p 5432 -U postgres -d postgres -c "$1"); }

text=$partial/postgres.log
begin=$SECONDS
as_postgres postgres -D "$data" "${arguments[@]}" >"$text" 2>&1 &
server=$!
until [[ $(sql 'select pg_is_in_recovery()' 2>/dev/null) == f ]]; do
  kill -0 "$server" 2>/dev/null || { server=''; fail 'Postgres ended before the end of the replay'; }
  ((SECONDS - begin < limit)) || fail 'the replay takes too long'
  [[ -z $bounded ]] || guarded "$bound_floor" || fail "$lost"
  sleep 0.2
done
replayed=$((SECONDS - begin))

# The proof -------------------------------------------------------------------

state=$(sql "select concat_ws('|', (select system_identifier from pg_control_system()), left(pg_walfile_name(pg_current_wal_lsn()), 8),
  current_setting('archive_mode'), current_setting('listen_addresses') = '', current_setting('unix_socket_directories'),
  current_setting('recovery_target_time') = '$([[ $mode == latest ]] || echo "${m[target]}")',
  pg_last_xact_replay_timestamp() <= '${m[target]}'::timestamptz)" 2>>"$log") || fail 'Postgres does not answer'
on_time=$([[ $mode == pitr ]] && echo t || echo f)
IFS='|' read -r id new_timeline archive private socket aimed early <<<"$state"
[[ $id == "${m[system_id]}" ]] || fail 'Postgres reports a different database'
((16#$new_timeline > 16#$timeline)) || fail 'Postgres did not begin a new timeline'
[[ $archive == off && $private == t && $socket == "$run" ]] || fail 'Postgres is not isolated'
[[ $aimed == t && $early == "$on_time" ]] || fail 'Postgres stopped at a different moment'

[[ $(sql 'select id from drill.run' 2>>"$log") == "${m[run]}" ]] || fail 'the rows are from a different run'
rows=$(sql "select count(*) || ' ' || encode(sha256(convert_to(string_agg(phase || ':' || n || ':' || body, E'\n' order by phase collate \"C\", n), 'UTF8')), 'hex')
  from drill.rows" 2>>"$log") || fail 'the rows are not readable'
[[ $rows == "${m[${mode}_rows]} ${m[${mode}_sum]}" ]] || fail 'the rows are not the expected ones'
parts=$(sql "select concat_ws(' ', count(*) filter (where phase = 'seed'), count(*) filter (where phase = 'wal'), count(*) filter (where phase = 'late')) from drill.rows" 2>>"$log") ||
  fail 'the rows are not readable'

# has finds a line of Postgres itself, and prints the part in the brackets.
has() { sed -nE "s/^[^ ]+ [^ ]+ UTC \[[0-9]+\] LOG:  $1\$/\1/p" "$text"; }
files=$(has 'restored log file "([0-9A-F]{24})" from archive')
last=$(sort <<<"$files" | tail -n 1)
after=$(sort -u <<<"$files" | awk -v from="$backup_file" '$0 "" > from ""' | wc -l)
grep -qxF "${m[wal_file]}" <<<"$files" || fail 'Postgres did not read the change files after the backup'
[[ -n $(has '(archive recovery complete)') ]] || fail 'Postgres did not end the replay'
stopped=$(has 'recovery stopping before commit of transaction [0-9]+, time ([^ ]+ [^ ]+)' | tail -n 1)
redo=$(has 'redo done at ([0-9A-F]+\/[0-9A-F]+) .*' | tail -n 1)
[[ $redo =~ ^$lsn$ ]] || fail 'Postgres did not end the replay'
if [[ $mode == pitr ]]; then
  # The format of both moments is the same, so the order of the text is correct.
  [[ -n $stopped && $stopped > ${m[target]} ]] || fail 'Postgres did not stop at the moment'
else
  [[ -z $stopped ]] || fail 'Postgres stopped before the end of the changes'
  [[ $last == "$newest" ]] || fail 'Postgres did not get to the last change file'
  (($(position "$redo") >= $(position "${m[end_lsn]}"))) || fail 'Postgres did not repeat all changes'
fi

# The end ---------------------------------------------------------------------

kill -INT "$server"
begin=$SECONDS
while kill -0 "$server" 2>/dev/null; do
  ((SECONDS - begin < 120)) || fail 'Postgres does not stop'
  sleep 0.1
done
code=0
wait "$server" || code=$?
server=''
[[ $code == 0 && $(control 'Database cluster state') == 'shut down' ]] || fail 'Postgres did not stop cleanly'
[[ $(control 'Database system identifier') == "${m[system_id]}" ]] || fail 'the files are from a different database'
[[ ! -e $data/recovery.signal && ! -e $data/backup_label && ! -e $data/postmaster.pid ]] || fail 'the recovery is not complete'
(as_postgres pg_checksums --check -D "$data") >>"$log" 2>&1 || fail 'the files are damaged'

[[ $(listing) == "$before" ]] || fail 'the backups changed during the recovery. The source still writes.'

# With a certificate of our own, S3 is never the real one.
class=manual-remote-storage
if [[ -n ${SSL_CERT_FILE:-} ]]; then class=local-stand-in; fi
{
  echo result=pass
  echo class=$class
  echo automatic_failover=not-tested
  echo source_stopped=stated-by-operator
  echo "mode=$mode"
  echo "finished=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "tools=$(pgbackrest version), $(postgres --version)"
  echo "run=${m[run]}"
  echo "system_id=$id"
  echo "backup=$label"
  echo "backup_last_file=$backup_file"
  echo "first_file_after_backup=${m[wal_file]}"
  echo "files_after_backup=$after"
  echo "last_file=$last"
  echo "redo_done=$redo"
  if [[ $mode == pitr ]]; then
    echo "target=${m[target]}"
    echo "stopped_before=$stopped"
  fi
  echo "timeline=$new_timeline"
  echo "rows=${rows% *}"
  echo "rows_seed_wal_late=$parts"
  echo "rows_sha256=${rows#* }"
  echo key_upload=denied
  echo backups_unchanged=yes
  echo clean_stop=yes
  echo checksums=good
  echo "backup_bytes=$size"
  if [[ -n $bounded ]]; then
    echo copy_rule=bounded
    echo "copy_needs=$needs"
    echo "copy_free=$free"
    echo "change_bytes=$changes"
  fi
  echo "copy_seconds=$copied"
  echo "replay_seconds=$replayed"
} >"$partial/evidence"
mv -T -- "$partial" "$final"
cat "$final/evidence"
