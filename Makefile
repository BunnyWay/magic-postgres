.PHONY: test test-fast generate

# All tests. Needs Docker.
test:
	go vet ./...
	go test ./...

# Only the tests without Docker.
test-fast:
	go test -short ./...

# Writes the settings table into the README.
generate:
	go run ./tools/generate
