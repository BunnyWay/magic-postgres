.PHONY: test test-fast test-image image local psql generate

# All tests. Needs Docker.
test:
	go vet ./...
	go test ./...

# Only the tests without Docker.
test-fast:
	go test -short ./...

# Only the tests of the image. Needs Docker.
test-image:
	go test ./test/image/...

# Builds the image, and runs the fast tests of its program. Needs only Docker.
image:
	docker build -t magic-postgres .

# Starts the database, the S3 stand-in, and the webhook viewer.
local:
	docker compose up --build

# Connects to the database of "make local", as a container of the same app.
psql:
	docker compose run --rm app

# Writes the settings into the README, the page on Docker Hub, and the Dockerfile.
generate:
	go run ./tools/generate
