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
    CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/gosync-admin ./cmd/admin

# --- runtime stage ---
FROM alpine:3.22

RUN addgroup -S gosync && adduser -S -G gosync -H -s /sbin/nologin gosync && \
    mkdir -p /data/blobs && chown gosync:gosync /data/blobs

COPY --from=builder /out/gosync /out/gosync-migrate /out/gosync-admin /usr/local/bin/

USER gosync

# Local content storage. Mount a volume here (compose does), or use S3.
ENV APP_PORT=8080 STORAGE_DIR=/data/blobs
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
ENTRYPOINT ["gosync"]
