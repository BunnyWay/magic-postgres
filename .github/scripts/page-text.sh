#!/usr/bin/env bash
# Prints the two texts of the page on Docker Hub as JSON: the description of the image, and
# the README of its commit. Docker Hub shows the README alone, so each link to a file gets the
# address of this file in the same commit. A link inside the README stays. A copy of the
# repository gets the same commit too: the files of main can already name the next image.
# It refuses a README that is not for the release, and each form of a link that it does not know.
# Input: COMMIT, TAG of the release, SOURCE (a checkout of COMMIT).
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_commit
need_format "${TAG:-}" "$RELEASE_TAG" "The tag"
need_source

short=$(sed -nE 's/^.*org\.opencontainers\.image\.description="([^"]*)".*$/\1/p' "$SOURCE/Dockerfile") \
  && [[ $short =~ ^[[:print:]]{1,100}$ ]] || refuse "The commit has no correct short text."
[[ -s $SOURCE/README.md ]] || refuse "The commit has no README."
# All versions in the README, and the tag of each image, also in a command.
jq -Rse --arg tag "$TAG" '[scan("[0-9]+\\.[0-9]+-v[0-9]+(?:\\.rc[0-9]+)?"), scan("magic-postgres:(\\w(?:[\\w.-]*\\w)?)")[]]
  | unique == [$tag]' "$SOURCE/README.md" >/dev/null || refuse "The README is not for this release: it names a different tag, or none."
# Magic Containers reads the settings from this table.
grep -qxF '| Setting | Default | Description |' "$SOURCE/README.md" || refuse "The README has no table of the settings."

# A different form of a copy would get the newest files.
clone="git clone https://github.com/$REPOSITORY" pinned="git clone https://github.com/$REPOSITORY && git -C ${REPOSITORY#*/} checkout $COMMIT"
jq -Rse --arg clone "$clone" 'gsub("\($clone)(?=[`\\n])"; "") | test("\\bclone\\b|/(archive|zipball|tarball)/") | not' "$SOURCE/README.md" >/dev/null \
  || refuse "The README has a copy of the repository in a form that this script does not know."

page=$(jq -Rs --arg clone "$clone" --arg pinned "$pinned" --arg files "https://github.com/$REPOSITORY/blob/$COMMIT/" --arg images "https://raw.githubusercontent.com/$REPOSITORY/$COMMIT/" '
  def fixed($base): if test("\\A(https://|#)[^\\s<>]+\\z") then .
    elif test("\\A\\w[\\w./-]*(#[\\w-]+)?\\z") and (contains("..") | not) then $base + .
    else error("unknown link") end;
  def links: if test("^[ \\t>]*\\[[^\\]]+\\]:|\\b(href|src)\\s*="; "i") then error("unknown link")
    else gsub("(?<image>!\\[[^\\]]*)?\\]\\((?<to>[^)]*)\\)";
      . as $m | "\($m.image // "")](\($m.to | fixed(if $m.image then $images else $files end)))") end;
  # A code block stays as it is.
  reduce (split("\n")[]) as $line ({code: false, lines: []};
    if $line | test("^\\s*```") then .code |= not | .lines += [$line]
    elif .code then .lines += [$line]
    else .lines += [$line | links] end)
  | if .code then error("open code block") else .lines | join("\n") | gsub("\($clone)(?=[`\\n])"; $pinned) end' "$SOURCE/README.md" 2>/dev/null) \
  || refuse "The README has a link that is not a file of the repository, a heading, or an https address."
# The limit of Docker Hub is in characters. Bytes are never fewer.
jq -e 'utf8bytelength <= 25000' <<<"$page" >/dev/null || refuse "The README is too long for Docker Hub."

jq -n --arg short "$short" --argjson page "$page" '{description: $short, full_description: $page}'
