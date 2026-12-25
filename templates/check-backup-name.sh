#!/bin/sh
# Checks the backup name in a filled template: sh check-backup-name.sh DIRECTORY
#
# Run it after check.sh. It reads only bunny.jsonc, connects to nobody, and
# changes nothing. It cannot see if a different app uses the same name.
set -eu
config=${1:-.}/bunny.jsonc
failed=0
wrong() { echo "WRONG: $1" >&2; failed=1; }
note() { echo "NOTE: $1" >&2; }

[ -f "$config" ] || { echo "WRONG: $config does not exist." >&2; exit 1; }
# The comments of the templates are on their own lines.
text=$(sed '/^[[:space:]]*\/\//d' "$config")

# values NAME prints each value of this setting, one on each line.
values() { printf '%s\n' "$text" | grep -Eo "\"$1\"[[:space:]]*:[[:space:]]*\"[^\"]*\"" | sed 's/^.*"\([^"]*\)"$/\1/' || :; }
count() { printf '%s\n' "$text" | grep -Eo "\"$1\"[[:space:]]*:" | wc -l; }

for name in BACKUP_NAME RESTORE_FROM; do
	[ "$(count $name)" -le 1 ] || { echo "WRONG: $name is there more than one time. This check is for one database." >&2; exit 1; }
done
backup=$(values BACKUP_NAME)
from=$(values RESTORE_FROM)

[ "$(count BUNNYNET_MC_APPID)" -eq 0 ] || wrong "Only the platform sets BUNNYNET_MC_APPID. Use BACKUP_NAME."

# The same rule as in the image.
for pair in "BACKUP_NAME=$backup" "RESTORE_FROM=$from"; do
	name=${pair%%=*} value=${pair#*=}
	case $value in
	'') ;;
	REPLACE_*) wrong "$name still needs your value." ;;
	[!A-Za-z0-9]* | *[!A-Za-z0-9_-]*) wrong "$name can have only letters, numbers, dashes, and underscores. The first one is a letter or a number." ;;
	*) [ "${#value}" -le 63 ] || wrong "$name can have 63 characters at most." ;;
	esac
done

if [ -n "$from" ] && [ -z "$backup" ]; then
	wrong "RESTORE_FROM is the source. Set BACKUP_NAME too, because it is the place for the new backups."
elif [ -n "$from" ] && [ "$from" = "$backup" ]; then
	note "The source and the destination are the same. This is not a clone. Stop the old instance first."
elif [ -z "$backup" ] && [ "$(values BACKUPS)" != off ]; then
	note "There is no BACKUP_NAME. The image then needs the app ID from the platform, and nobody proved that. See docs/backup-identity.md."
fi

[ "$failed" = 0 ] || exit 1
echo "The form of the backup name is correct. This does not prove that the name is unique."
