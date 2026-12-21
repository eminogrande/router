# syntax=docker/dockerfile:1
#
# The router is a pure-Go static binary (CGO_ENABLED=0), so the runtime
# image is distroless/static-debian12 with no C runtime or shared libraries.
#
# The mini UI is a Next.js static export built by a Node.js stage and
# copied into assets/ui/ before the Go binary is assembled.

# --- Stage 1: build the Next.js mini UI ---
FROM node:22-alpine AS ui-builder
WORKDIR /app/frontend
COPY frontend/package.json frontend/package-lock.json* ./
RUN npm ci --prefer-offline
COPY frontend/ ./
# next.config.ts sets `output: "export"` so the static export lands at
# /app/frontend/out/; the build-stage below copies it into /app/assets/ui
# where the Go server reads it.
RUN npm run build

FROM golang:1.26.12-bookworm AS build-stage

# Build identity stamped into the binary via -ldflags (see the go build below)
# and surfaced at GET /v1/version. Default to "unknown" so a plain
# `docker build` with no --build-arg still produces a runnable image.
ARG ROUTER_SHA=unknown
ARG ROUTER_BUILD_TIME=unknown
ARG ROUTER_PR=unknown
WORKDIR /app

COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY cmd ./cmd
COPY internal ./internal
# Mini UI static export built by the ui-builder stage.
COPY --from=ui-builder /app/frontend/out ./assets/ui

WORKDIR /app/cmd/router
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build \
      -ldflags "-X weave-os/router/internal/version.Commit=${ROUTER_SHA} -X weave-os/router/internal/version.BuildTime=${ROUTER_BUILD_TIME} -X weave-os/router/internal/version.PR=${ROUTER_PR}" \
      -o /server

# The daily error digest reads the durable error journal and writes the
# operator report; it ships in the server image so scripts/nuri-error-digest.sh
# can run it with `docker exec` on a host without a Go toolchain.
WORKDIR /app/cmd/nuri-error-digest
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -o /nuri-error-digest

# Run the read-only sponsor check with the serving process's configuration.
WORKDIR /app
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -o /sponsor-preflight ./cmd/sponsor-preflight

# The model discovery check compares every configured provider's advertised
# model list with the catalog and never writes the catalog or the pool, so it
# ships in the server image for scripts/nuri-model-discovery.sh to run with
# `docker exec` against the serving process's credentials.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=linux go build -o /model-discovery ./cmd/model-discovery

# The smoke suite's one-shot seed command is a small target in this Dockerfile
# so CI does not start a fresh Go SDK container and run `go run` on every smoke
# invocation.
FROM golang:1.26.12-bookworm AS seed-build
WORKDIR /app
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd/seed ./cmd/seed
COPY cmd/logconfig ./cmd/logconfig
COPY internal ./internal
RUN CGO_ENABLED=0 go build -o /seed ./cmd/seed

FROM gcr.io/distroless/static-debian12 AS seed-runtime
COPY --from=seed-build /seed /seed
ENTRYPOINT ["/seed"]


FROM golang:1.26.12-bookworm AS stack-stage
WORKDIR /stack
COPY db/init ./db/init
COPY db/migrations ./db/migrations
COPY db/pubsub ./db/pubsub
COPY config/nuri-models.yaml ./config/nuri-models.yaml
COPY deploy/nuri/docker-compose.prod.yml ./deploy/nuri/docker-compose.prod.yml
COPY sidecars/nuri-scorer ./sidecars/nuri-scorer
COPY sidecars/nuri-embedder ./sidecars/nuri-embedder
# The host updater refuses stack files that are group- or other-writable, so the
# image must not carry them that way.
RUN chmod -R go-w /stack

FROM gcr.io/distroless/static-debian12 AS build-release-stage

WORKDIR /
COPY --from=build-stage /server /server
COPY --from=build-stage /nuri-error-digest /nuri-error-digest
COPY --from=build-stage /sponsor-preflight /sponsor-preflight
COPY --from=build-stage /model-discovery /model-discovery
# Mini UI static files served by gin at /ui; path must match the
# gin.Static("/ui", "./assets/ui") call in internal/server/server.go.
COPY --from=build-stage /app/assets/ui ./assets/ui

# The stack files (database, pool, Compose, sidecars) in repository layout, so
# the relative bind mounts and build contexts in the Compose file resolve where
# the host updater materializes them. build-release.sh checks them against the
# release commit and deploy/nuri/release.py reads only this copy.
COPY --from=stack-stage /stack/db/init /stack/db/init
COPY --from=stack-stage /stack/db/migrations /stack/db/migrations
COPY --from=stack-stage /stack/db/pubsub /stack/db/pubsub
COPY --from=stack-stage /stack/config/nuri-models.yaml /stack/config/nuri-models.yaml
COPY --from=stack-stage /stack/deploy/nuri/docker-compose.prod.yml /stack/deploy/nuri/docker-compose.prod.yml
COPY --from=stack-stage /stack/sidecars/nuri-scorer /stack/sidecars/nuri-scorer
COPY --from=stack-stage /stack/sidecars/nuri-embedder /stack/sidecars/nuri-embedder

ARG VERSION
ENV VERSION=$VERSION

ENTRYPOINT ["/server"]
