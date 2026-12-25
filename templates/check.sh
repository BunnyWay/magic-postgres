#!/bin/sh
# Checks a filled template: sh check.sh DIRECTORY
#
# It connects to nobody, changes nothing, and never shows a value. The CLI sends
# the name of a secret as its value if .env does not have it. This check finds that.
set -eu
dir=${1:-.}
config=$dir/bunny.jsonc
secrets=$dir/.env
failed=0
wrong() { echo "WRONG: $1" >&2; failed=1; }

for f in "$config" "$secrets"; do
	[ -f "$f" ] || { echo "WRONG: $f does not exist." >&2; exit 1; }
done
# The comments of the templates are on their own lines.
text=$(sed '/^[[:space:]]*\/\//d' "$config")

for name in $( { printf '%s\n' "$text"; grep -v '^#' "$secrets"; } | grep -o 'REPLACE_[A-Z0-9_]*' | sort -u); do
	wrong "$name still needs your value."
done

[ -z "$(find "$secrets" ! -perm 600)" ] || wrong ".env must have mode 600."

# Only a digest is fixed. The tag is necessary too, because the CLI sends one.
if printf '%s\n' "$text" | grep '"image"' | grep -Eqv '"[^"@]+/[^"@/]+:[^"@:/]+@sha256:[0-9a-f]{64}"'; then
	wrong 'Each "image" needs the form NAME:TAG@sha256:DIGEST.'
fi

# The names that .env gives to the CLI. The CLI drops a value without a closing
# quote, and cuts a value at " #". So only two simple forms are correct here.
have=$(awk '
	open { if ($0 ~ /"$/) { print open; open = "" } ; next }
	/^SECRET_[A-Z0-9_]+=/ {
		name = substr($0, 1, index($0, "=") - 1); value = substr($0, index($0, "=") + 1)
		if (value ~ /^"[^"\\]+"$/ || value ~ /^[^ \t#"\047\\]+$/) print name
		else if (value ~ /^"[^"\\]+$/) open = name
	}' "$secrets")
for name in $(printf '%s\n' "$text" | grep -o '"SECRET_[A-Z0-9_]*"' | tr -d '"' | sort -u); do
	printf '%s\n' "$have" | grep -qx "$name" || wrong "$name has no usable value in .env."
done

if printf '%s\n' "$text" | grep -Eq '"container"[[:space:]]*:[[:space:]]*5432'; then
	for name in ALLOWED_IPS TLS_CERTIFICATE TLS_KEY; do
		printf '%s\n' "$text" | grep -Eq "\"$name\"[[:space:]]*:[[:space:]]*\"[^\"]" || wrong "The port of Postgres is public, so $name is necessary."
	done
fi
if printf '%s\n' "$text" | grep '"ALLOWED_IPS"' | grep -Eq '/0+[^0-9]'; then
	wrong "ALLOWED_IPS must not permit everybody."
fi

[ "$failed" = 0 ] || exit 1
echo "The files are complete. This does not prove that the values are correct."
