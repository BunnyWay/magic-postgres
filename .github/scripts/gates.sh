#!/usr/bin/env bash
# Runs all tests of this repository. It needs no token, and it never pushes.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."

# These variables send tests to a real storage zone, or change recorded files.
unset BUNNY_S3_ENDPOINT BUNNY_S3_ZONE BUNNY_S3_KEY RECORD SCALE_DSN

go mod verify
go vet ./...
go test -short -count=1 ./...
go test -count=1 -timeout=45m ./...
