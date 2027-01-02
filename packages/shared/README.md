# @iceslab/shared

Source-of-truth wire-format types for the panel ↔ node REST API.

Workspace-only TypeScript package, no build step, just `.ts` exported via `"main": "./src/index.ts"`. The panel-web imports these types directly; the Go panel and node-agent re-implement matching structs with `json:` tags in [`apps/panel/internal`](../../apps/panel/internal/) and [`apps/node/internal/dto/`](../../apps/node/internal/dto/).

## What's here

`src/transport.ts` covers every payload that travels over the panel→node mTLS HTTPS API:

- `ProtocolName` - `'hysteria' | 'xray' | 'amneziawg' | 'naive' | 'shadowsocks' | 'mtproto' | 'mieru'`
- `ProtocolCredentials` - per-protocol creds attached to a user
- `AddUserRequest` / `AddUserResponse`
- `RemoveUserRequest` / `RemoveUserResponse`
- `ApplyInboundsRequest` / `ApplyInboundsResponse`
- `InboundDto` + per-protocol `*InboundCfg` types
- `GetStatsResponse` - aggregated user counters
- `HealthcheckResponse` - `/healthz` shape with per-core status
- `NodeErrorResponse` - common error shape

## Adding a field

1. Edit [`packages/shared/src/transport.ts`](./src/transport.ts) - add the field, document its semantics in a comment.
2. Mirror it in [`apps/node/internal/dto/dto.go`](../../apps/node/internal/dto/dto.go) with the matching `json:` tag (camelCase preserved).
3. If it's a credential, also extend [`apps/node/internal/core/types.go`](../../apps/node/internal/core/types.go) `core.User` struct, then wire it into the dispatcher in [`apps/node/internal/server/server.go`](../../apps/node/internal/server/server.go).
4. Update the Go panel and node-agent simultaneously. There's no versioning machinery yet; mismatches surface as `INVALID_BODY` 400s.

## Recipe snapshot

The reproducible registry sync lives here, outside the retired Node panel:

```bash
pnpm --filter @iceslab/shared sync:recipes
pnpm --filter @iceslab/shared test:sync:recipes
```

It fetches the exact `RECIPES_REGISTRY` commit, verifies the pinned SHA-256,
validates every entry, and writes `src/recipes.snapshot.json` with a
deterministic serializer. The network sync is an explicit operator action;
normal builds consume only the committed snapshot.
