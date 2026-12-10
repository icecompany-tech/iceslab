# syntax=docker/dockerfile:1.7

# The panel's Go binary. Build context is the repository root, since the panel
# imports packages/contract through the root workspace (go.work); what enters the
# context is listed in apps/panel/Dockerfile.dockerignore.
#   docker build -f apps/panel/Dockerfile -t iceslab-panel .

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
USER iceslab
EXPOSE 3000
HEALTHCHECK --interval=15s --timeout=3s --retries=3 \
  CMD wget -qO- http://127.0.0.1:3000/-/live > /dev/null 2>&1 || exit 1
ENTRYPOINT ["iceslab"]
CMD ["api"]

# Optional development image. PostgreSQL executes the original public DDL.
FROM runtime-base AS stand
COPY apps/panel-backend/prisma/migrations /usr/local/share/iceslab/migrations
HEALTHCHECK --interval=15s --timeout=3s --retries=3 \
  CMD wget -qO- "http://${ICESLAB_STAND_LISTEN:-127.0.0.1:3181}/-/live" > /dev/null 2>&1 || exit 1
CMD ["api-stand"]

# The default release target keeps the existing api command and its image contents.
FROM runtime-base AS runtime