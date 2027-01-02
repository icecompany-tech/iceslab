# GRE R1 Panel Apply fixture

Synthetic entry/exit drawings rendered by `chainconfig.Render` for one
SS2022 AES-256 GRE link. The credential is deliberately two distinct
canonical 32-byte base64 keys in `server:user` form.

- `entry.json`: outbound carries `server:user`; no direct fallback or route rules.
- `exit.json`: inbound separates `server` into `password` and `user` into the
  per-user entry; listen is the private inner IPv4 address.

NODE/QA DTO compatibility is checked by `TestGREPanelApplyFixture` against
`apps/node/internal/server/testdata/gre-panel-{entry,exit}.json`; no NODE files
are changed by the PANEL test.
