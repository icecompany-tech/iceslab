#!/usr/bin/env bash
# Install the mtg (9seconds/mtg) MTProto-proxy binary on a fresh Ubuntu/Debian VPS.
#
# The node-agent (iceslab-node) spawns mtg as a child process when MTG_BINARY
# is set, so there is no unit to write. This script places the binary at
# /usr/local/bin/mtg, verifies it, and writes the mtg block of the agent's env
# (lib/node-env.sh), which used to be printed for the operator to copy (E20).
#
# Idempotent, safe to rerun: a node already on the pinned version is left alone,
# a node on any other version is moved onto it; the env block is written either
# way.
#
# Flags:
#   --restart-agent  restart iceslab-node at the end
#   --remove         take mtg off the node instead (refused while it runs)
#
# Env overrides (both or neither: a version nobody checked has no checksum):
#   MTG_VERSION   release to install instead of the pin, e.g. 2.2.8
#   MTG_SHA256    sha256 of the selected tar.gz for this machine
#   MTG_CATALOG_URL  GitHub release asset for a catalogue assignment
set -euo pipefail

log()  { printf '\033[1;34m[bootstrap]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m[fail]\033[0m %s\n' "$*" >&2; exit 1; }

# shellcheck source=lib/node-env.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib/node-env.sh"
node_env_flags "$@" || fail "usage: $0 [--restart-agent]"

[[ $EUID -eq 0 ]] || fail "Must be run as root (sudo bash $0)"

INSTALL_PATH=/usr/local/bin/mtg
RECEIPT="${INSTALL_PATH}.iceslab-sha256"
exec 9>/run/lock/iceslab-bootstrap-mtg.lock
flock -x 9

# Port, stats port and the Fake-TLS domain have defaults in the agent and come
# from the panel's push; only what registers the adapter is written here.
wire_env() {
  node_env_block mtproto \
    "MTG_BINARY=$INSTALL_PATH" \
    "MTG_CONFIG=$(node_env_keep MTG_CONFIG /etc/mtg/config.toml)"
}

unwire_env() {
  node_env_unblock mtproto MTG_BINARY MTG_CONFIG MTG_PORT MTG_STATS_PORT MTG_DOMAIN
}

# --remove: the binary and the config the agent rendered. Kept: /etc/mtg
# itself, which the agent's unit lists as writable.
remove_core() {
  local config
  config="$(node_env_keep MTG_CONFIG /etc/mtg/config.toml)"
  node_env_refuse_if_running mtg "$(node_env_pids mtg)"
  rm -f "$INSTALL_PATH" "$config" "$RECEIPT"
  unwire_env
  log "mtg removed"
}

if [[ "$NODE_ENV_REMOVE" == 1 ]]; then
  remove_core
  node_env_done mtproto
  exit 0
fi

# ───── pinned version ─────
#
# This script used to install whatever GitHub called `latest` the minute it ran,
# and to skip any node that already had some mtg, so a fleet held as many mtg
# releases as it had install dates and nothing said which. The version is now a
# decision in the repository, and the tarball is checked against the sha256 the
# release published. The pin, the file per arch and its sha256 come from the
# version manifest (packages/shared/src/core-versions.ts), in the block below.
# >>> core-pins:mtg >>>
# Generated from packages/shared/src/core-versions.ts, do not edit by hand:
# change the manifest, then run core-pins.test.ts with UPDATE_CORE_PINS=1.
MTG_PINNED_VERSION="2.2.8"
MTG_PINNED_TAG="v2.2.8"
declare -A MTG_PINNED_FILE=(
  [amd64]="mtg-2.2.8-linux-amd64.tar.gz"
  [arm64]="mtg-2.2.8-linux-arm64.tar.gz"
  [armv7]="mtg-2.2.8-linux-armv7.tar.gz"
)
declare -A MTG_PINNED_SHA256=(
  [amd64]="7ef19d079d85f4e00d4f8334ec1f3f3c8718e3d0ed1f3109ea9a8673138a2102"
  [arm64]="562a94dd4cafcb8f179b76cfeafb76da12747c8e230bc76235bf8746cc189644"
  [armv7]="494ee3794ed00201e5333b478236ce2f434b33f2d3445f227debe9fc386bbef0"
)
# <<< core-pins:mtg <<<

node_catalog_selection MTG "$RECEIPT"

if [[ -n "${MTG_VERSION:-}" && -z "${MTG_SHA256:-}" ]] || [[ -z "${MTG_VERSION:-}" && -n "${MTG_SHA256:-}" ]]; then
  fail "MTG_VERSION and MTG_SHA256 go together: a version without its checksum is not installed"
fi
MTG_VERSION="${MTG_VERSION:-$MTG_PINNED_VERSION}"
MTG_VERSION="${MTG_VERSION#v}"

# What a binary says it is: `mtg --version` starts with the bare version,
# "2.2.8 (go1.26.1: ...)". awk reads to the end so pipefail cannot kill the
# script on an early SIGPIPE.
version_of() {
  timeout -k 5s 15s "$1" --version 2>/dev/null | awk 'NR == 1 { v = $1 } END { print v }'
}

# ───── 1. Already on the wanted version? ─────
ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64)  MTG_ARCH="amd64" ;;
  aarch64|arm64) MTG_ARCH="arm64" ;;
  armv7l)  MTG_ARCH="armv7" ;;
  *)       fail "Unsupported architecture: $ARCH" ;;
esac
log "Detected arch: $ARCH → $MTG_ARCH"
WANT_SHA="${MTG_SHA256:-${MTG_PINNED_SHA256[$MTG_ARCH]:-}}"
[[ -n "$WANT_SHA" ]] || fail "no pinned checksum for mtg $MTG_VERSION on $MTG_ARCH"
[[ "$MTG_VERSION" =~ ^[0-9][0-9A-Za-z.+-]{0,63}$ && "$WANT_SHA" =~ ^[a-f0-9]{64}$ ]] || fail "invalid mtg version or SHA-256"
origin=release
if [[ -n "${MTG_CATALOG_URL:-}" ]]; then
  node_catalog_file supports-mtg-release || fail "use a current node checkout for MTProto catalogue releases"
  origin=catalog
fi

# mtg is a child of iceslab-node. An unprovisioned adapter can be healthy
# without a child. A proxy that served before an explicit restart must return.
agent_pid() {
  local pid
  pid=$(systemctl show iceslab-node.service --property=MainPID --value 2>/dev/null) || return 1
  [[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
  printf '%s\n' "$pid"
}
agent_uses_build() {
  local need_child="$1" pid children child
  pid=$(agent_pid) || return 1
  grep -Fxz -- "MTG_BINARY=$INSTALL_PATH" "/proc/$pid/environ" >/dev/null 2>&1 || return 1
  grep -Fxz -- "MTG_CONFIG=$config" "/proc/$pid/environ" >/dev/null 2>&1 || return 1
  children=$(pgrep -P "$pid" -x mtg) || children=""
  if [[ "$need_child" == 1 && -z "$children" ]]; then return 1; fi
  for child in $children; do
    [[ "/proc/$child/exe" -ef "$INSTALL_PATH" ]] || return 1
  done
  return 0
}
wait_for_proxy() {
  local i
  for ((i=0; i<20; i++)); do
    if agent_uses_build 1; then return 0; fi
    sleep 1
  done
  return 1
}

previous_binary_env=$(node_env_value MTG_BINARY)
previous_config_env=$(node_env_value MTG_CONFIG)
config="${previous_config_env:-/etc/mtg/config.toml}"
binary_sha() { sha256sum <"$1" | awk '{print $1}'; }

stage=$(mktemp -d -- "$(dirname -- "$INSTALL_PATH")/.iceslab-mtg.XXXXXXXX")
trap 'rm -rf -- "$stage"' EXIT
write_receipt() {
  printf '%s %s %s %s %s\n' "$origin" "$MTG_VERSION" "$MTG_ARCH" "$WANT_SHA" "$1" >"$stage/receipt"
  chmod 0644 "$stage/receipt"
  mv -fT -- "$stage/receipt" "$RECEIPT"
}

# A previous invocation may have staged a build without activating it. Keep the
# executable actually serving this node before restarting the agent in that case.
had_proxy=0
had_agent=0
prepare_restart() {
  [[ $NODE_ENV_RESTART_AGENT == 1 ]] || return 0
  local pid child proc_path children
  pid=$(agent_pid) || pid=""
  if [[ -n "$pid" ]]; then
    had_agent=1
    children=$(pgrep -P "$pid" -x mtg) || children=""
    for child in $children; do
      proc_path=$(readlink -- "/proc/$child/exe") || continue
      had_proxy=1
      if [[ "$proc_path" == "$INSTALL_PATH (deleted)" && ! "/proc/$child/exe" -ef "$INSTALL_PATH" ]]; then
        install -m 0755 -o root -g root "/proc/$child/exe" "$stage/previous"
        return
      fi
    done
  fi
  if [[ -e "$INSTALL_PATH" || -L "$INSTALL_PATH" ]]; then ln -P -- "$INSTALL_PATH" "$stage/previous"; fi
}

restore_env() {
  node_env_unblock mtproto MTG_BINARY MTG_CONFIG
  local -a old_env=()
  if [[ -n "$previous_binary_env" ]]; then old_env+=("MTG_BINARY=$previous_binary_env"); fi
  if [[ -n "$previous_config_env" ]]; then old_env+=("MTG_CONFIG=$previous_config_env"); fi
  if (( ${#old_env[@]} )); then node_env_block mtproto "${old_env[@]}"; fi
}

activate() {
  if [[ $NODE_ENV_RESTART_AGENT != 1 ]]; then
    node_env_done mtproto
    return
  fi
  if node_env_done mtproto && { [[ $had_proxy == 0 ]] || wait_for_proxy; }; then return 0; fi
  if [[ -e "$stage/previous" || -L "$stage/previous" ]]; then
    if [[ ! "$stage/previous" -ef "$INSTALL_PATH" ]]; then
      mv -fT -- "$stage/previous" "$INSTALL_PATH"
    fi
  else
    rm -f -- "$INSTALL_PATH"
  fi
  restore_env
  if [[ $had_agent == 1 ]]; then
    systemctl restart iceslab-node || fail "restored the previous mtg installation; the node service still needs attention"
    if [[ $had_proxy == 1 && "$previous_binary_env" == "$INSTALL_PATH" && -n "$previous_config_env" ]] && ! wait_for_proxy; then
      fail "restored the previous mtg installation; its process did not return"
    fi
  fi
  fail "could not activate the selected mtg; restored the previous installation"
}

if [[ -x "$INSTALL_PATH" && -f "$RECEIPT" ]] &&
   read -r saved_origin saved_version saved_arch saved_archive saved_binary extra <"$RECEIPT" &&
   [[ "$saved_origin" =~ ^(release|catalog)$ && -z "$extra" &&
      "$saved_version $saved_arch $saved_archive" == "$MTG_VERSION $MTG_ARCH $WANT_SHA" &&
      "$saved_binary" == "$(binary_sha "$INSTALL_PATH")" ]]; then
  if [[ "$origin" == catalog ]]; then
    node_catalog_file check-elf "$INSTALL_PATH" || fail "installed mtg is incompatible with this node"
  fi
  CURRENT=$(version_of "$INSTALL_PATH") || fail "cannot read installed mtg version"
  [[ "$CURRENT" == "$MTG_VERSION" ]] || fail "installed mtg does not report the assigned version"
  log "mtg $CURRENT is already installed, which is the wanted version"
  node_env_own_by_root "$INSTALL_PATH"
  if [[ "$NODE_ENV_RESTART_AGENT" == 1 ]] && agent_uses_build 0; then
    wire_env
    log "the running node agent already uses this mtg build"
  else
    prepare_restart
    wire_env
    activate
  fi
  if [[ "$saved_origin" != "$origin" ]]; then write_receipt "$saved_binary"; fi
  exit 0
fi

TARBALL="${MTG_PINNED_FILE[$MTG_ARCH]:-}"
[[ -n "$TARBALL" ]] || fail "upstream ships no mtg for $MTG_ARCH"
TARBALL="${TARBALL//"$MTG_PINNED_VERSION"/$MTG_VERSION}"
tag="${MTG_PINNED_TAG//"$MTG_PINNED_VERSION"/$MTG_VERSION}"
url="${MTG_CATALOG_URL:-https://github.com/9seconds/mtg/releases/download/$tag/$TARBALL}"
BIN="$stage/member"
if [[ "$origin" == catalog ]] || { [[ -x /usr/local/bin/iceslab-node ]] && node_catalog_file supports-mtg-release >/dev/null 2>&1; }; then
  node_catalog_file fetch mtg "$url" "$WANT_SHA" "$stage" || fail "could not verify the selected mtg release"
else
  # The pinned bootstrap can also run by itself, before an agent is installed.
  # Only stream the one regular binary; never unpack archive paths on the host.
  archive="$stage/archive.tar.gz"
  curl -q --proto '=https' --proto-redir '=https' -fsSL "$url" -o "$archive" || fail "download failed: $TARBALL"
  [[ "$(binary_sha "$archive")" == "$WANT_SHA" ]] || fail "checksum mismatch for $TARBALL"
  member=$(tar --list --gzip --quoting-style=escape --file="$archive" | awk '
    { parts=split($0, path, "/"); if(path[parts]=="mtg") { count++; member=$0 } }
    END { if(count!=1) exit 1; print member }') || fail "archive must contain one mtg executable"
  (ulimit -f 262144; tar -xzOf "$archive" -- "$member" >"$BIN") || fail "could not read the packaged mtg"
  header=$(od -An -tx1 -N6 "$BIN" | tr -d ' \n')
  machine=$(od -An -tx1 -j18 -N2 "$BIN" | tr -d ' \n')
  case "$MTG_ARCH:$header:$machine" in
    amd64:7f454c460201:3e00|arm64:7f454c460201:b700|armv7:7f454c460101:2800) ;;
    *) fail "mtg is incompatible with Linux/$MTG_ARCH" ;;
  esac
fi

install -m 0755 -o root -g root "$BIN" "$stage/mtg"
[[ "$(version_of "$stage/mtg")" == "$MTG_VERSION" ]] || fail "the archive does not report mtg $MTG_VERSION"
new_sha=$(binary_sha "$stage/mtg")
prepare_restart
mkdir -p /etc/mtg
chmod 0700 /etc/mtg
wire_env
if ! mv -fT -- "$stage/mtg" "$INSTALL_PATH"; then
  restore_env
  fail "could not replace the mtg executable"
fi
activate
write_receipt "$new_sha"
log "mtg $MTG_VERSION ready at $INSTALL_PATH"
