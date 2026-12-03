# syntax=docker/dockerfile:1.7

# The panel's Go binary. Build context is apps/panel.
#   docker build -t iceslab-panel apps/panel

ARG GO_VERSION=1.27.3-alpine
ARG ALPINE_VERSION=3.22

FROM golang:${GO_VERSION} AS builder
ARG PANEL_VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${PANEL_VERSION}" -o /iceslab ./cmd/iceslab

FROM alpine:${ALPINE_VERSION} AS runtime
RUN apk add --no-cache ca-certificates && adduser -D -H iceslab
COPY --from=builder /iceslab /usr/local/bin/iceslab
USER iceslab
EXPOSE 3000
HEALTHCHECK --interval=15s --timeout=3s --retries=3 \
  CMD wget -qO- http://127.0.0.1:3000/-/live > /dev/null 2>&1 || exit 1
ENTRYPOINT ["iceslab"]
CMD ["api"]
