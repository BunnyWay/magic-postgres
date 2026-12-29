#!/usr/bin/env bash
# Reads both tags of a release without a login, as a customer does. Only this script
# reports a release as usable.
# Input: COMMIT, DIGEST, TAG.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_release_input
need_release_tags

cat >>"$GITHUB_STEP_SUMMARY" <<END
### Release

\`$IMAGE:$TAG@$DIGEST\`

The tag \`${TAG%%.*}\` has the same digest. Commit \`$COMMIT\`.
END
