#!/usr/bin/env bash
# Install the Mieru server (`mita`) on a fresh Ubuntu/Debian VPS.
#
# The node-agent (iceslab-node) invokes `mita apply config <path>` and
# `mita reload` to manage user lists, which talk to a RUNNING mita: the
# package ships mita.service, and this script makes sure it is enabled and
# running rather than trusting the package's postinst. Then it writes the mita
# block of the agent's env (lib/node-env.sh), which used to be printed for the
# operator to copy (E20).
#
# Idempotent, safe to rerun: a node already on the pinned version is left alone,
# a node on any other version is moved onto it; the unit and the env block are
# seen to either way.
#
# Flags:
#   --restart-agent  restart iceslab-node at the end
#   --remove         take mita off the node instead (refused while it serves)
#
# Env overrides (both or neither: a version nobody checked has no checksum):
#   MIERU_VERSION   release to install instead of the pin, e.g. 3.37.0
#   MIERU_SHA256    sha256 of the selected Debian package for this machine
#   MIERU_CATALOG_URL  GitHub release asset URL for a catalogue assignment
set -euo pipefail

log()  { printf '\033[1;34m[bootstrap]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m[fail]\033[0m %s\n' "$*" >&2; exit 1; }

# shellcheck source=lib/node-env.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib/node-env.sh"
node_env_flags "$@" || fail "usage: $0 [--restart-agent]"

[[ $EUID -eq 0 ]] || fail "Must be run as root (sudo bash $0)"

INSTALL_DIR=/usr/local/bin
RECEIPT=/usr/local/share/iceslab-node/mita.install-sha256
exec 9>/run/lock/iceslab-bootstrap-mieru.lock
flock -x 9

# Where the package put mita, which is not a promise this script makes.
wire_env() {
  node_env_block mieru \
    "MITA_BINARY=${PACKAGE_BINARY:-$(command -v mita 2>/dev/null || echo "$INSTALL_DIR/mita")}" \
    "MITA_CONFIG=$(node_env_keep MITA_CONFIG /etc/mita/server.json)"
}

# mita.service comes with the package. Without a running mita every
# `mita apply config` the agent makes fails.
running_package_binary() {
  local pid
  pid=$(systemctl show mita.service --property=MainPID --value) || return 1
  [[ "$pid" =~ ^[1-9][0-9]*$ && "/proc/$pid/exe" -ef "$PACKAGE_BINARY" ]]
}

mita_unit() {
  local i
  systemctl cat mita.service >/dev/null || fail "the installed mita package has no mita.service"
  if systemctl is-active --quiet mita.service && ! running_package_binary; then
    # dpkg can replace a running executable without restarting its old process.
    systemctl restart mita.service || fail "could not restart mita.service with the selected package"
  fi
  if ! systemctl is-enabled --quiet mita.service || ! systemctl is-active --quiet mita.service; then
    systemctl enable --now mita.service >/dev/null || fail "could not start mita.service"
  fi
  for ((i=0; i<10; i++)); do
    if running_package_binary; then return 0; fi
    sleep 1
  done
  fail "mita.service is not running the executable from the verified package"
}

finish() {
  mkdir -p /etc/mita
  chmod 0700 /etc/mita
  mita_unit
  local says
  says=$(binary_version)
  if [[ -n "$says" && "$says" != "$MIERU_VERSION" ]]; then
    fail "the installed mita reports a different version from $MIERU_VERSION"
  fi
  wire_env
  node_env_done mieru
}

unwire_env() {
  node_env_unblock mieru MITA_BINARY MITA_CONFIG MITA_PORT MITA_MTU MITA_LOG_LEVEL
}

# --remove: the mita package with its unit and its own stored config (purged),
# and the config the agent rendered. Kept: /etc/mita itself.
#
# mita.service runs whether or not the agent gave it anything, and the agent
# writes its config on every start, so neither says "serving". What does: the
# service active AND the agent's last push (the store it replays at boot)
# naming a mieru inbound.
remove_core() {
  local config running="" store=/etc/iceslab-node/inbounds.json
  config="$(node_env_keep MITA_CONFIG /etc/mita/server.json)"
  if systemctl is-active --quiet mita.service 2>/dev/null && grep -Eq '"protocol": *"mieru"' "$store" 2>/dev/null; then
    running="mita.service is active and the agent's last push names a mieru inbound"
  fi
  node_env_refuse_if_running mita "$running"
  systemctl disable --now mita.service >/dev/null 2>&1 || true
  if dpkg -s mita >/dev/null 2>&1; then
    dpkg -P mita >/dev/null || warn "dpkg -P mita failed; check: dpkg -s mita"
  fi
  rm -f "$INSTALL_DIR/mita" "$config" "$RECEIPT"
  unwire_env
  log "mita removed"
}

if [[ "$NODE_ENV_REMOVE" == 1 ]]; then
  remove_core
  node_env_done mieru
  exit 0
fi

# ───── pinned version ─────
#
# Same story as mtg: this used to take GitHub's `latest` and skip any node that
# already had a mita, so the fleet drifted by install date. Pinned, and the
# package is checked against the sha256 the release published. The pin, the
# file per arch and its sha256 come from the version manifest
# (packages/shared/src/core-versions.ts), in the block below. Upstream ships no
# armv7 package, which is why that entry is empty.
# >>> core-pins:mita >>>
# Generated from packages/shared/src/core-versions.ts, do not edit by hand:
# change the manifest, then run core-pins.test.ts with UPDATE_CORE_PINS=1.
MIERU_PINNED_VERSION="3.37.0"
MIERU_PINNED_TAG="v3.37.0"
declare -A MIERU_PINNED_FILE=(
  [amd64]="mita_3.37.0_amd64.deb"
  [arm64]="mita_3.37.0_arm64.deb"
  [armv7]=""
)
declare -A MIERU_PINNED_SHA256=(
  [amd64]="22248dc1568280a8b1bdaf55051a59b3d64ac1edb4ec4918e3925088f78a35de"
  [arm64]="d82a7d3c76e8dad42c2736955c5c08ad7ad8f99cafefe2ef4cd1f497ec8d3caa"
  [armv7]=""
)
# <<< core-pins:mita <<<

node_catalog_selection MIERU "$RECEIPT"

if [[ -n "${MIERU_VERSION:-}" && -z "${MIERU_SHA256:-}" ]] || [[ -z "${MIERU_VERSION:-}" && -n "${MIERU_SHA256:-}" ]]; then
  fail "MIERU_VERSION and MIERU_SHA256 go together: a version without its checksum is not installed"
fi
MIERU_VERSION="${MIERU_VERSION:-$MIERU_PINNED_VERSION}"
MIERU_VERSION="${MIERU_VERSION#v}"

# ───── What is installed ─────
#
# E31, 25.09 on nl-01 (Ubuntu 26.04): dpkg installed mita 3.37.0, mita.service
# was active, and the smoke test said "installed mita reports 'nothing'". It
# asked $INSTALL_DIR/mita, /usr/local/bin, and the package puts mita in
# /usr/bin: the binary asked was never there. So the version is read where the
# package keeps it, the package database, and `mita version` only confirms.

# Where mita is: wherever the package put it (the agent's env says the same).
mita_bin() { printf '%s\n' "${PACKAGE_BINARY:-$(command -v mita 2>/dev/null || echo "$INSTALL_DIR/mita")}"; }

# The installed version by dpkg, epoch and Debian revision stripped: "3.37.0".
# Empty when the package is not installed.
installed_version() {
  local v
  v=$(dpkg-query -W -f='${Version}' mita 2>/dev/null || true)
  v="${v#*:}"
  printf '%s' "${v%%-*}"
}

# What the binary says, the first x.y.z in `mita version`, retried for up to
# MITA_VERSION_WAIT seconds (10): mita is a client of its own daemon, and right
# after the package starts mita.service the answer may not be there yet.
binary_version() {
  local bin i out
  bin=$(mita_bin)
  for ((i = 0; i < ${MITA_VERSION_WAIT:-10}; i++)); do
    out=$(timeout -k 1s 2s "$bin" version 2>&1 | grep -oE '[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z][0-9A-Za-z.+~-]*)?' | head -n 1 || true)
    if [[ -n "$out" ]]; then
      printf '%s' "$out"
      return 0
    fi
    sleep 1
  done
}

# ───── 1. Already on the wanted version? ─────
ARCH=$(uname -m)
case "$ARCH" in
  x86_64|amd64)  M_ARCH="amd64" ;;
  aarch64|arm64) M_ARCH="arm64" ;;
  *)       fail "Unsupported architecture: $ARCH (upstream ships mita for amd64 and arm64)" ;;
esac
[[ "$(dpkg --print-architecture)" == "$M_ARCH" ]] || fail "Mieru requires the native Debian $M_ARCH architecture"
[[ "$MIERU_VERSION" =~ ^[0-9][0-9A-Za-z.+~-]{0,63}$ ]] || fail "invalid Mieru version"
log "Detected arch: $ARCH → $M_ARCH"
WANT_SHA="${MIERU_SHA256:-${MIERU_PINNED_SHA256[$M_ARCH]:-}}"
[[ -n "$WANT_SHA" ]] || fail "no pinned checksum for mita $MIERU_VERSION on $M_ARCH"
[[ "$WANT_SHA" =~ ^[a-f0-9]{64}$ ]] || fail "invalid Mieru package SHA-256"
origin=release
if [[ -n "${MIERU_CATALOG_URL:-}" ]]; then origin=catalog; fi

# Compare the installed package state, its executable on disk, and the archive
# receipt. A Debian version can identify more than one custom build.
matches_install() {
  local expected_version="$1" expected_sha="$2" metadata
  case "$PACKAGE_BINARY" in /usr/bin/mita|/usr/local/bin/mita) ;; *) return 1 ;; esac
  [[ -f "$PACKAGE_BINARY" && ! -L "$PACKAGE_BINARY" && -x "$PACKAGE_BINARY" ]] || return 1
  metadata=$(dpkg-query -W -f='${db:Status-Status} ${Architecture} ${Version}' mita 2>/dev/null) || return 1
  [[ "$metadata" == "installed $M_ARCH $expected_version" &&
     "$(sha256sum <"$PACKAGE_BINARY" | awk '{print $1}')" == "$expected_sha" ]] || return 1
  dpkg-query -L mita | grep -Fx -- "$PACKAGE_BINARY" >/dev/null
}

if [[ -f "$RECEIPT" ]] &&
   read -r saved_origin saved_version saved_arch saved_archive saved_binary saved_deb_version PACKAGE_BINARY extra <"$RECEIPT" &&
   [[ -z "$extra" && "$saved_origin $saved_version $saved_arch $saved_archive" == "$origin $MIERU_VERSION $M_ARCH $WANT_SHA" ]] &&
   matches_install "$saved_deb_version" "$saved_binary"; then
  log "verified mita $MIERU_VERSION already installed"
  finish
  exit 0
fi

CURRENT=$(installed_version)
if [[ -n "$CURRENT" ]]; then
  log "mita $CURRENT is installed; verifying the requested $MIERU_VERSION package"
fi
DEB="${MIERU_PINNED_FILE[$M_ARCH]}"
DEB="${DEB//"$MIERU_PINNED_VERSION"/$MIERU_VERSION}"
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
package="$stage/package.deb"
if [[ "$origin" == catalog ]]; then
  node_catalog_file fetch mieru "$MIERU_CATALOG_URL" "$WANT_SHA" "$stage" || fail "could not download the selected Mieru release"
else
  tag="${MIERU_PINNED_TAG//"$MIERU_PINNED_VERSION"/$MIERU_VERSION}"
  url="https://github.com/enfein/mieru/releases/download/$tag/$DEB"
  curl -q --proto '=https' --proto-redir '=https' -fsSL "$url" -o "$package" || fail "could not download $DEB"
fi
[[ "$(sha256sum <"$package" | awk '{print $1}')" == "$WANT_SHA" ]] || fail "Mieru package checksum mismatch"

# Read the authenticated package before dpkg may run any maintainer script.
deb_version=$(dpkg-deb -f "$package" Version)
[[ "$(dpkg-deb -f "$package" Package)" == mita ]] || fail "selected Debian package is not mita"
[[ "$(dpkg-deb -f "$package" Architecture)" == "$M_ARCH" ]] || fail "Mieru package does not match $M_ARCH"
# The catalogue selects an upstream version. Debian may add an epoch and a
# packaging revision (e.g. 1:3.37.0-1ubuntu2). Preserve upstream prereleases.
upstream="${deb_version#*:}"
if [[ "$upstream" != "$MIERU_VERSION" ]]; then
  revision="${upstream##*-}"
  [[ "${upstream%-*}" == "$MIERU_VERSION" && "$revision" =~ ^[0-9][0-9A-Za-z+.~]*$ ]] ||
    fail "Mieru Debian version differs from $MIERU_VERSION"
fi

# Only stream the package executable. No package-controlled path is extracted
# on the host before the Debian fields, binary hash and architecture are known.
package_tar() { timeout -k 5s 60s dpkg-deb --fsys-tarfile "$package"; }
member=$(package_tar | tar --list --ignore-zeros --quoting-style=escape -f - | awk '
  /^(\.\/)?usr\/(local\/)?bin\/mita$/ { count++; member=$0 }
  END { if (count!=1) exit 1; print member }') || fail "mita must have one packaged executable"
PACKAGE_BINARY="/${member#./}"
candidate="$stage/mita"
(ulimit -f 262144; package_tar | tar --extract --ignore-zeros --to-stdout --file=- -- "$member" >"$candidate") ||
  fail "could not read the packaged mita executable"
binary_sha=$(sha256sum <"$candidate" | awk '{print $1}')
if [[ "$origin" == catalog ]]; then
  node_catalog_file check-elf "$candidate" || fail "the packaged mita executable is incompatible with this node"
fi

# Invalidate the previous success before dpkg changes any files. Two builds
# can share a binary and version while shipping different units or metadata.
install -d -o root -g root -m 0755 "$(dirname -- "$RECEIPT")"
receipt_tmp=""
trap 'rm -rf -- "$stage"; if [[ -n "$receipt_tmp" ]]; then rm -f -- "$receipt_tmp"; fi' EXIT
record_receipt() {
  receipt_tmp=$(mktemp "${RECEIPT}.XXXXXXXX")
  printf '%s\n' "$1" >"$receipt_tmp"
  chmod 0644 "$receipt_tmp"
  mv -fT -- "$receipt_tmp" "$RECEIPT"
  receipt_tmp=""
}
record_receipt "$origin pending"
log "Installing mita $deb_version ($M_ARCH)"
if ! dpkg -i "$package"; then
  if [[ "$origin" == catalog ]]; then
    fail "dpkg did not configure the selected package; resolve its dependencies, then retry the same release"
  fi
  warn "dpkg returned non-zero, requesting dependency repair"
  apt-get install -f -y
  dpkg -i "$package" || fail "dpkg could not configure the selected mita package after dependency repair"
fi
matches_install "$deb_version" "$binary_sha" || fail "dpkg did not install the selected Mieru executable"
systemctl daemon-reload
finish
record_receipt "$origin $MIERU_VERSION $M_ARCH $WANT_SHA $binary_sha $deb_version $PACKAGE_BINARY"
log "mita $MIERU_VERSION is ready"
