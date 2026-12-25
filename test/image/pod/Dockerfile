# A second container of the same app. It forwards a public port to the local
# Postgres port, so that a test can connect from inside the pod.
FROM golang:1.27.5-trixie AS build
COPY main.go /src/
RUN CGO_ENABLED=0 go build -o /forward /src/main.go
FROM scratch
COPY --from=build /forward /forward
ENTRYPOINT ["/forward"]
