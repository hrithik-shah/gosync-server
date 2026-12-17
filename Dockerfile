# syntax=docker/dockerfile:1

# --- build stage ---
FROM golang:1.26.5-trixie AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gosync ./cmd/server && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gosync-migrate ./cmd/migrate && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gosync-admin ./cmd/admin && \
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gosync-indexer ./cmd/indexer

# --- runtime base ---
FROM alpine:3.22 AS runtime

RUN addgroup -S gosync && adduser -S -G gosync -H -s /sbin/nologin gosync && \
    mkdir -p /data/blobs && chown gosync:gosync /data/blobs

# Local content storage. Mount a volume here (compose does), or use S3.
ENV STORAGE_DIR=/data/blobs

# --- the indexer (--target indexer) ---
# Reads stored files' text for search (PROTOCOL.md §20.3), with poppler's
# pdftotext for PDFs. Run it beside the server, with the same settings and
# content storage (read-only is enough):
#   docker compose up -d indexer
FROM runtime AS indexer

RUN apk add --no-cache poppler-utils

COPY --from=builder /out/gosync-indexer /usr/local/bin/

USER gosync
ENTRYPOINT ["gosync-indexer"]

# --- the server (the default target) ---
FROM runtime AS server

COPY --from=builder /out/gosync /out/gosync-migrate /out/gosync-admin /out/gosync-indexer /usr/local/bin/

USER gosync

ENV APP_PORT=8080
EXPOSE 8080

# /health is liveness only; /ready also checks the database and content
# storage.
HEALTHCHECK --interval=10s --timeout=3s --start-period=10s --retries=3 \
    CMD wget -qO- "http://127.0.0.1:${APP_PORT}/health" > /dev/null || exit 1

# The image runs the server by default. Migrations:
#   docker run ... --entrypoint gosync-migrate <image> up
# The first admin (PROTOCOL.md §18.4), in a running container; it prints
# an invitation link:
#   docker compose exec app gosync-admin invite -admin you@example.com
# The indexer is here too, without pdftotext: it reads every format but
# PDFs. The indexer target above reads PDFs as well.
ENTRYPOINT ["gosync"]
