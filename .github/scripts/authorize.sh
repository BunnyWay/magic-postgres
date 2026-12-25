#!/usr/bin/env bash
# The first job of a candidate. It is cheap, and it runs before the build.
# Input: COMMIT, PUBLISH, PUBLISH_SWITCH, GH_TOKEN.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

need_run
need_main_history
need_full_suite
need_private_repository
case ${PUBLISH:-} in
  true)
    need_switch
    need_private_package
    echo "Authorized: one build, and one push to the private package."
    ;;
  false) echo "Authorized: only the build." ;;
  *) refuse "The publish input has a wrong format." ;;
esac
