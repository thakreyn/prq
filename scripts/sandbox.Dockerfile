# syntax=docker/dockerfile:1
# Image for throwaway prq servers (scripts/sandbox.sh). Not for real use:
# the database lives on a tmpfs and goes away with the container.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -o /prq .

FROM alpine:3.22
# sqlite3 lets scripts/sandbox.sh read the database and backdate sample data.
RUN apk add --no-cache sqlite
COPY --from=build /prq /usr/local/bin/prq
# Sandboxes never ask the real GitHub for a newer release.
ENV PRQ_UPDATE_CHECK=off
EXPOSE 7777
ENTRYPOINT ["prq", "-addr", "0.0.0.0:7777", "-db", "/data/prq.db"]
