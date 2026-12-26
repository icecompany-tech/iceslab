# syntax=docker/dockerfile:1.7

# The panel's Go binary. Build context is the repository root, since the panel
# imports packages/contract through the root workspace (go.work); what enters the
# context is listed in apps/panel/Dockerfile.dockerignore.
#   docker build -f apps/panel/Dockerfile -t iceslab-backend:local .

ARG GO_VERSION=1.27.3-alpine
ARG ALPINE_VERSION=3.22

FROM golang:${GO_VERSION} AS builder
ARG PANEL_VERSION=dev
WORKDIR /src
# go.work names apps/node too: the agent's go.mod is all the workspace reads of it.
COPY go.work ./
COPY apps/node/go.mod apps/node/
COPY packages/contract/go.mod packages/contract/
COPY apps/panel/go.mod apps/panel/go.sum apps/panel/
WORKDIR /src/apps/panel
RUN go mod download
WORKDIR /src
COPY packages/contract packages/contract
COPY apps/panel apps/panel
WORKDIR /src/apps/panel
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${PANEL_VERSION}" -o /iceslab ./cmd/iceslab

FROM alpine:${ALPINE_VERSION} AS runtime-base
RUN apk add --no-cache ca-certificates && adduser -D -H iceslab
COPY --from=builder /iceslab /usr/local/bin/iceslab
# Only the SQL history is shared with Prisma. The Go binary applies it.
COPY apps/panel/db/migrations /usr/local/share/iceslab/migrations
USER iceslab
HEALTHCHECK --interval=15s --timeout=3s --retries=3 \
  CMD wget -qO- "http://${ICESLAB_STAND_LISTEN:-127.0.0.1:3181}/-/live" > /dev/null 2>&1 || exit 1
ENTRYPOINT ["iceslab"]

# Compatibility target for existing Docker invocations that select `stand`.
FROM runtime-base AS stand
CMD ["api"]

FROM runtime-base AS sub
CMD ["sub"]
HEALTHCHECK --interval=15s --timeout=3s --retries=3 \
  CMD wget -qO- "http://127.0.0.1:3100/-/live" | grep -q checkedAt || exit 1

# Keep the API/backend image as the default final target.
FROM stand AS runtime
