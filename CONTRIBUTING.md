# Contributing

Bug reports and small pull requests are welcome. For larger changes, open an issue first so we can agree on the scope. Include the branch and version when reporting a bug.

[Engineering standard in Russian](CONTRIBUTING.ru.md) · [Pull request template](.github/pull_request_template.md)

## Development setup

Use Node.js 22.22, pnpm 10.33.2, Go 1.27.3 and Docker Compose v2.20 or later. Run the commands below from the repository root.

### Go preview (`blackhole`)

The API and background workers live in [apps/panel](apps/panel/). The React interface lives in [apps/panel-web](apps/panel-web/). To start the web development server, run

```bash
pnpm install --frozen-lockfile
pnpm --filter @iceslab/panel-web dev
```

The subscription page sources live in `packages/shared/src/subpage`; neutral JSON catalogs feed the typed TS adapters and the Go-owned `apps/panel/internal/delivery/subpage/cmd/generate-assets` entrypoint. The Go-owned template source is `apps/panel/internal/delivery/templates/gen/catalog.go`, while `packages/shared/src/templates.defaults.ts` remains the compatibility reference until the legacy template generator is retired. From the repository root, run `pnpm --filter @iceslab/shared install --frozen`, then run `go generate ./internal/delivery/subpage` and `go generate ./internal/delivery/templates` separately from `apps/panel`; both generators work before their generated outputs exist. Commit generated assets and `defaults.go` with the sources. CI rebuilds subpage assets in a clean directory with Go, reruns the independent TS reference, compares both with committed assets, and preserves the strict template comparison. The separate comparison fixtures for sample rendering and validation remain test-only references.

Core installation pins are edited in `packages/shared/src/core-versions.catalog.json`; keep the eight component keys and their order stable, update the JSON source first, then run `go generate ./apps/panel/internal/fleet/nodecreate` to refresh the embedded `builtins.json`. The compatibility adapter in `core-versions.ts` and the admission manifest are checked by CI; do not edit generated values or trusted hashes by hand.

For a complete test installation, follow the [Go Compose guide](scripts/ops/go-compose.md). Use a separate database and Redis instance. The [operator API reference](apps/panel/api/operator-openapi.md) explains how to generate and verify the API contract.

### Fastify and the 0.3.x interface

```bash
pnpm install
docker compose up -d postgres redis postgres-test
pnpm --filter @iceslab/panel-backend exec prisma migrate dev
pnpm --filter @iceslab/panel-backend dev     # backend on :3000
pnpm --filter @iceslab/panel-frontend dev    # SPA on :5173
```

## Branches

- `main` is the stable release branch. Keep it deployable.
- `blackhole` contains the Go preview. Base Go panel and panel-web changes on this branch and target it in your pull request.
- `develop` is the integration branch for the 0.3.x line. It publishes rolling
  images to GHCR under the `develop` tag, which is what test servers pull.
- For the 0.3.x line, branch off `develop` and open your PR back into `develop`. A fix for a
  released bug can target `main` directly; say so in the PR.

## Before opening a PR

For the Go panel and its web interface, start with these checks. Database and integration tests require the isolated services described in [CI](.github/workflows/ci.yml).

```bash
go test ./apps/panel/... ./apps/node/...
pnpm --filter @iceslab/panel-web typecheck
pnpm --filter @iceslab/panel-web lint
pnpm --filter @iceslab/panel-web test
```

For the Fastify backend and the 0.3.x interface, run

```bash
pnpm --filter @iceslab/panel-backend exec tsc --noEmit
pnpm --filter @iceslab/panel-frontend exec tsc -b --noEmit
pnpm --filter @iceslab/panel-backend test
cd apps/node && go build ./... && go test ./...
```

If you touched the wire format between panel and node (`packages/shared/src/transport.ts`), mirror the change in `apps/node/internal/dto/dto.go` with matching `json:` tags. The two sides have no version negotiation; mismatched fields surface as `INVALID_BODY` 400s.

## How we write code

The goal is code that rarely needs touching: a change lands where the requirement changed, and nowhere else.

- **Extend by adding.** A new protocol, client format or check is a new adapter or package plugged into an existing registry, not another branch in a `switch` spread across the codebase.
- **Keep a module's public surface small.** Use another module only through what it exports for others; do not reach into its internals or its tables.
- **Public contracts only grow.** What clients and nodes already read (subscription output, API responses) can gain fields; do not rename or remove one in place. The panel-node wire format has no version negotiation yet, so change both of its sides in the same commit, as described above.
- **Errors are values.** Handle an error or return it with context. No empty `catch`, no `_ = err`. A refusal tells the user what happened and carries a code.
- **No new global state.** Pass dependencies in through constructors.
- **Test through the public surface.** Output formats are covered by golden files; anything an engine accepts silently (`check` passes) is proven by a live test.
- **Abstract on the third repetition**, not the first. A little copying is cheaper than the wrong abstraction.
- **Make code easy to delete.** Temporary flags and compatibility branches carry a removal date.

## Comments and verification

Follow [.editorconfig](.editorconfig), use `gofmt` for Go and run the package's
own checks. Write source comments in English. Explain why a constraint matters,
especially across retries, transaction boundaries and upgrades. Update comments
with the code. A Go API comment starts with the exported name.

Reproduce a bug before fixing it. Test the observable behavior and a refusal
case, including effects that must not occur. Use disposable stores for tests
that write data. In the PR, identify the revision, commands, environment and
outcome. Call out skipped, blocked or unrun checks and what was simulated.
A successful build alone does not establish runtime compatibility.

## Commit boundaries

Keep one independently reviewable change per commit. Include its regression test
and any generated output. Order commits so each builds with its own dependencies.
Keep changes that must ship together in one commit, including both ends of an
unversioned contract. Split unrelated edits in a shared file with `git add -p`.

Review `git diff --cached` and run `git diff --cached --check` before each commit.
For a nontrivial change, follow the English subject with a blank line and explain
the affected module, the reason for the change and how to verify the result.
Document migration order and recovery in the PR when relevant.

Prefer a follow-up commit on a shared branch. Rewriting published history needs
explicit agreement, a saved copy of the original tip and `--force-with-lease`
with the exact expected remote SHA. For a history-only split, verify that the
final tree is unchanged.

## Commit messages

Lowercase prefix + short description. Examples:

```
fix(awg): default subnet to 10.66.66.0/24 to avoid host-gateway collision
feat(panel): add Mieru protocol support
docs: document Hysteria port-hopping caveats
chore(deps): bump prisma to 7.8
```

Write your own commit messages and PR descriptions, in your own words. Using an
AI assistant to help with the code is fine, but keep its fingerprints out of the
history: no `Co-Authored-By: <assistant>` trailers, no "Generated with ..."
footers, and no machine-generated boilerplate in the PR body. State the problem,
the root cause, and what you changed, concisely. A PR that carries assistant
attribution gets sent back for a clean rewrite before it lands, so starting
clean saves everyone a round trip.

## Reporting bugs

Use https://github.com/icecompany-tech/iceslab/issues/new. Include:

- Iceslab version (tag or commit SHA)
- VPS distro and version
- Protocol involved
- Relevant logs (`journalctl -u iceslab-node`, panel-backend stdout)
- What you tried, what happened, what you expected

For security issues see [SECURITY.md](./SECURITY.md) - don't file public issues for those.

## License

By contributing you agree your changes are licensed under AGPL-3.0-or-later, same as the rest of the project.
