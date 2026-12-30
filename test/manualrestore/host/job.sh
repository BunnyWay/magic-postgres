#!/usr/bin/env bash
# Runs a long step of the drill apart from the connection that started it. The host
# driver copies this file into the container. It accepts only the jobs below.
#
#   job.sh start NAME SECONDS [S3_ADDRESS ZONE]   starts the job, one time at most
#   job.sh status NAME                            tells its state, and changes nothing
#   job.sh output NAME                            shows its output, only after its end
#   job.sh part NAME N                            shows 250 lines of it, N begins with 0
#   job.sh stop NAME                              ends it, or prevents a later start
#
# With DRILL_FLOOR, a job ends when the volume has fewer free bytes.
#
# The folder of a job is on the volume, and nothing removes it. So a second start
# fails, also after a restart. The lock is free only when all processes of the job
# ended. Only the file "result" is proof of an end that somebody saw.
set -euo pipefail
shopt -s extglob
umask 077
export LC_ALL=C

fail() {
  echo "reason=$1" >&2
  exit 1
}

here=${0%/*} root=${DRILL_JOBS:-/var/lib/postgresql/drill-jobs}
do=${1:-} name=${2:-} seconds=${3:-} job=$root/${2:-} floor=${DRILL_FLOOR:-0}
case $do:$name:$# in
  @(status|output|stop):@(after-backup|pitr|latest|silent):2 | @(start|run):@(after-backup|silent):3) ;;
  # Only for the large run.
  @(status|output|stop):@(load-parts|tail|check-parts|archived):2 | @(start|run):@(load-parts|tail|check-parts|archived):3) ;;
  part:@(tail|check-parts):3) [[ $seconds =~ ^[0-9]{1,2}$ ]] || fail 'the part is wrong' ;;
  # Only for the crash test.
  @(status|output|stop):@(load|check-source|check-copy):2 | @(start|run):@(load|check-source|check-copy):3) ;;
  start:pitr:5 | run:pitr:5 | start:latest:5 | run:latest:5)
    [[ $4 =~ ^[a-z0-9]+-s3\.storage\.bunnycdn\.com(:[0-9]{1,5})?$ && $5 =~ ^[A-Za-z0-9][A-Za-z0-9.-]*$ ]] || fail 'the S3 values are wrong'
    ;;
  *) fail 'the command is not known' ;;
esac
[[ $do != start && $do != run || $seconds =~ ^[1-9][0-9]{0,5}$ && $seconds -le 50400 ]] || fail 'the time limit is wrong'
[[ $floor =~ ^(0|[1-9][0-9]{0,14})$ ]] || fail 'the floor is wrong'

# signal sends a signal to all other processes of this session. It fails if there is
# none. A process group is not enough: timeout makes its own.
signal() {
  local file text state session pid found=1
  for file in /proc/[0-9]*/stat; do
    { IFS= read -r text <"$file"; } 2>/dev/null || continue
    read -r state _ _ session _ <<<"${text##*) }"
    pid=${file//[^0-9]/}
    [[ $session == "$$" && $pid != "$$" && $state != Z ]] || continue
    found=0
    kill "-$1" "$pid" 2>/dev/null || true
  done
  return $found
}

# finish ends all that is left: 15 seconds for a clean end, and then SIGKILL.
finish() {
  local last
  signal TERM || return 0
  # Each look reads all processes of the host, so a number of looks is not a time.
  last=$((SECONDS + 15))
  while ((SECONDS <= last)); do
    sleep 0.2
    signal 0 || return 0
  done
  signal KILL || true
}

# space fails below the floor, and also if nobody knows the free space.
space() {
  local free
  ((floor > 0)) || return 0
  free=$(df --output=avail -B1 -- "$root" | tail -n 1) || return 1
  [[ $free =~ ^\ *[0-9]+$ ]] && ((free >= floor))
}

case $do in
  start)
    mkdir -p -- "$root"
    mkdir -- "$job" 2>/dev/null || fail 'the job started before, or was stopped'
    # The job inherits the lock, so there is no moment without it.
    exec 9>"$job/lock"
    flock -n 9 || fail 'the job has a lock already'
    # A restart must not forget the start.
    sync -- "$job" "$root"
    setsid "$BASH" "$0" run "${@:2}" </dev/null >/dev/null 2>&1 &
    # Before its own session exists, the end of the connection could end the job.
    for _ in {1..100}; do
      if [[ -e $job/began ]]; then
        echo state=started
        exit 0
      fi
      sleep 0.1
    done
    fail 'the job did not begin'
    ;;

  run) # Only "start" uses this.
    read -r text </proc/$$/stat
    read -r _ _ _ session _ <<<"${text##*) }"
    [[ $session == "$$" && -e /proc/$$/fd/9 ]] || fail 'use start'
    cd /
    case $name in
      after-backup) command=(psql -X -P pager=off -v VERBOSITY=verbose -U postgres -d postgres -f "$here/after-backup.sql") ;;
      load | archived | tail) command=(psql -X -U postgres -d postgres -f "$here/$name.sql") ;;
      check-source) command=(psql -X -U postgres -d postgres -f "$here/check.sql") ;;
      check-copy) command=(bash "$here/copy.sh") ;;
      load-parts) command=(bash "$here/parts.sh" "$here/load.sql" 2) ;; # Two keep the volume busy.
      check-parts) command=(bash "$here/parts.sh" "$here/check.sql" 8) ;;
      silent) command=(sh -c 'sleep 330; echo silent=done') ;; # Only for the check of the platform.
      *)
        # The driver proves the stop of the source directly before. recover.sh can
        # use its limit two times, so SECONDS must be longer.
        export DRILL_SOURCE_STOPPED=yes DRILL_S3_ENDPOINT=$4 DRILL_S3_BUCKET=$5 DRILL_BACKUP_NAME=drill DRILL_LIMIT=600
        command=(bash "$here/recover.sh" "$name" "$here/manifest")
        ;;
    esac
    : >"$job/err"
    : >"$job/began"
    if [[ $name == after-backup ]]; then
      "${command[@]}" >"$job/out" 2>"$job/err" & # Its output is a file of the drill.
    else
      "${command[@]}" >"$job/out" 2>&1 &
    fi
    child=$! end=exit looks=0
    while kill -0 "$child" 2>/dev/null; do
      if [[ -e $job/stop ]]; then
        end=stopped
        break
      elif ((SECONDS >= seconds)); then
        end=deadline
        break
      elif ((looks++ % 5 == 0)) && ! space; then
        end=space
        break
      fi
      sleep 0.2
    done
    finish
    code=0
    wait "$child" || code=$?
    ((code == 0)) || cat -- "$job/err" >>"$job/out" # Only after-backup has a separate one.
    sum=$(sha256sum <"$job/out")
    text=${command[*]}
    printf 'end=%s\ncode=%s\nbytes=%s\nsum=%s\ncommand=%s\n' "$end" "$code" "$(stat -c %s -- "$job/out")" "${sum%% *}" "${text//"$here/"/}" >"$job/result.new"
    sync -- "$job/out" "$job/result.new"
    mv -T -- "$job/result.new" "$job/result"
    sync -- "$job"
    ;;

  status)
    if [[ ! -e $job ]]; then
      echo state=absent
      exit 0
    fi
    if [[ -e $job/lock ]]; then
      exec 8<"$job/lock"
      code=0
      flock -n -s 8 || code=$?
      if [[ $code == 1 ]]; then
        echo state=running
        exit 0
      fi
      [[ $code == 0 ]] || fail 'the lock is not readable'
      if [[ -e $job/result ]]; then
        echo state=ended
        cat -- "$job/result"
        exit 0
      fi
    fi
    # It never started, or it ended and nobody saw how.
    echo state=lost
    ;;

  output)
    [[ -e $job/result ]] || fail 'the job has no result'
    cat -- "$job/out"
    ;;

  part)
    [[ -e $job/result ]] || fail 'the job has no result'
    sed -n "$((10#$seconds * 250 + 1)),$((10#$seconds * 250 + 250))p" -- "$job/out"
    ;;

  stop)
    # Without a folder, this makes one. Then a start that arrives late fails.
    mkdir -p -- "$job"
    : >"$job/stop"
    sync -- "$job" "$root"
    echo state=stopping
    ;;
esac
