#!/usr/bin/env bash
# Install Hysteria 2 on an Ubuntu/Debian VPS and wire it into the node-agent.
#
#   - places the pinned, checked binary at /usr/local/bin/hysteria;
#   - writes /etc/systemd/system/hysteria.service. The agent runs hysteria
#     through it (HYSTERIA_SERVICE_UNIT): it writes the config and restarts
#     the unit on every push. The unit starts only once a config exists, so a
#     node waiting for its first push does not crash-loop;
#   - writes the hysteria block of the agent's env (lib/node-env.sh): binary,
#     config, auth callback port, the unit, and the traffic-stats listener and
#     secret. The secret is kept across runs: the config on disk carries it;
#   - sets up the port-hopping redirect (iceslab-hyhop.service) for the UDP
#     range in HYSTERIA_PORT_RANGE, and prefers IPv4 in gai.conf.
#
# E20, stand 2026-09-24: all of the above but the binary used to be done only
# by install-iceslab-node.sh for --protocol hysteria, so hysteria added to a
# node later was a binary the agent never used.
#
# Idempotent, safe to rerun: a node already on the pinned version keeps its
# binary, a node on any other version is moved onto it; the unit and the env
# block are written either way.
#
# Flags:
#   --restart-agent  restart iceslab-node at the end
#   --remove         take hysteria off the node instead (refused while it runs)
#
# Env overrides (both or neither: a version nobody checked has no checksum):
#   HYSTERIA_VERSION  release to install instead of the pin, e.g. 2.12.3
#   HYSTERIA_SHA256   sha256 of hysteria-linux-<arch> of that release
# and, on its own:
#   HYSTERIA_PORT_RANGE  START-END for port-hopping, empty to turn it off;
#                        unset keeps the node's last (20000-50000 on a new one)
set -euo pipefail

log()  { printf '\033[1;34m[bootstrap]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m[fail]\033[0m %s\n' "$*" >&2; exit 1; }

# shellcheck source=lib/node-env.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib/node-env.sh"
node_env_flags "$@" || fail "usage: $0 [--restart-agent]"

[[ $EUID -eq 0 ]] || fail "Must be run as root (sudo bash $0)"

INSTALL_PATH=/usr/local/bin/hysteria
RECEIPT="${INSTALL_PATH}.iceslab-sha256"
exec 9>/run/lock/iceslab-bootstrap-hysteria.lock
flock -x 9
# Never leave an unacknowledged candidate on the boot volume. After a
# reboot the agent restores the accepted set and rewrites the runtime YAML.
HYSTERIA_CONFIG_PATH=/run/iceslab-hysteria/config.yaml
HYSTERIA_UNIT=/etc/systemd/system/hysteria.service

# The six the agent needs, and nothing that belongs to one install (hostname,
# ACME e-mail: install-iceslab-node.sh writes those from its own flags, and
# the panel pushes the hostname anyway).
wire_env() {
  local secret
  secret="$(node_env_keep HYSTERIA_STATS_SECRET "")"
  if [[ -z "$secret" ]]; then
    secret="$(openssl rand -hex 24 2>/dev/null || head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')"
  fi
  node_env_block hysteria \
    "HYSTERIA_BINARY=$INSTALL_PATH" \
    "HYSTERIA_CONFIG=$HYSTERIA_CONFIG_PATH" \
    "HYSTERIA_AUTH_PORT=$(node_env_keep HYSTERIA_AUTH_PORT 9000)" \
    "HYSTERIA_SERVICE_UNIT=hysteria" \
    "HYSTERIA_STATS_LISTEN=$(node_env_keep HYSTERIA_STATS_LISTEN 127.0.0.1:9999)" \
    "HYSTERIA_STATS_SECRET=$secret"
}

# The unit the agent restarts. Rewritten only when it differs, so a rerun does
# not reload systemd for nothing. Enabled, not started: without a config it has
# nothing to run, and the agent's first push starts it.
#
# A-267, A-265: HYSTERIA_LOG_LEVEL=error. At its default (info) hysteria logs
# every "client connected" / "client disconnected" with the client's address
# and the user's id (app/cmd/server.go:1805-1809 at app/v2.12.3), and at warn
# every "TCP error" / "UDP error" with the same and where to (:1820, :1832): a
# journal of who connected from where. error keeps the server's own trouble
# only. The variable is upstream's own (app/cmd/root.go:24, appLogLevelEnv).
write_unit() {
  local want
  want="$(cat <<EOF
[Unit]
Description=Hysteria 2 server (run by iceslab-node)
After=network-online.target iceslab-node.service
BindsTo=iceslab-node.service
Wants=network-online.target
ConditionPathExists=${HYSTERIA_CONFIG_PATH}

[Service]
Type=simple
Environment=HYSTERIA_LOG_LEVEL=error
ExecStart=${INSTALL_PATH} server -c ${HYSTERIA_CONFIG_PATH}
Restart=always
RestartSec=5
LimitNOFILE=1048576
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE

[Install]
WantedBy=multi-user.target
EOF
)"
  mkdir -p "$(dirname "$HYSTERIA_CONFIG_PATH")"
  if [[ ! -f "$HYSTERIA_UNIT" ]] || [[ "$(cat "$HYSTERIA_UNIT")" != "$want" ]]; then
    printf '%s\n' "$want" >"$HYSTERIA_UNIT"
    systemctl daemon-reload
    log "Wrote $HYSTERIA_UNIT"
  fi
  systemctl enable hysteria.service >/dev/null 2>&1 || warn "could not enable hysteria.service"
  # Upstream's own units, if an older install left them: a second hysteria on
  # the same port is what "address already in use" looks like.
  systemctl disable --now hysteria-server.service >/dev/null 2>&1 || true
}

# Port-hopping: one NAT-PREROUTING rule redirecting `udp START:END` to the
# listen port, owned by iceslab-hyhop.service (oneshot: ExecStart adds it,
# ExecStop removes it, restored on boot), so clients can rotate the destination
# port per connection (`mport=` in the link) past a fixed-port UDP throttle.
#
# Moved here from install-iceslab-node.sh (E34, 25.09): it sat in the step that
# also STARTED hysteria before the panel's first push, and a hysteria added to
# a node later got none. HYSTERIA_PORT_RANGE is START-END (the installer passes
# its --hysteria-port-range); empty turns it off. The panel's per-profile range
# must lie inside it.
#
# Unset keeps what this node was given last, recorded in PORT_RANGE_FILE: the
# panel's "how to install" reruns this script with no range at all, and reading
# unset as the default would put an operator's 30000-40000 (or their "off")
# back to 20000-50000 behind their back. Only a node never given one gets the
# default. Not in the agent's env block: the agent reads nothing of it, and
# that block holds only what the agent reads.
PORT_RANGE_FILE=/etc/hysteria/port-range
HYHOP_BIN=/usr/local/bin/iceslab-hyhop
HYHOP_UNIT=/etc/systemd/system/iceslab-hyhop.service
LISTEN_PORT=443

port_range() {
  if [[ -v HYSTERIA_PORT_RANGE ]]; then
    printf '%s' "$HYSTERIA_PORT_RANGE"
  elif [[ -f "$PORT_RANGE_FILE" ]]; then
    tr -d '[:space:]' <"$PORT_RANGE_FILE"
  else
    printf '20000-50000'
  fi
}
PORT_RANGE="$(port_range)"

# record_port_range: what the next run without HYSTERIA_PORT_RANGE keeps.
record_port_range() {
  mkdir -p "$(dirname "$PORT_RANGE_FILE")"
  printf '%s\n' "$PORT_RANGE" >"$PORT_RANGE_FILE"
}

port_hopping() {
  if [[ -z "$PORT_RANGE" ]]; then
    record_port_range
    # Off means off: a redirect an earlier run set up goes too.
    if [[ -f "$HYHOP_UNIT" ]]; then
      systemctl disable --now iceslab-hyhop.service >/dev/null 2>&1 || true
      rm -f "$HYHOP_UNIT" "$HYHOP_BIN"
      systemctl daemon-reload
      log "port-hopping off (HYSTERIA_PORT_RANGE is empty): removed the redirect"
    else
      log "port-hopping off (HYSTERIA_PORT_RANGE is empty)"
    fi
    return 0
  fi
  # Checked BEFORE it goes into a script root runs, and before it is recorded.
  [[ "$PORT_RANGE" =~ ^([0-9]{4,5})-([0-9]{4,5})$ ]] \
    || fail "HYSTERIA_PORT_RANGE must be START-END (1024..65535), got: $PORT_RANGE"
  local start="${BASH_REMATCH[1]}" end="${BASH_REMATCH[2]}"
  (( start >= 1024 && end <= 65535 && end > start )) \
    || fail "HYSTERIA_PORT_RANGE out of bounds: $PORT_RANGE (need 1024<=start<end<=65535)"
  record_port_range
  if ! command -v iptables >/dev/null 2>&1; then
    warn "iptables not installed; no port-hopping redirect"
    return 0
  fi
  local range_ipt="${start}:${end}"
  # E49: the agent keeps its own UDP ports (leg tunnels, legs, AWG) off this
  # redirect, and a flow the redirect already caught keeps it in conntrack for
  # as long as packets flow, which for a WireGuard tunnel is forever. The agent
  # drops those entries with `conntrack`, so the tool comes with the redirect.
  if ! command -v conntrack >/dev/null 2>&1; then
    DEBIAN_FRONTEND=noninteractive apt-get install -y conntrack >/dev/null 2>&1 \
      || warn "could not install conntrack; a flow caught by the redirect before the agent guards its port keeps it until it goes idle"
  fi
  # The rule of the range it had, taken down by the helper that knows it: once
  # the helper below is rewritten, its `down` names the NEW range, and the old
  # rule would stay in PREROUTING for good.
  if [[ -x "$HYHOP_BIN" ]]; then
    "$HYHOP_BIN" down || true
  fi
  cat >"$HYHOP_BIN" <<EOF
#!/usr/bin/env bash
# Iceslab Hysteria 2 port-hopping helper, run by iceslab-hyhop.service. Do not
# edit: rerun bootstrap-hysteria.sh with HYSTERIA_PORT_RANGE=START-END.
set -euo pipefail
RANGE_IPT='${range_ipt}'
LISTEN_PORT=${LISTEN_PORT}
case "\${1:-}" in
  up)
    iptables -t nat -C PREROUTING -p udp --dport "\$RANGE_IPT" -j REDIRECT --to-ports "\$LISTEN_PORT" 2>/dev/null \\
      || iptables -t nat -A PREROUTING -p udp --dport "\$RANGE_IPT" -j REDIRECT --to-ports "\$LISTEN_PORT"
    if command -v ip6tables >/dev/null 2>&1; then
      ip6tables -t nat -C PREROUTING -p udp --dport "\$RANGE_IPT" -j REDIRECT --to-ports "\$LISTEN_PORT" 2>/dev/null \\
        || ip6tables -t nat -A PREROUTING -p udp --dport "\$RANGE_IPT" -j REDIRECT --to-ports "\$LISTEN_PORT" \\
        || true
    fi
    ;;
  down)
    iptables -t nat -D PREROUTING -p udp --dport "\$RANGE_IPT" -j REDIRECT --to-ports "\$LISTEN_PORT" 2>/dev/null || true
    if command -v ip6tables >/dev/null 2>&1; then
      ip6tables -t nat -D PREROUTING -p udp --dport "\$RANGE_IPT" -j REDIRECT --to-ports "\$LISTEN_PORT" 2>/dev/null || true
    fi
    ;;
  *)
    echo "usage: \$0 up|down" >&2
    exit 64
    ;;
esac
EOF
  chmod 755 "$HYHOP_BIN"
  cat >"$HYHOP_UNIT" <<EOF
[Unit]
Description=Iceslab Hysteria 2 port-hopping (UDP ${PORT_RANGE} -> :${LISTEN_PORT})
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=${HYHOP_BIN} up
ExecStop=${HYHOP_BIN} down

[Install]
WantedBy=multi-user.target
EOF
  systemctl daemon-reload
  systemctl enable iceslab-hyhop.service >/dev/null 2>&1 || true
  # Restart, not start: an active oneshot is not run again by `start`.
  systemctl restart iceslab-hyhop.service || warn "iceslab-hyhop.service did not start; check: systemctl status iceslab-hyhop"
  log "port-hopping: udp ${PORT_RANGE} -> :${LISTEN_PORT}"
}

# Hysteria proxies a name the client asked for, and Go's resolver tries IPv6
# first: on a VPS with half-configured IPv6 every request dies at the v6 hop
# ("client connected but nothing loads"). Prefer IPv4 in gai.conf; IPv6 still
# works where it works. (Moved here with the redirect, E34.)
prefer_ipv4() {
  if ! grep -q '^precedence ::ffff:0:0/96  100' /etc/gai.conf 2>/dev/null; then
    echo 'precedence ::ffff:0:0/96  100' >>/etc/gai.conf
    log "gai.conf: IPv4 preferred for hysteria's outbound resolver"
  fi
}

finish() {
  write_unit
  port_hopping
  prefer_ipv4
  wire_env
  node_env_done hysteria
}

unwire_env() {
  node_env_unblock hysteria HYSTERIA_BINARY HYSTERIA_CONFIG HYSTERIA_AUTH_PORT HYSTERIA_SERVICE_UNIT \
    HYSTERIA_STATS_LISTEN HYSTERIA_STATS_SECRET HYSTERIA_AUTH_HOST HYSTERIA_HOSTNAME HYSTERIA_ACME_EMAIL
}

# --remove: the binary, hysteria.service, the config the agent rendered, the
# port-hopping redirect set up for hysteria, and upstream's units
# if an older install left them. Kept: anything else under /etc/hysteria, and
# hysteria's ACME storage wherever it put it, so a reinstall need not ask
# Let's Encrypt again.
remove_core() {
  local running=""
  systemctl is-active --quiet hysteria.service 2>/dev/null && running="hysteria.service is active"
  [[ -n "$running" ]] || running="$(node_env_pids hysteria)"
  node_env_refuse_if_running hysteria "$running"
  systemctl disable hysteria.service >/dev/null 2>&1 || true
  systemctl disable --now hysteria-server.service iceslab-hyhop.service >/dev/null 2>&1 || true
  rm -f "$HYSTERIA_UNIT" /etc/systemd/system/iceslab-hyhop.service /usr/local/bin/iceslab-hyhop
  rm -rf /etc/systemd/system/hysteria.service.d
  rm -f "$INSTALL_PATH" "$HYSTERIA_CONFIG_PATH" "$RECEIPT"
  systemctl daemon-reload >/dev/null 2>&1 || true
  unwire_env
  log "hysteria removed (the rest of $(dirname "$HYSTERIA_CONFIG_PATH") and its ACME storage kept)"
}

if [[ "$NODE_ENV_REMOVE" == 1 ]]; then
  remove_core
  node_env_done hysteria
  exit 0
fi

# ───── pinned version ─────
#
# The version a node gets is a decision, not whatever GitHub answered the
# minute somebody ran the installer. This script used to resolve `latest`, and
# was the ONLY engine installer here that did: sing-box and xray were pinned,
# hysteria moved under the fleet on its own. A fleet installed across two weeks
# ended up on two engines, and a config correct on one node could be refused
# on the next with nothing anywhere saying why.
#
# It matters more from phase 6 on: the agent renders the hysteria config that
# hands users to the chain (a socks5 outbound, and no acl), and that shape was
# MEASURED against the pinned release, not read from documentation. Moving the
# pin is a change in the version manifest (packages/shared/src/core-versions.ts)
# with the same measurement behind it; the block below is generated from it.
#
# `latest` is gone: the binary is now checked against a sha256, and a release
# resolved on the day has none to check against.
# >>> core-pins:hysteria >>>
# Generated from packages/shared/src/core-versions.ts, do not edit by hand:
# change the manifest, then run core-pins.test.ts with UPDATE_CORE_PINS=1.
HYSTERIA_PINNED_VERSION="2.12.3"
HYSTERIA_PINNED_TAG="app/v2.12.3"
declare -A HYSTERIA_PINNED_FILE=(
  [amd64]="hysteria-linux-amd64"
  [arm64]="hysteria-linux-arm64"
  [armv7]="hysteria-linux-arm"
)
declare -A HYSTERIA_PINNED_SHA256=(
  [amd64]="8c7a68a906998b747a0db87586e364f995fbfddb95693ae6e2fdb68a6e920d3e"
  [arm64]="c8dc653c3ba0a28d29a26b8fa52d2086f27c0927afddce95c09965e7174e78b0"
  [armv7]="cc4bc596c2db473dd7ec1bbcc3cd10e0cb60302759facd95e0be73bc8751e110"
)
# <<< core-pins:hysteria <<<

node_catalog_selection HYSTERIA "$RECEIPT"

if [[ -n "${HYSTERIA_VERSION:-}" && -z "${HYSTERIA_SHA256:-}" ]] || [[ -z "${HYSTERIA_VERSION:-}" && -n "${HYSTERIA_SHA256:-}" ]]; then
  fail "HYSTERIA_VERSION and HYSTERIA_SHA256 go together: a version without its checksum is not installed"
fi
HYSTERIA_VERSION="${HYSTERIA_VERSION:-$HYSTERIA_PINNED_VERSION}"
HYSTERIA_VERSION="${HYSTERIA_VERSION#v}"

# What a binary says it is. Read from its own `Version:` line rather than the
# first v-number in the output: `hysteria version` also prints the versions of
# its libraries (quic-go and friends), and the first match is not a promise
# about which one comes first.
#
# awk reads to the END instead of exiting on the match. Under `pipefail` an
# early exit can close the pipe while hysteria is still writing, the writer
# dies of SIGPIPE, and `set -e` then kills this script on a plain assignment.
version_of() {
  timeout -k 5s 15s "$1" version 2>/dev/null | awk '/^Version:/ && !v { v = $2 } END { print v }'
}

# ───── 1. Already on the wanted version? ─────
# `hysteria version` says "v2.12.3"; the manifest keeps the bare number.
ARCH=$(uname -m)
case "$ARCH" in
  x86_64)  HY_ARCH="amd64" ;;
  aarch64) HY_ARCH="arm64" ;;
  armv7l)  HY_ARCH="armv7" ;;
  *)       fail "Unsupported architecture: $ARCH" ;;
esac
log "Detected arch: $ARCH → $HY_ARCH"
WANT_SHA="${HYSTERIA_SHA256:-${HYSTERIA_PINNED_SHA256[$HY_ARCH]:-}}"
[[ -n "$WANT_SHA" ]] || fail "no pinned checksum for hysteria $HYSTERIA_VERSION on $HY_ARCH"
if [[ -x "$INSTALL_PATH" && "$(sha256sum <"$INSTALL_PATH" | awk '{print $1}')" == "$WANT_SHA" ]]; then
  if [[ -n "${HYSTERIA_CATALOG_URL:-}" ]]; then
    node_catalog_file check-elf "$INSTALL_PATH" || fail "installed hysteria is incompatible with this architecture"
  fi
  CURRENT=$(version_of "$INSTALL_PATH" || true)
  if [[ "${CURRENT#v}" == "$HYSTERIA_VERSION" ]]; then
    log "hysteria $CURRENT is already installed, which is the wanted version"
    node_env_own_by_root "$INSTALL_PATH"
    if [[ -n "${HYSTERIA_CATALOG_URL:-}" ]]; then
      printf 'catalog %s %s\n' "$HYSTERIA_VERSION" "$WANT_SHA" >"$RECEIPT"
      chmod 0644 "$RECEIPT"
    else
      rm -f -- "$RECEIPT"
    fi
    finish
    log "hysteria is ready at $INSTALL_PATH"
    exit 0
  fi
fi
# The file name is the manifest's: upstream calls its armv7 build
# hysteria-linux-arm, and this script used to ask for hysteria-linux-armv7,
# which does not exist, so every armv7 install died on a 404.
ASSET="${HYSTERIA_PINNED_FILE[$HY_ARCH]:-}"
[[ -n "$ASSET" ]] || fail "upstream ships no hysteria for $HY_ARCH"

# ───── 3. Download and check the wanted release ─────
# Releases are tagged `app/vX.Y.Z` upstream, hence the escaped slash.
TAG="${HYSTERIA_PINNED_TAG//"$HYSTERIA_PINNED_VERSION"/$HYSTERIA_VERSION}"
DOWNLOAD_URL="https://github.com/apernet/hysteria/releases/download/${TAG//\//%2F}/${ASSET}"
log "Downloading hysteria $HYSTERIA_VERSION"
stage=$(mktemp -d -- "$(dirname -- "$INSTALL_PATH")/.iceslab-hysteria.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
TMP="$stage/hysteria"
if [[ -n "${HYSTERIA_CATALOG_URL:-}" ]]; then
  node_catalog_file fetch hysteria "$HYSTERIA_CATALOG_URL" "$WANT_SHA" "$stage" || fail "could not verify the selected Hysteria release"
else
  curl -q --proto '=https' --proto-redir '=https' -fsSL "$DOWNLOAD_URL" -o "$TMP" || fail "hysteria download failed"
fi
GOT_SHA=$(sha256sum <"$TMP" | awk '{print $1}')
[[ "$GOT_SHA" == "$WANT_SHA" ]] || fail "checksum mismatch for $ASSET"
log "Checksum OK ($GOT_SHA)"
chmod 0755 "$TMP"

# ───── 4. Smoke-test ─────
# The binary has to say it is the version we asked for, or it does not get
# installed.
VERSION=$(version_of "$TMP" || true)
[[ "${VERSION#v}" == "$HYSTERIA_VERSION" ]] \
  || { rm -f "$TMP"; fail "downloaded binary reports '${VERSION:-nothing}', expected $HYSTERIA_VERSION"; }
log "Downloaded hysteria $VERSION, OK"

# ───── 5. Install ─────
if systemctl is-active --quiet hysteria.service && [[ -f "$INSTALL_PATH" ]]; then
  ln -L -- "$INSTALL_PATH" "$stage/previous"
fi
mv -fT -- "$TMP" "$INSTALL_PATH"
if [[ -f "$stage/previous" ]] && ! systemctl restart hysteria.service; then
  mv -fT -- "$stage/previous" "$INSTALL_PATH"
  systemctl restart hysteria.service || fail "restored previous Hysteria; its service still needs attention"
  fail "Hysteria could not restart with the selected release"
fi
if [[ -n "${HYSTERIA_CATALOG_URL:-}" ]]; then
  printf 'catalog %s %s\n' "$HYSTERIA_VERSION" "$WANT_SHA" >"$stage/receipt"
  install -o root -g root -m 0644 "$stage/receipt" "$RECEIPT"
else
  rm -f -- "$RECEIPT"
fi
log "Installed to $INSTALL_PATH"

# ───── 6. Unit and agent env ─────
finish
log "Hysteria 2 $VERSION is ready at $INSTALL_PATH"
