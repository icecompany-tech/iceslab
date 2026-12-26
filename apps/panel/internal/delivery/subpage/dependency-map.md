# Subpage source dependency map

This map records the neutralisation boundary. It is intentionally build-time
documentation: the Go runtime reads the committed `assets/registry.json` and
embedded client files, and does not read the shared TypeScript tree or the
filesystem at request time.

## Labels

- `packages/shared/src/subpage/subpage-labels.json` is the neutral RU/EN
  source. It contains serialisable values and explicit templates for the two
  former function fields.
- `packages/shared/src/subpage/subscription.page-text.ts` is the typed adapter
  and exports the existing `Labels`/`L` API. `volume(used, limit)` and
  `protocolsEmpty(list)` remain functions; helper templates never leak through
  the adapter or JSON serialisation.
- `apps/panel/internal/delivery/subpage/gen/labels_source.go` projects that
  source for Go parity and the generator. It does not use generated assets as a
  source.

## App registry

1. `packages/shared/src/subpage/page-catalog.json` is the neutral serialisable
   source: clients, ordered app selections, platform glyph/order/labels and
   app-name-to-glyph references. It contains no generated registry blob.
2. `packages/shared/src/clients.ts` exposes the typed `CLIENTS` compatibility
   API from that source. The independent test fixture is
   the archived Fastify `src/lib/testdata/catalog-head.json`; production does not
   import test data.
3. `packages/shared/src/subpage/subscription.page-apps.ts` resolves ordered app
   selections through `CLIENTS`; its existing `AppDef`/`L` API, links,
   capabilities and order are unchanged.
4. `subscription.page-icons.ts` exposes a typed adapter over the neutral
   `packages/shared/src/subpage/glyphs.json` geometry source; `APP_MARK` comes
   from the neutral icon-reference map. Go reads the same glyph source and
   resolves the same names, platforms and sites.

## Format doors

- `packages/shared/src/transport-catalog.json` is the neutral source for
  `PROTOCOL_NAMES`, `DOORS`, `XRAY_SUBPROTOCOLS` and every `FORMAT_DOORS` cell.
- `packages/shared/src/transport.ts` keeps the typed public exports and runtime
  `doorOf`/`formatCarries` logic over that neutral catalog. The independent
  test fixture remains outside production imports.
- `apps/panel/internal/delivery/subpage/generate-assets.ts` derives
  `fallbackFormats` from those values: Xray expands through
  `XRAY_SUBPROTOCOLS`; other protocols use `doorOf({ protocol })`; each door
  is selected only when `FORMAT_DOORS[format][door].carried` is true.
- Subscription format builders and their tests also consume `FORMAT_DOORS`, so
  moving it before the app catalog would create a second rule table.

The TS parity tests cover every format/door cell. Go validates the same neutral
source and rejects malformed cells. The autonomous Go generator in
`subpage/cmd/generate-assets` now consumes all neutral sources and is selected by
`go:generate`; CI runs an independent TS reference and compares both against
committed assets. The legacy tables are no longer production exports.
