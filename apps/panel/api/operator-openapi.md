# Operator API contract

The [operator document](operator-openapi.json) covers the native `iceslab api` and its readiness check. The [edge document](openapi.json) records the earlier Fastify proxy contract for comparison. Subscription delivery runs on a separate listener.

From `apps/panel`, generate the operator document without connecting to PostgreSQL, Redis or a node.

```sh
go run ./cmd/iceslab api openapi > /tmp/operator-openapi.json
```

The command also accepts an output path. The CLI uses the binary's version. To refresh the committed fixture with a stable version after a reviewed contract change, run

```sh
UPDATE_GOLDEN=1 go test ./internal/app -run '^TestOperatorOpenAPIIsCommitted$' -count=1
git diff -- api/operator-openapi.json
go test ./internal/app -run '^TestOperatorOpenAPIIsCommitted$' -count=1
```

Huma provides the main and lookup route schemas. The session, heartbeat and bootstrap operations are described separately in `internal/app/operator_manual.go` because those handlers use the HTTP mux directly. The exporter checks the session list against the actual registrations.

`TestPanelWebNativeContract` compares the Fastify and Go HTTP methods and paths under `/api/`, normalizing path parameter names. The panel CI job runs this on a dedicated local database. It excludes automatic HEAD and OPTIONS registrations. It also exercises selected HTTP responses with synthetic data.

## Limits

- The inventory comparison cannot establish equality of every request body, response, permission or side effect. Some operations return dynamic JSON.
- Middleware enforces operator sessions, API token scopes, selected operations and rate limits. A missing security annotation in a generated operation does not grant anonymous access.
- Token-bearing bootstrap and preview URLs must stay out of logs and examples. Use synthetic data for contract testing.

## Web request types

After updating the operator document, run these commands from the workspace root with the workspace dependencies installed.

```sh
pnpm --filter @iceslab/operator-types --fail-if-no-match run generate
pnpm --filter @iceslab/operator-types --fail-if-no-match run check
```

Commit the resulting `apps/panel-web/src/lib/net/operator.d.ts` alongside the document. CI checks that the file can be reproduced. Node creation, updates, DNS and port checks use the generated request types. Response adapters and HTTP authentication still live in the web client. Type generation does not validate runtime responses.
