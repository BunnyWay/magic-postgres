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
# A version of Magic Postgres never moves, so it needs no digest. The tag "19" moves.
# One image on each line, also if the file has both on one line.
if printf '%s\n' "$text" | tr '\n' ' ' | grep -Eo '"image"[[:space:]]*:[[:space:]]*"[^"]*"' |
	grep -Ev '"(docker\.io/)?bunnyway/magic-postgres:[0-9]+\.[0-9]+-v[0-9]+(\.rc[0-9]+)?"' |
	grep -Eqv '"[^"@]+/[^"@/]+:[^"@:/]+@sha256:[0-9a-f]{64}"'; then
	wrong 'Each "image" needs the form NAME:TAG@sha256:DIGEST. Only bunnyway/magic-postgres with a version such as 19.0-v1 needs no digest.'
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
	has() { printf '%s\n' "$text" | grep -Eq "\"$1\"[[:space:]]*:[[:space:]]*\"[^\"]"; }
	has ALLOWED_IPS || wrong "The port of Postgres is public, so ALLOWED_IPS is necessary."
	# One endpoint on each line, without spaces. The endpoint of Postgres must have the public ports 5432 and 80 itself.
	if ! { has TLS_CERTIFICATE && has TLS_KEY; } &&
		printf '%s\n' "$text" | tr -d '[:space:]' | sed -E 's/\{[^][{}]*"ports":\[[^]]*\][^][{}]*\}/\
&\
/g' | awk '/"container":5432[,}]/ && !(/^[{][^][{}]*"ports"/ && /"type":"anycast"/ &&
			/[{]("public":5432,"container":5432|"container":5432,"public":5432),?[}]/ &&
			/[{]("public":80,"container":80|"container":80,"public":80),?[}]/) { bad = 1 } END { exit !bad }'; then
		wrong "The certificate needs the public ports 5432 and 80 in one Anycast endpoint, or TLS_CERTIFICATE and TLS_KEY."
	fi
fi
if printf '%s\n' "$text" | grep '"ALLOWED_IPS"' | grep -Eq '/0+[^0-9]'; then
	wrong "ALLOWED_IPS must not permit everybody."
fi

[ "$failed" = 0 ] || exit 1
echo "The files are complete. This does not prove that the values are correct."
