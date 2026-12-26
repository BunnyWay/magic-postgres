#!/usr/bin/env bash
# Records the help of the installed Bunny CLI. It uses an empty folder for the
# configuration, so no login and no key is in reach. It calls only --help and
# --version.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/help"
out=$PWD
bunny=$(command -v bunny)
cd "$(mktemp -d)"
call() { env -i PATH="$PATH" HOME="$PWD" XDG_CONFIG_HOME="$PWD" NO_COLOR=1 "$bunny" "$@" </dev/null; }

# The version also prints a notice about updates.
version=$(call --version)
echo "${version%%$'\n'*}" >"$out/version.txt"
while read -r -a command; do
  name=$(IFS=-; echo "${command[*]}")
  call "${command[@]}" --help >"$out/$name.txt"
done <<'L'
apps list
apps console
apps show
apps deploy
apps undeploy
apps delete
apps volumes list
apps endpoints list
api
apps volumes remove
storage zones list
storage zones create
storage zones delete
L
