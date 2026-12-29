#!/usr/bin/env bash
# Prints the packages of a local image. The full suite makes its list with this script,
# so both lists of a candidate have the same form.
# Input: the image, as the argument.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

image_packages "$1"
