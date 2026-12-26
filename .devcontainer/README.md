# Dev container

This container targets the native Go panel and the `panel-web` workspace. Its
Go feature provides the toolchain used by the current checks; verify `go
version` against the repository's `go.work` before a release build.
See the [web guide](../apps/panel-web/README.md) for the current React UI.

## Open it

VS Code with the **Dev Containers** extension:

1. Open the repo folder.
2. Command palette -> **Dev Containers: Reopen in Container**.
3. First build pulls the image and runs `post-create.sh` (offline pnpm install
   and panel-web setup). After that every terminal in VS Code is inside the container.

The container reuses the existing dev stack (`../docker-compose.yml`):
`postgres` and `redis`. The `app` container reaches them by
service name on the shared network. [Compose](../docker-compose.yml) also publishes those services on the host loopback interface. Check for port conflicts before starting the stack.

## Everyday commands (run inside the container)

```bash
pnpm --filter @iceslab/panel-web typecheck
pnpm --filter @iceslab/panel-web test:tools
pnpm --filter @iceslab/panel-web build
pnpm --filter @iceslab/panel-web budget
( cd apps/panel && go build ./cmd/iceslab )
pnpm --filter @iceslab/panel-web dev                 # Vite :5173
```

## Env model (important)

The app service intentionally sets no database or Redis credentials. Start the
Go panel with an explicit local `.env`/environment and keep synthetic test
databases isolated from the container's development services.

## Node-agent (Go)

```bash
cd apps/node && go build ./... && go vet ./... && go test ./...
```
