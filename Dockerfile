# The program that starts and watches Postgres. The fast tests run here, so an
# image exists only if they pass.
FROM golang:1.27.5-trixie AS build
WORKDIR /src
COPY go.mod go.sum README.md ./
COPY cmd cmd
COPY internal internal
ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/root/.cache/go-build --mount=type=cache,target=/go/pkg/mod \
    go vet ./... && go test -short ./... \
 && go build -trimpath -ldflags=-s -o /magic-postgres ./cmd/magic-postgres

FROM postgres:19-trixie
RUN apt-get update \
 && apt-get install -y --no-install-recommends tini postgresql-19-cron postgresql-19-pgvector postgresql-19-postgis-3 \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /magic-postgres /usr/local/bin/magic-postgres
# tini removes processes that lost their parent.
ENTRYPOINT ["tini", "--", "magic-postgres"]
CMD ["postgres"]
