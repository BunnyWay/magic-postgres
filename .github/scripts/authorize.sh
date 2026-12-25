#!/usr/bin/env bash
# The first job of a candidate. It is cheap, and it runs before all tests.
# Input: COMMIT, PUBLISH, PUBLISH_SWITCH, GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_format "${COMMIT:-}" '[0-9a-f]{40}' "The commit input"
[[ $COMMIT == "$GITHUB_SHA" ]] || refuse "The commit input is not the newest commit of main."
need_newest_main
need_private_repository
case ${PUBLISH:-} in
  true)
    need_switch
    need_private_package
    echo "Authorized: gates, and one push to the private package."
    ;;
  false) echo "Authorized: only the gates." ;;
  *) refuse "The publish input has a wrong format." ;;
esac
