#!/bin/sh
# Tests both checks with invented values: sh check-backup-name_test.sh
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
good="The form of the backup ID is correct."
none="NOTE: There is no BACKUP_NAME"
long=$(printf '%063d' 0)

try "no file" 1 "does not exist"
# The templates have no backup name, and pass both checks.
for t in sidecar/app:sidecar/env standalone/app:standalone/env standalone/external:standalone/external.env; do
	name=${t%%:*}
	sed 's/REPLACE_APP_IMAGE/x1\/x1/; s/@sha256:REPLACE_[A-Z_]*/@sha256:0000000000000000000000000000000000000000000000000000000000000000/; s/REPLACE_[A-Z0-9_]*/x1/g' \
		"$here/$name.template.jsonc" >"$dir/bunny.jsonc"
	(umask 077 && sed 's/REPLACE_[A-Z0-9_]*/x1/' "$here/${t#*:}.template" >"$dir/.env")
	if sh "$here/check.sh" "$dir"; then echo "ok   $name, check.sh"; else echo "FAIL $name, check.sh"; failed=1; fi
	if grep -q BACKUP_NAME "$here/$name.template.jsonc"; then echo "FAIL $name has a BACKUP_NAME"; failed=1; fi
	try "$name" 0 "$none"
done

env '"BACKUPS":"on","BACKUP_NAME":"shop"';                        try "name of an existing database" 0 "$good"
env "\"BACKUP_NAME\":\"$long\"";                                  try "63 characters" 0 "$good"
env "\"BACKUP_NAME\":\"${long}0\"";                               try "64 characters" 1 "63 characters"
env '"BACKUP_NAME":"../other"';                                   try "path" 1 "can have only"
env '"BACKUP_NAME":"-x"';                                         try "dash first" 1 "can have only"
env '"BACKUP_NAME":"my shop"';                                    try "space" 1 "can have only"
env '"BACKUP_NAME":"REPLACE_ID"';                                  try "not filled" 1 "still needs your value"
env '"BACKUP_NAME":"a","BACKUP_NAME":"b"';                        try "two names" 1 "more than one time"
env '"BACKUPS":"on","BACKUP_NAME":""';                            try "empty name" 0 "$none"
env '"BACKUPS":"off"';                                            try "backups off" 0 "$good"
env '"BACKUP_NAME":"a","BUNNYNET_MC_APPID":"app-1"';              try "app ID by hand" 1 "Only the platform"
env '"BACKUP_NAME":"copy","RESTORE_FROM":"shop"';                 try "copy" 0 "$good"
env '"RESTORE_FROM":"shop"';                                      try "copy in its own app" 0 "$none"
env '"BACKUP_NAME":"shop","RESTORE_FROM":"shop"';                 try "same source and destination" 0 "This is not a copy"
env '"BACKUP_NAME":"copy","RESTORE_FROM":"a/b"';                  try "wrong source" 1 "RESTORE_FROM can have only"

exit "$failed"
