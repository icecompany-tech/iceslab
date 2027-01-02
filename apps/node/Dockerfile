# syntax=docker/dockerfile:1.7

# Multi-stage Dockerfile for the Iceslab Go node-agent.
# Build context can be the apps/node/ directory or the monorepo root:
# we copy go.mod first then the source.
#
#   docker build -f apps/node/Dockerfile -t iceslab-node apps/node
#
# Runtime is `distroless/static:nonroot`, no shell, no package manager,
# minimal attack surface. The Go binary is fully static (CGO_ENABLED=0).

# golang is pinned to the patch: the `toolchain` of go.mod, as in CI, the
# release build and the node installer (bootstrap_checks_test.go holds them
# together). distroless `nonroot` is a floating tag with
# no version aliases - it should be digest-pinned (@sha256) as the I4b
# follow-up once Renovate is wired; distroless rarely ships behaviour-breaking
# changes, so the floating tag is acceptable in the interim.
ARG GO_VERSION=1.27.3-alpine
ARG DISTROLESS_VERSION=nonroot

# ───── Build stage ─────
FROM golang:${GO_VERSION} AS builder
WORKDIR /src

# Cache go modules separately from source.
COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

# The version the agent reports (A-202): CI passes the release tag or the short
# commit; a plain `docker build` off a checkout says "dev", as before.
ARG AGENT_VERSION=dev

# Static binary, stripped, no symbols/DWARF.
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    GOWORK=off CGO_ENABLED=0 GOOS=linux go build \
        -trimpath \
        -ldflags="-s -w -X main.version=${AGENT_VERSION}" \
        -o /out/iceslab-node \
        .

# ───── Runtime stage: distroless ─────
FROM gcr.io/distroless/static:${DISTROLESS_VERSION}

COPY --from=builder /out/iceslab-node /usr/local/bin/iceslab-node

ENV NODE_HOST=0.0.0.0
ENV NODE_PORT=1337
ENV HYSTERIA_AUTH_HOST=127.0.0.1
ENV HYSTERIA_AUTH_PORT=9000

EXPOSE 1337
USER nonroot:nonroot

ENTRYPOINT ["/usr/local/bin/iceslab-node"]
