#!/bin/sh
# Tests check-backup-name.sh with invented values: sh check-backup-name_test.sh
# It needs no network, no CLI, and no secret.
set -eu
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
dir=$(mktemp -d)
trap 'rm -rf "$dir"' EXIT
failed=0

# try NAME CODE TEXT runs the check on bunny.jsonc. TEXT must be in its output.
try() {
	code=0
	out=$(sh "$here/check-backup-name.sh" "$dir" 2>&1) || code=$?
	if [ "$code" != "$2" ] || ! printf '%s\n' "$out" | grep -qF -- "$3"; then
		printf 'FAIL %s: exit %s, want %s and "%s"\n%s\n' "$1" "$code" "$2" "$3" "$out"
		failed=1
	else
		echo "ok   $1"
	fi
}
env() { printf '{"app":{"containers":{"db":{"env":{%s}}}}}\n' "$1" >"$dir/bunny.jsonc"; }
good="The form of the backup name is correct."
long=$(printf '%063d' 0)

try "no file" 1 "does not exist"
for t in sidecar/app standalone/app standalone/external; do
	cp "$here/$t.template.jsonc" "$dir/bunny.jsonc"
	try "$t, not filled" 1 "BACKUP_NAME still needs your value"
	sed 's/REPLACE_BACKUP_NAME/db-0123456789ab/' "$here/$t.template.jsonc" >"$dir/bunny.jsonc"
	try "$t, filled" 0 "$good"
	sed '/"BACKUP_NAME"/d' "$here/$t.template.jsonc" >"$dir/bunny.jsonc"
	try "$t, no name" 0 "NOTE: There is no BACKUP_NAME"
done

env '"BACKUPS":"on","BACKUP_NAME":"shop"';                        try "name of an existing database" 0 "$good"
env "\"BACKUP_NAME\":\"$long\"";                                  try "63 characters" 0 "$good"
env "\"BACKUP_NAME\":\"${long}0\"";                               try "64 characters" 1 "63 characters"
env '"BACKUP_NAME":"../other"';                                   try "path" 1 "can have only"
env '"BACKUP_NAME":"-x"';                                         try "dash first" 1 "can have only"
env '"BACKUP_NAME":"my shop"';                                    try "space" 1 "can have only"
env '"BACKUP_NAME":"a","BACKUP_NAME":"b"';                        try "two names" 1 "more than one time"
env '"BACKUPS":"on","BACKUP_NAME":""';                            try "empty name" 0 "NOTE: There is no BACKUP_NAME"
env '"BACKUPS":"off"';                                            try "backups off" 0 "$good"
env '"BACKUP_NAME":"a","BUNNYNET_MC_APPID":"app-1"';              try "app ID by hand" 1 "Only the platform"
env '"BACKUP_NAME":"copy","RESTORE_FROM":"shop"';                 try "clone" 0 "$good"
env '"RESTORE_FROM":"shop"';                                      try "clone without a destination" 1 "Set BACKUP_NAME too"
env '"BACKUP_NAME":"shop","RESTORE_FROM":"shop"';                 try "same source and destination" 0 "This is not a clone"
env '"BACKUP_NAME":"copy","RESTORE_FROM":"a/b"';                  try "wrong source" 1 "RESTORE_FROM can have only"

exit "$failed"
