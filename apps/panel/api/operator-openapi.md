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

## Token creation and existing clients

The proposed change to `POST /api/api-tokens` requires an explicit, nonempty `scopes` array. Missing or empty scopes return HTTP 400 with `VALIDATION_ERROR` before a credential is issued. A list of operations alone is insufficient. Request only the permissions the integration uses.

```json
{"name":"region-reader","scopes":["regions:read"],"operations":["GET /api/regions"]}
```

The example permits reading regions. An empty operations array denies every operation. Never infer `["*"]` from a missing selection or retry a rejected request with broader permissions. Existing credentials retain their rights. When renaming an existing token, send its `name` and `expectedRevision` and omit both rights fields to preserve them.

Clients that omit scopes must change before this server update. Migrate token issuers first, test the explicit payload against the current server and check access to an allowed and a denied operation. Pause the rollout if any issuer still relies on implicit access. The required field is a breaking change under the compatibility check below. Contract approval and coordinated migration are still pending.

## Dedicated node preview and binding conflicts

`GET /api/product-access/dedicated-nodes/{id}/preview` is a new read-only operator action. Ship the panel and web assets together. The preview decoder requires all eight fields, including `ordinaryBindings`. A cached development bundle that expects seven fields will reject this response. Refresh that bundle and fetch the preview again. A missing field must never count as zero.

The count includes every enabled profile binding on the node, even when a host is hidden or inventory is stale. Migration 23 refuses existing overlaps with unreleased dedicated leases. Inspect the affected node and confirm withdrawal of its ordinary traffic before retrying. Disabling a database row alone does not prove that the agent stopped a listener. An enabled binding and an unreleased dedicated lease cannot be created together. Operator writes that encounter this constraint return HTTP 409 with `DEDICATED_NODE_CONFLICT`. The bulk host response identifies the affected item by its zero-based index.

## Web request types

After updating the operator document, run these commands from the workspace root with the workspace dependencies installed.

```sh
pnpm --filter @iceslab/operator-types --fail-if-no-match run generate
pnpm --filter @iceslab/operator-types --fail-if-no-match run check
```

Commit the resulting `apps/panel-web/src/lib/net/operator.d.ts` alongside the document. CI checks that the file can be reproduced. Node creation, updates, DNS and port checks use the generated request types. Response adapters and HTTP authentication still live in the web client. Type generation does not validate runtime responses.

## Compatibility checks

The panel job checks the edge, operator and [public subscription](subscription-v1-openapi.json) documents independently. Run the same check from the repository root in a checkout with Git history. Replace the base SHA with the target branch commit or the previous push.

```sh
GOWORK=off go install github.com/oasdiff/oasdiff@v1.44.0
python3 -I apps/panel/api/check-compatibility.py --base "$(git rev-parse origin/blackhole)" --oasdiff "$(go env GOPATH)/bin/oasdiff"
```

Pull requests compare against the base SHA and pushes use the previous tip. Manual runs and new refs use the first parent. If a document did not exist at the base, the comparison uses the first revision containing all three documents (`ef5f23b8`). A missing Git revision fails the job. External references are disabled.

The [severity overrides](oasdiff-levels.txt) protect optional response fields, error statuses, alternatives and explicit nulls. Clients distinguish missing values from null, and use error responses to select the correct screen. A self-test accepts an optional query parameter and requires the detector to identify deliberately incompatible changes on temporary copies. Golden tests separately verify that the committed contracts reflect the current Go exports.
