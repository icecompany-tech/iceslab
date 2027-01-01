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
| `HYSTERIA_CONFIG` | (none) | Path to the Hysteria YAML. The managed unit and the agent use `/run/iceslab-hysteria/config.yaml`. The agent unit owns that runtime directory and removes it on stop. Hysteria is bound to the agent lifetime. On reboot the runtime directory is empty until the agent restores accepted inbounds. A new agent binary alone leaves existing units and environment files unchanged. Upgrade both service units and the agent environment together. Verify `BindsTo=iceslab-node.service`, `RuntimeDirectory=iceslab-hysteria` and `RuntimeDirectoryPreserve=no`. A missing or inconsistent setting prevents the agent from attesting dedicated retirement. Keep manually managed files separate. |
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

Timed access on a dedicated Linux lab node requires two additional
local service settings. Pin the trusted `/usr/sbin/nft` binary with
`NODE_AWG_DEVICE_NFT_SHA256`. For one pair set `NODE_AWG_DEVICE_LEASE_INTERFACE`
to `awg0` or `awg3`. For isolated agent tests with two pairs use exactly
`awg0,awg3`. The first pair in `NODE_AWG_DEVICES` belongs to 1.x, the
second to 3.1. Use separate UDP ports and disjoint IPv4 subnets. The
journal pins both mappings. With distinct server keys, enroll and verify
each binding separately on the panel before serving either. The first
enrollment pins v3 on the node, including future inputs, but confirms
only the selected binding. A node already pinned to v2 cannot switch.
Set `ICESLAB_AWG_OWNER_REQUIRE_LEASE=1` on each lab owner service before
first issue. Timed mode selects only the v3 device route. The
agent rejects an existing interface or filter table. Automatic recovery
after a process restart is still under test. Do not enable this on a
serving node.

### AWG port cleanup receipts on a Linux exit

Both `POST /v1/awg/ports/cleanup-receipt` and
`POST /v1/awg/ports/check-permit` are off by default. The
agent requires a pinned panel certificate and all three local settings.

* `NODE_AWG_PORT_RECEIPT_DIR` points to an absolute, canonical private
  directory. The operator provisions separate `controller/<installation>`
  and `agent/<installation>` directories using lowercase UUIDs. All these
  directories must belong to the effective root user with mode 0700.
  Journal files use 0600. Symlinks are rejected.
* `NODE_AWG_PORT_GENERATION` identifies the exit generation by canonical UUID.
* `NODE_AWG_PORT_NFT_SHA256` pins the 64 lowercase hex digits of the trusted
  executable at `/usr/sbin/nft`. The host must allow sealed executable
  images and provide nftables and conntrack readback in the same namespace.

Partial settings or failure to run the sealed image with `--version`
prevent startup. Both endpoints only read existing controller and agent
records. Neither can create a record, close a port or issue a reservation.
For a single reservation, the permit check validates the local installation,
its intent and mapping, and a live timed element in two kernel reads at
one nftables generation. A positive observation does not prove reachability
from the public network or authorize a state transition.
Changing boot, network namespace or exit generation invalidates the old
proof. Replacing the pinned executable requires a trusted configuration
review and agent restart. The isolated handover lab tests a process restart
within one boot. Production journal provisioning remains separate.

### Optional exit withdrawal

`NODE_AWG_PORT_WITHDRAW=1` additionally enables
`POST /v1/awg/ports/withdraw` on Linux. It requires all receipt settings.
Omit the variable for read-only operation. Other values prevent startup.
The scheduler needs its own `ICESLAB_AWG_PORT_WITHDRAW=1` setting.
The command is restricted to a single reservation with matching local
journals. It closes the gate before removing hooks. Old flows can keep
a withdrawal pending, including after a 409. The caller must request a
separate cleanup receipt before reusing any ports. Keep both journals
when disabling the command. This path never creates or rearms a grant.

The Linux installer is exercised by the isolated T15 panel handover lab.
It prepares a closed table, validates a fresh controller pin, and submits
one generation-bound activation per socket claim. The marker survives
withdrawal. Losing the activation result requires inspection and closure,
never resubmission.

On Linux, `ConfigurePortInstallation` requires the same recovered executor
as the configured GRE controller and a trusted reservation lookup. Resolve
the committed installation, grant, lease and route using only the reservation
ID and version. Never authorize a mapping from its incoming fields. The
agent rechecks admission and local route ownership on every claim check.
The pinned mTLS POST routes `/v1/awg/ports/prepare`, `/v2/awg/ports/arm`,
`/v3/awg/ports/commit` and `/v3/awg/ports/open` remain absent at ordinary
startup. Upgrade the panel and exit together. The legacy v1 ARM and v2
COMMIT routes are disabled. ARM and COMMIT both acknowledge a closed
installation. Only after each successful database commit may the panel
revalidate the grant under fresh locks and send the next command. OPEN
requires a fresh nonce, the ARM nonce in `commitOf`, the COMMIT nonce in
`openOf`, identical scope and the original deadline. Neither a restart
nor a lost acknowledgement allows reissuing the command. While the port is
still closed, OPEN requires a fresh issuer lookup for the current transaction.
The agent then checks local route ownership and the kernel state. A missing OPEN
response may mean the rule is live. Withdraw and verify cleanup.

The scheduled lab provisions
`NewAWGPortLookup` separately with a fixed dialer, a panel certificate
pin, trust roots and the exit certificate. Each observation sends a
fresh nonce and the reservation reference to `/v1/awg/ports/lookup`
over TLS 1.3. The panel checks the exit pin and committed authority.
A timeout, mismatch or conflict fails the observation. No lookup
endpoint or trust material comes from the install request.

The panel stand runs `iceslab awg-port-lookup` on an explicit loopback
address. On Linux, `ConfigurePanelPortInstallation` accepts the recovered
exit runtime, a local endpoint and the lowercase SHA-256 server leaf pin.
It uses the agent certificate store on each call and discards a result
if the current certificate has changed. The endpoint can be a canonical
loopback IP and port, or a private Unix socket relaying TLS to 127.0.0.1
for a transit-only exit. Use a 0600 socket in a 0700 directory owned by
the agent. A replaced socket or directory requires reconfiguration.
Ordinary startup does not yet supply the recovered GRE controller.

The isolated `--router-install` and `--router-scheduled` labs use a
test-only synthetic GRE issuer. `test-e4-awg-port-claim.sh` exercises the
controller, local uplink and real TCP/UDP binds with simulated GRE and RPDB.
A failed submission requires withdrawal. The optional prepared digest on
a cleanup conflict is only for withdrawal recovery, never a release receipt.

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
