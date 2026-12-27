# Iceslab Node Agent

Single static Go binary that runs on each VPS hosting proxy cores.

## Configuration

The agent reads the following environment variables.

### Core (required)

| Var | Default | Description |
|---|---|---|
| `NODE_PAYLOAD` | required | Base64url-encoded JSON blob issued by the panel on `POST /api/nodes`. Contains the agent's mTLS cert + key and the panel CA. |
| `NODE_HOST` | `0.0.0.0` | Listen address for the panel-facing mTLS HTTPS server. |
| `NODE_PORT` | `1337` | Listen port for the mTLS HTTPS server. |

### Address inventory (Linux)

`GET /v1/address-inventory` serves a cached snapshot to the verified, pinned
panel mTLS client. The agent reads rtnetlink on startup, every minute and after
link, address or route changes. A refresh can temporarily leave the endpoint
unavailable.

External measurements are disabled when `NODE_ADDRESS_REFLECTORS` is unset.
To enable them, configure a JSON array of two operator-controlled reflectors
with distinct IDs, hosts and destination IPs. Supply `ipv4` and/or `ipv6` for
each, or use a literal IP in the HTTPS URL. Example with documentation addresses:

```json
[
  {"id":"egress-a","url":"https://observer-a.example/peer","ipv4":"192.0.2.10","ipv6":"2001:db8::10"},
  {"id":"egress-b","url":"https://observer-b.example/peer","ipv4":"198.51.100.20","ipv6":"2001:db8::20"}
]
```

Each observer returns HTTP 200 with one plain-text source IP in the request's
family. The agent verifies the HTTPS certificate for the configured host with
system trust roots. It uses fixed destinations, without DNS, proxy or redirects,
and binds both the source address and its interface. Bind or transport failures
are reported as unavailable. Invalid configuration leaves external measurements
off.

Interface labels in both addresses and routes keep ordinary Linux names.
Names that cannot be represented as plain inventory labels use `ifname:`
followed by lowercase hex of the original bytes. These labels are for display
and correlation only. Address IDs and socket binding use the kernel name.

### Hysteria

| Var | Default | Description |
|---|---|---|
| `HYSTERIA_BINARY` | (none) | Path to `hysteria` executable. Empty means callback-only mode (no subprocess; Hysteria runs as a separate systemd unit). |
| `HYSTERIA_CONFIG` | (none) | Path to Hysteria YAML config. Used in subprocess mode and also when the server runs as a separate systemd unit (`ApplyInbound` rewrites this file). |
| `HYSTERIA_AUTH_HOST` | `127.0.0.1` | Bind host for the local `/auth` callback that Hysteria's `auth.type: http` calls. |
| `HYSTERIA_AUTH_PORT` | `9000` | Bind port for the local `/auth` callback. |
| `HYSTERIA_HOSTNAME` | (none) | Public FQDN used for ACME (Let's Encrypt http-01) cert issuance. Required for `ApplyInbound` to render `config.yaml`. |
| `HYSTERIA_ACME_EMAIL` | (none) | Contact address Let's Encrypt uses for renewal warnings. Required for `ApplyInbound` to render. |
| `HYSTERIA_LISTEN_PORT` | `443` | Public UDP port hysteria listens on. |
| `HYSTERIA_SERVICE_UNIT` | (none) | systemd unit to `systemctl restart` after `ApplyInbound` rewrites the config (e.g. `hysteria-server.service`). Empty means write file but skip restart. |

### Xray

The Xray adapter registers only when `XRAY_REALITY_PRIVATE_KEY` is set. Without the private key the inbound config would be invalid, so the adapter is skipped cleanly on single-protocol nodes.

| Var | Default | Description |
|---|---|---|
| `XRAY_REALITY_PRIVATE_KEY` | (enables adapter) | x25519 private key. Generate with `xray x25519`. |
| `XRAY_REALITY_SHORT_IDS` | (none, required) | Comma-separated REALITY shortIds (e.g. `abc123,def456`). Adding or removing rebuilds the inbound. |
| `XRAY_REALITY_SERVER_NAMES` | `www.cloudflare.com` | Comma-separated SNI values clients may claim. |
| `XRAY_REALITY_DEST` | `www.cloudflare.com:443` | TLS handshake target the inbound forwards mismatched probes to. |
| `XRAY_PORT` | `443` | TCP port the Xray inbound listens on. |
| `XRAY_BINARY` | (none) | Path to `xray` executable. Empty means config-only mode (writes `config.json` but doesn't spawn xray). |
| `XRAY_API_PORT` | `8080` | Loopback port for the gRPC StatsService inbound. The adapter shells out to `xray api statsquery -server 127.0.0.1:<port>` to read and drain per-user byte counters every poll. Always binds 127.0.0.1; never expose externally. |
| `XRAY_CONFIG` | `/etc/xray/config.json` | Path the adapter writes the generated config to. |

### Shadowsocks

Shares the xray binary, auto-registers when `XRAY_BINARY` is set. Stays inert until the panel pushes an `ApplyInbound` with a method, then spawns its own xray subprocess on a separate config and listen port.

| Var | Default | Description |
|---|---|---|
| `SHADOWSOCKS_CONFIG` | `/etc/xray/shadowsocks.json` | Path for the SS-specific xray config (separate from the VLESS one). |
| `SHADOWSOCKS_PORT` | `8388` | TCP port the SS inbound listens on (historic SS default). |
| `SHADOWSOCKS_API_PORT` | `8081` | Loopback port for the gRPC StatsService. Set one above `XRAY_API_PORT` (8080) to avoid conflict if both run on the same node. Always binds 127.0.0.1. |
| `SHADOWSOCKS_METHOD` | (none) | Cipher pre-seed. Empty means wait for first ApplyInbound. Valid: `2022-blake3-aes-{128,256}-gcm`, `2022-blake3-chacha20-poly1305`, `chacha20-ietf-poly1305`, `aes-{128,256}-gcm`. |

Per-user password is `user.xrayUuid` (no separate credential).

### NaiveProxy

NaiveProxy multi-user mode requires a custom Caddy build with the `klzgrad/forwardproxy@naive` plugin (the upstream `naive` standalone is single-tenant only). Run the bootstrap script once per VPS:

```bash
sudo bash apps/node/scripts/bootstrap-naive.sh
```

Installs Go if missing, then xcaddy, then compiles `/usr/local/bin/caddy-naive` with the forward_proxy plugin linked in. Re-run periodically to keep the Chromium-coupled TLS fingerprint fresh; NaiveProxy upstream bumps the Chromium baseline roughly every 30 days.

### AmneziaWG

Before the agent can manage AmneziaWG inbounds, the host needs the `amneziawg` kernel module and `awg` / `awg-quick` userspace tools. Bootstrap script as root:

```bash
sudo bash apps/node/scripts/bootstrap-amneziawg.sh
```

Installs the upstream PPA (Ubuntu/Debian only), pulls `amneziawg`, `amneziawg-tools`, `amneziawg-dkms`, then verifies the kernel module loads. On DKMS failure (ARM containers, custom kernels) the script prints the userspace `amneziawg-go` fallback path; throughput drops from kernel-native (~92 Mbps) to userspace (~33 Mbps) but the inbound still works.

### Multiple AWG devices on a lab node

The Linux agent can register one or two explicit profile and binding pairs.
This requires a pinned panel, the current systemd unit and both
`NODE_AWG_DEVICES` and `NODE_AWG_DEVICE_KEY_DIR`. Enrollment persists
across restarts and prevents an ordinary reset or downgrade. Review
[the AWG device procedure](../../scripts/ops/e4-awg-devices-ru.md)
before enabling it. Keep the variables unset on existing legacy nodes.

## Build

```bash
cd apps/node
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(git describe --tags --always)" -o iceslab-node .
```

The `-X main.version` part is the version the agent reports to the panel: a
release tag, or the short commit between releases. Without it the agent says
`dev`. The installer builds it the same way.

## Run

```bash
NODE_PAYLOAD="$(cat payload.b64)" ./iceslab-node
```

## GRE links

Check [GRE prerequisites and acceptance](../../scripts/ops/gre.md) before enabling a link. Startup reads `NODE_GRE_STATE_DIR` and `SINGBOX_BINARY`. Installing a core alone does not establish readiness.

## Endpoints

Selected [panel routes](internal/server/server.go) are listed below. The [legacy user routes](internal/server/entry_http.go) refuse writes if the agent owns the entry configuration or cannot determine ownership. Use the versioned reconciliation routes for the current panel.

All endpoints require panel mTLS client cert (`tls.RequireAndVerifyClientCert`).

| Method | Path | Notes |
|---|---|---|
| GET  | `/healthz` | Inspect `status` even on HTTP 200. A failed configured core, a stopped required chain or a failed resolver probe can cause `degraded`. An idle, unconfigured core alone does not. |
| POST | `/v2/reconcileUser` | Reconcile a user's desired state. |
| POST | `/v2/reconcileEntryUser` | Reconcile access at the entry. |
| POST | `/applyInbounds` | Apply the panel's inbound configuration. |
| POST | `/addUser`     | Fan-out to all registered adapters. |
| POST | `/removeUser`  | Fan-out to all registered adapters. |
| GET  | `/stats`       | Aggregated counters across adapters. |

For GRE, the panel obtains the generation, verifies proof and sends intent and control messages through the [GRE routes](internal/grewire/grewire_gen.go). Check the agent's reported capabilities independently of `status`.

Per-adapter behaviour:

- Hysteria - `AddUser` updates the in-memory password→user map; client reconnects authenticate via the local `/auth` callback. No subprocess restart.
- Xray tries live user updates through `xray api adu` and `rmu` for supported inbounds. The [adapter](internal/core/xray/adapter.go) can fall back to a restart when it cannot confirm the update.
