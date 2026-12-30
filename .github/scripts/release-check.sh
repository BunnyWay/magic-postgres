#!/usr/bin/env bash
# The first job of a release. It compares the tag with the content of the image. It
# has no login at Docker Hub.
# Input: COMMIT, DIGEST, TAG, SOURCE (a checkout of COMMIT), BY_HAND, GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_release_input
need_release
# After the tags, nobody can correct the README of this commit.
bash "$SCRIPTS/page-text.sh" >/dev/null
image=$REMOTE@$DIGEST
docker pull --quiet "$image" >/dev/null || refuse "The image cannot be downloaded."
need_revision "$image"
facts=$(image_facts "$image") || exit 1
need_version "$facts"
echo "$facts"

# Use the same revision of main for the live record and the notes about test coverage.
git_tag_state >/dev/null
gates=$(git show "$GITHUB_SHA:docs/maintainers/release-gates.md" | awk '
  /^## / {candidate = ($0 == "## Evidence of the candidate")}
  candidate && /^\| Value \| Candidate \|$/ {table = 1}
  !/^\|/ {table = 0}
  table {print}') || refuse "GitHub does not show the release gates."

field() {
  awk -F ' [|] ' -v key="| $1" '$1 == key {
      if (++n != 1 || NF != 2 || !sub(/ [|]$/, "", $2) || $2 !~ /[^[:space:]]/) exit 1
      value = $2
    }
    END {if (n != 1) exit 1; print value}' <<<"$gates" || refuse "The candidate table needs one value for $1."
}

[[ $(field Commit) == "\`$COMMIT\`" && $(field Digest) == "\`$DIGEST\`" ]] \
  || refuse "The candidate table does not identify this image."
run=$(field "GitHub run")
id=${run%%]*}
id=${id#\[}
need_format "$id" '[1-9][0-9]*' "The candidate run"
[[ $run == "[$id]($GITHUB/actions/runs/$id)" ]] || refuse "The candidate run link is not clear."
skipped=$(field "Skipped tests")
long=$(field "Long tests without results")
limits=$(field "Known limits")

upgrade=$(git show "$GITHUB_SHA:CHANGELOG.md" | awk -v tag="$TAG" '
  /^## / {entry = ($0 == "## " tag); if (entry) entries++}
  /^###? / {steps = entry && /^### Before you update from /; if (steps) sections++}
  steps {print; if (!/^### / && /[^[:space:]]/) text = 1}
  END {if (entries != 1 || sections != 1 || !text) exit 1}' | fixed_links "$GITHUB_SHA" | jq -r .) \
  || refuse "The changelog needs upgrade steps for this release."

notes=$(cat <<END
[\`$IMAGE:$TAG\`](https://hub.docker.com/r/$IMAGE/tags?name=$TAG) on Docker Hub

Image digest \`$DIGEST\`

| Component | Version |
|---|---|
$(tail -n 4 <<<"$facts")

## Upgrade

$upgrade

## Local results

The full suite passes for the [source commit]($GITHUB/commit/$COMMIT).
The suite tests a local build. The [Candidate run]($GITHUB/actions/runs/$id) compares the packages and verifies the image.

## Platform results on Magic Containers and Bunny Storage

All required runs pass with cleanup proof in the [live record]($GITHUB/blob/$GITHUB_SHA/docs/maintainers/live-$TAG.tsv).
The run \`update/persistence-previous\` checks the previous image.
The [Release run]($GITHUB/actions/runs/$GITHUB_RUN_ID) verifies both Docker Hub tags.

## Test coverage

- **Skipped tests** — $skipped
- **Long tests without results** — $long
- **Known limits** — $limits

See the [release gates]($GITHUB/blob/$GITHUB_SHA/docs/maintainers/release-gates.md#evidence-of-the-candidate).
END
)
# Keep Markdown on one output line. Only the job after Verify can publish it.
printf 'notes=%s\n' "$(printf '%s' "$notes" | base64 -w0)" >>"$GITHUB_OUTPUT"
