#!/usr/bin/env bash
# bootstrap-singbox.sh
#
# Installs the sing-box engine and a self-signed TLS certificate for the TUIC
# inbound. Wired into install-iceslab-node.sh when --protocol tuic (singbox-S1).
#
#   - downloads our sing-box build for the host arch (A-212: upstream source
#     with v2ray_api, released in icecompany-tech/core-builds) into
#     /usr/local/bin/sing-box
#   - generates a self-signed cert+key at /etc/sing-box/{cert.pem,key.pem}.
#     TUIC mandates TLS; for the alpha the client connects with allow_insecure
#     plus a matching SNI. A real Let's Encrypt cert on the node domain is a
#     later slice (shared with the hysteria/naive ACME work).
#   - writes the sing-box block of the agent's env (lib/node-env.sh): the agent
#     registers its sing-box adapters, and runs a cascade chain, only when
#     SINGBOX_BINARY is set. E20: this used to be printed, not written.
#
# Flags:
#   --restart-agent  restart iceslab-node at the end
#   --remove         take sing-box off the node instead (refused while it runs)
#
# Env overrides:
#   SINGBOX_VERSION  release to install instead of the pin, e.g. 1.13.14, and
#   SINGBOX_SHA256   sha256 of its sing-box-<version>-iceslab-linux-<arch>.tar.gz: both
#                    or neither, a version nobody checked has no checksum
#   SINGBOX_CATALOG_URL  GitHub release URL of the selected archive (requires the version and digest)
#   SINGBOX_DEST     binary path     (default /usr/local/bin/sing-box)
#   SINGBOX_DIR      cert directory  (default /etc/sing-box)
#   SINGBOX_SNI      cert CN / SNI   (default www.bing.com)
set -euo pipefail

SINGBOX_DEST="${SINGBOX_DEST:-/usr/local/bin/sing-box}"
SINGBOX_DIR="${SINGBOX_DIR:-/etc/sing-box}"
SINGBOX_SNI="${SINGBOX_SNI:-www.bing.com}"
RECEIPT="${SINGBOX_DEST}.iceslab-sha256"
# ───── pinned version ─────
#
# The version a node gets is a decision, not whatever GitHub answered the
# minute somebody ran the installer. Every config this panel renders is
# rendered FOR a version: a fleet installed across two weeks used to end up on
# two different engines, and the same rendered config was then correct on one
# node and wrong on the next, with nothing anywhere saying so.
#
# Why this release is the pin is written beside it in the version manifest
# (packages/shared/src/core-versions.ts); the block below is generated from it.
# Moving it is a change there, with a test run behind it.
#
# `latest` is gone: the tarball is now checked against a sha256, and a release
# resolved on the day has none to check against.
# >>> core-pins:singbox >>>
# Generated from packages/shared/src/core-versions.ts, do not edit by hand:
# change the manifest, then run core-pins.test.ts with UPDATE_CORE_PINS=1.
SINGBOX_PINNED_VERSION="1.13.14"
SINGBOX_PINNED_TAG="core-singbox-v1.13.14"
SINGBOX_PINNED_REPO="icecompany-tech/core-builds"
declare -A SINGBOX_PINNED_FILE=(
  [amd64]="sing-box-1.13.14-iceslab-linux-amd64.tar.gz"
  [arm64]="sing-box-1.13.14-iceslab-linux-arm64.tar.gz"
  [armv7]="sing-box-1.13.14-iceslab-linux-armv7.tar.gz"
)
declare -A SINGBOX_PINNED_SHA256=(
  [amd64]="8c982dfa05d5d2bf508a3e282fa3cceb22b0d6e7993b845f4e82df32660ae19e"
  [arm64]="fe2d649ed6e8f6caad76fbfb88dad6c776a4ada0a50f24d72fc2c849dd56585d"
  [armv7]="8df14db0c67735b76e49da9e614d4973e9ea9a4eeb3610de38e05ab8e01c3d11"
)
# <<< core-pins:singbox <<<

log()  { printf '[bootstrap-singbox] %s\n' "$*"; }
fail() { printf '[bootstrap-singbox] ERROR: %s\n' "$*" >&2; exit 1; }

# shellcheck source=lib/node-env.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib/node-env.sh"
node_env_flags "$@" || fail "usage: $0 [--restart-agent] [--remove]"
[[ $EUID -eq 0 ]] || fail "Must be run as root (sudo bash $0)"
exec 9>/run/lock/iceslab-bootstrap-singbox.lock
flock -x 9

wire_env() {
  node_env_block singbox \
    "SINGBOX_BINARY=$SINGBOX_DEST" \
    "SINGBOX_CERT=$SINGBOX_DIR/cert.pem" \
    "SINGBOX_KEY=$SINGBOX_DIR/key.pem"
}

unwire_env() {
  node_env_unblock singbox SINGBOX_BINARY SINGBOX_CERT SINGBOX_KEY SINGBOX_STATS_BIN
}

# The agent's unit runs under ProtectSystem=strict and writes only where
# ReadWritePaths says. /etc/sing-box, where every sing-box adapter writes its
# config, was missing from that list until ba82fd8, and a node installed before
# it never gets the new unit (reinstalling wipes the mTLS keys). So the
# bootstrap that puts sing-box on a node adds the directory itself, as a
# drop-in, when the unit lacks it. Picked up at the agent's next restart.
agent_may_write_configs() {
  local dropin=/etc/systemd/system/iceslab-node.service.d/sing-box.conf unit
  unit="$(systemctl cat iceslab-node.service 2>/dev/null)" || return 0
  # A here-string, not a pipe: under pipefail grep -q leaving early can kill
  # systemctl with SIGPIPE and read a unit that has the path as one that has not
  # (E33, the same race in bootstrap-naive.sh).
  if grep -Eq '^ReadWritePaths=.*-?/etc/sing-box( |$)' <<<"$unit"; then
    return 0
  fi
  mkdir -p "$(dirname "$dropin")"
  printf '[Service]\nReadWritePaths=-%s\n' "$SINGBOX_DIR" >"$dropin"
  systemctl daemon-reload
  log "the agent's unit could not write $SINGBOX_DIR: added $dropin"
}

# --remove: the binary and the configs the agent rendered for its sing-box
# adapters. Kept: the self-signed cert and key, so a reinstall serves the same
# certificate its TUIC/AnyTLS clients already accept; the chain's own config,
# which lives with the agent (/etc/iceslab-node/chain).
remove_core() {
  node_env_refuse_if_running sing-box "$(node_env_pids sing-box)"
  rm -f "$SINGBOX_DEST" "$RECEIPT"
  rm -f "$SINGBOX_DIR"/config.json "$SINGBOX_DIR"/anytls.json "$SINGBOX_DIR"/shadowtls.json \
    "$SINGBOX_DIR"/xray.json "$SINGBOX_DIR"/hy2.json "$SINGBOX_DIR"/ss.json
  unwire_env
  log "sing-box removed (kept $SINGBOX_DIR/cert.pem and key.pem)"
}

if [[ "$NODE_ENV_REMOVE" == 1 ]]; then
  remove_core
  node_env_done singbox
  exit 0
fi

node_catalog_selection SINGBOX "$RECEIPT"

if [[ -n "${SINGBOX_VERSION:-}" && -z "${SINGBOX_SHA256:-}" ]] || [[ -z "${SINGBOX_VERSION:-}" && -n "${SINGBOX_SHA256:-}" ]]; then
  fail "SINGBOX_VERSION and SINGBOX_SHA256 go together: a version without its checksum is not installed"
fi
SINGBOX_VERSION="${SINGBOX_VERSION:-$SINGBOX_PINNED_VERSION}"
SINGBOX_VERSION="${SINGBOX_VERSION#v}"

command -v curl    >/dev/null 2>&1 || fail "curl is required"
command -v openssl >/dev/null 2>&1 || fail "openssl is required"
command -v tar     >/dev/null 2>&1 || fail "tar is required"
command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required"

# ───── host arch ─────
case "$(uname -m)" in
  x86_64|amd64)  ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  armv7l)        ARCH=armv7 ;;
  *) fail "unsupported arch: $(uname -m)" ;;
esac

WANT_SHA="${SINGBOX_SHA256:-${SINGBOX_PINNED_SHA256[$ARCH]:-}}"
[[ -n "$WANT_SHA" ]] || fail "no pinned checksum for sing-box $SINGBOX_VERSION on $ARCH"
# The pinned file for this arch, with the version swapped in for an override.
TARBALL="${SINGBOX_PINNED_FILE[$ARCH]:-}"
[[ -n "$TARBALL" ]] || fail "upstream ships no sing-box for $ARCH"
TARBALL="${TARBALL//"$SINGBOX_PINNED_VERSION"/$SINGBOX_VERSION}"
TAG="${SINGBOX_PINNED_TAG//"$SINGBOX_PINNED_VERSION"/$SINGBOX_VERSION}"
log "installing sing-box ${SINGBOX_VERSION} (${ARCH})"

# The archive digest identifies a build even when two binaries report the
# same version. Stage everything beside the destination for an atomic rename.
[[ "$SINGBOX_VERSION" =~ ^[0-9][0-9A-Za-z.+-]{0,63}$ && "$WANT_SHA" =~ ^[0-9a-f]{64}$ ]] || fail "invalid version or SHA-256"
origin=release
URL="https://github.com/${SINGBOX_PINNED_REPO}/releases/download/${TAG}/${TARBALL}"
if [[ -n "${SINGBOX_CATALOG_URL:-}" ]]; then
  origin=catalog
fi
TMP=$(mktemp -d -- "$(dirname -- "$SINGBOX_DEST")/.iceslab-singbox.XXXXXXXX")
trap 'rm -rf -- "$TMP"' EXIT

# The chain and six adapters can share this binary. Ask the staged version
# about each existing config before replacing the executable used on restart.
check_config() {
  local config
  config="$(node_env_keep "$1" "$2")"
  if [[ -e "$config" ]]; then
    timeout -k 5s 30s "$TMP/sing-box" check -c "$config" >/dev/null 2>&1 ||
      fail "the selected sing-box rejected the saved $1 configuration"
  fi
}

binary_sha() { sha256sum <"$1" | awk '{print $1}'; }

if [[ -x "$SINGBOX_DEST" && -f "$RECEIPT" && "$(<"$RECEIPT")" == "$origin $SINGBOX_VERSION $WANT_SHA $(binary_sha "$SINGBOX_DEST")" ]]; then
  if [[ -n "${SINGBOX_CATALOG_URL:-}" ]]; then
    node_catalog_file check-elf "$SINGBOX_DEST" || fail "installed singbox is incompatible with this architecture"
  fi
  node_env_own_by_root "$SINGBOX_DEST"
  log "verified sing-box $SINGBOX_VERSION already installed"
else
  log "downloading $TARBALL"
  BIN="$TMP/member"
  if [[ "$origin" == catalog ]]; then
    node_catalog_file fetch singbox "$SINGBOX_CATALOG_URL" "$WANT_SHA" "$TMP" || fail "could not verify the selected sing-box release"
  else
    curl -q --proto '=https' --proto-redir '=https' -fsSL "$URL" -o "$TMP/archive.tar.gz" || fail "download failed: $TARBALL"
    [[ "$(binary_sha "$TMP/archive.tar.gz")" == "$WANT_SHA" ]] || fail "checksum mismatch for $TARBALL"

    # Read the one sing-box member to stdout. No archive path is extracted onto
    # the host. Both the release's top-level directory and flat custom packs work.
    member=$(tar --list --gzip --quoting-style=escape --file="$TMP/archive.tar.gz" | awk '
      { path=$0; sub(/^\.\//, "", path); n=split(path, parts, "/")
        if ((n==1 || (n==2 && parts[1]!="" && parts[1]!="." && parts[1]!="..")) && parts[n]=="sing-box") { count++; name=$0 } }
      END { if (count!=1) exit 1; print name }') || fail "archive must contain one sing-box executable"
    (ulimit -f 262144; tar -xzOf "$TMP/archive.tar.gz" -- "$member" >"$BIN") || fail "could not read the sing-box executable"
    header=$(od -An -tx1 -N6 "$BIN" | tr -d ' \n')
    machine=$(od -An -tx1 -j18 -N2 "$BIN" | tr -d ' \n')
    case "$ARCH:$header:$machine" in
      amd64:7f454c460201:3e00|arm64:7f454c460201:b700|armv7:7f454c460101:2800) ;;
      *) fail "archive does not contain a Linux executable for $ARCH" ;;
    esac
  fi
  install -m 0755 -o root -g root "$BIN" "$TMP/sing-box"
  version_info=$(timeout -k 5s 15s "$TMP/sing-box" version 2>/dev/null) || fail "could not read the selected sing-box version"
  [[ "$(awk '$1=="sing-box" && $2=="version" { print $3 }' <<<"$version_info")" == "$SINGBOX_VERSION" ]] ||
    fail "archive does not report sing-box $SINGBOX_VERSION"
  awk -F '[,[:space:]]+' '/^Tags:/ { for (i=2; i<=NF; i++) if ($i=="with_v2ray_api") found=1 } END { exit !found }' <<<"$version_info" ||
    fail "this build lacks with_v2ray_api, required for traffic counters"
  check_config SINGBOX_CONFIG /etc/sing-box/config.json
  check_config SINGBOX_ANYTLS_CONFIG /etc/sing-box/anytls.json
  check_config SINGBOX_XRAY_CONFIG /etc/sing-box/xray.json
  check_config SINGBOX_HY2_CONFIG /etc/sing-box/hy2.json
  check_config SINGBOX_SS_CONFIG /etc/sing-box/ss.json
  check_config SINGBOX_SHADOWTLS_CONFIG /etc/sing-box/shadowtls.json
  check_config CHAIN_CONFIG /etc/iceslab-node/chain/config.json
  printf '%s %s %s %s\n' "$origin" "$SINGBOX_VERSION" "$WANT_SHA" "$(binary_sha "$TMP/sing-box")" >"$TMP/receipt"
  chmod 0644 "$TMP/receipt"
fi

# ───── self-signed TLS cert (TUIC requires TLS) ─────
mkdir -p "$SINGBOX_DIR"
if [[ -f "$SINGBOX_DIR/cert.pem" && -f "$SINGBOX_DIR/key.pem" ]]; then
  log "TLS cert already present, keeping it"
else
  log "generating self-signed cert CN=${SINGBOX_SNI} (10y, EC P-256)"
  openssl ecparam -genkey -name prime256v1 -out "$SINGBOX_DIR/key.pem"
  openssl req -new -x509 -days 3650 -key "$SINGBOX_DIR/key.pem" \
    -out "$SINGBOX_DIR/cert.pem" -subj "/CN=${SINGBOX_SNI}" \
    -addext "subjectAltName=DNS:${SINGBOX_SNI}"
  chmod 600 "$SINGBOX_DIR/key.pem"
  chmod 644 "$SINGBOX_DIR/cert.pem"
fi

agent_may_write_configs
wire_env
if [[ -f "$TMP/sing-box" ]]; then
  if [[ $NODE_ENV_RESTART_AGENT == 1 && -f "$SINGBOX_DEST" ]]; then
    ln -L -- "$SINGBOX_DEST" "$TMP/previous"
  fi
  mv -fT -- "$TMP/sing-box" "$SINGBOX_DEST"
fi
if ! node_env_done singbox; then
  if [[ -f "$TMP/previous" ]]; then
    mv -fT -- "$TMP/previous" "$SINGBOX_DEST"
    systemctl restart iceslab-node || fail "restored the previous binary; the node service still needs attention"
  fi
  fail "could not restart the node service with the selected sing-box"
fi
if [[ -f "$TMP/receipt" ]]; then mv -fT -- "$TMP/receipt" "$RECEIPT"; fi
log "sing-box $SINGBOX_VERSION ready at $SINGBOX_DEST"
