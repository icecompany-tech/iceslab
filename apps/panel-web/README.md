# IceSLab panel-web

React interface for the Go panel on `blackhole`. Use the Node and pnpm versions in the [workspace manifest](../../package.json). Start a [local Go Compose panel](../../scripts/ops/go-compose.md) first. For its default host port, run these commands in a POSIX shell from the repository root. Substitute your `GO_HTTP_PORT` if you changed it.

```sh
pnpm install --frozen-lockfile
PANEL_API=http://127.0.0.1:8080 pnpm --filter @iceslab/panel-web dev
```

Vite starts the UI only. Without `PANEL_API`, the [proxy](vite.config.ts) defaults to `http://127.0.0.1:2515` for `/api`, `/admin`, `/health` and `/sub/`. If the UI loads but requests fail, check the target port and the panel health endpoint first.

For local browser edits, configure the API with the exact origin shown in the browser address bar. For example, if Vite serves `http://localhost:5173`, set `GO_PUBLIC_URL=http://localhost:5173` in the isolated development Compose environment before starting it. A standalone API uses `ICESLAB_STAND_PUBLIC_URL`. Keep `PANEL_API` pointed at the backend. Vite preserves the browser's Origin. A different host or port causes HTTP 403 for protected session writes, including a squad edit that sends `policyIds: []` or `exitAcl: []`. Keep the deployment's public HTTPS URL separate from local settings.

## Verify a change

```sh
pnpm --filter @iceslab/panel-web typecheck
pnpm --filter @iceslab/panel-web lint
pnpm --filter @iceslab/panel-web test
pnpm --filter @iceslab/panel-web build
pnpm --filter @iceslab/panel-web budget
```

Run the budget check against the fresh build. For API changes follow the [operator schema workflow](../panel/api/operator-openapi.md). Regenerate [operator.d.ts](src/lib/net/operator.d.ts) from [operator-openapi.json](../panel/api/operator-openapi.json) and review both diffs.

For [GRE](../../scripts/ops/gre.md), verify the selected protocol, both endpoints and the server refusal in the form. Confirm actual connectivity separately with a test subscription.
