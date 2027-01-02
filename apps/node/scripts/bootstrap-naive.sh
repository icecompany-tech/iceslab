#!/usr/bin/env bash
# Provision a fresh Ubuntu/Debian VPS to run a NaiveProxy inbound.
#
# NaiveProxy multi-user mode needs Caddy built with the klzgrad/forwardproxy@naive
# fork; the upstream `naive` standalone binary is single-tenant only. We use
# `xcaddy` to compile a Caddy with the naive plugin and drop the result at
# /usr/local/bin/caddy-naive.
#
# The node-agent spawns this Caddy itself, so there is no unit to write; the
# script ends by writing the naive block of the agent's env (lib/node-env.sh).
#
# Usage:  sudo bash bootstrap-naive.sh [--restart-agent] [--remove]
# Idempotent, safe to rerun (re-pulls upstream sources, re-builds binary).
set -euo pipefail

log()  { printf '\033[1;34m[bootstrap]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m[fail]\033[0m %s\n' "$*" >&2; exit 1; }

# shellcheck source=lib/node-env.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib/node-env.sh"
# The three refs describe a single build. Store their built-in values before
# applying an explicit recipe so a partially supplied tuple cannot mix versions.
select_recipe() {
  local caddy="${CADDY_VERSION:-}" xcaddy="${XCADDY_VERSION:-}" plugin="${FORWARDPROXY_VERSION:-}"
XCADDY_VERSION=v0.4.7
CADDY_VERSION=v2.11.7
FORWARDPROXY_VERSION=v0.0.0-20261006113151-c096d6a00cb2
  if [[ -n "$caddy$xcaddy$plugin" ]]; then
    [[ "$caddy" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && "$xcaddy" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ &&
       "$plugin" =~ ^v0\.0\.0-[0-9]{14}-[0-9a-f]{12}$ ]] || fail "invalid or incomplete NaiveProxy recipe"
    CADDY_VERSION="$caddy"; XCADDY_VERSION="$xcaddy"; FORWARDPROXY_VERSION="$plugin"
  fi
}
CADDY_NAIVE_BIN=${CADDY_NAIVE_BIN:-/usr/local/bin/caddy-naive}
receipt="${CADDY_NAIVE_BIN}.iceslab-recipe"
export PATH=/usr/local/go/bin:$PATH
module_version() {
  go version -m "$1" | awk -v mod="$2" '$2 == mod && ($1 == "dep" || $1 == "mod" || $1 == "=>") {value=$3} END {print value}'
}
installed_version() {
  local c x plugin hash extra
  [[ -r "$receipt" && -x "$CADDY_NAIVE_BIN" ]] || return 1
  read -r c x plugin hash extra <"$receipt" || return 1
  [[ -z "$extra" && "$hash" =~ ^[a-f0-9]{64}$ && "$hash" == "$(sha256sum <"$CADDY_NAIVE_BIN" | cut -d' ' -f1)" ]] || return 1
  [[ "$c" == "$CADDY_VERSION" && "$x" == "$XCADDY_VERSION" && "$plugin" == "$FORWARDPROXY_VERSION" ]] || return 1
  [[ "$(module_version "$CADDY_NAIVE_BIN" github.com/caddyserver/caddy/v2)" == "$c" &&
     "$(module_version "$CADDY_NAIVE_BIN" github.com/klzgrad/forwardproxy)" == "$plugin" ]] || return 1
  printf '%s\n' "$c"
}
if [[ "${1:-}" == --print-default-recipe && $# == 1 ]]; then
  unset XCADDY_VERSION CADDY_VERSION FORWARDPROXY_VERSION
  select_recipe
  printf '{"engine":"naive","caddy":"%s","xcaddy":"%s","forwardproxy":"%s"}\n' "$CADDY_VERSION" "$XCADDY_VERSION" "$FORWARDPROXY_VERSION"
  exit 0
fi
select_recipe
if [[ "${1:-}" == --installed-version ]]; then
  [[ $# == 1 ]] && installed_version
  exit $?
fi
node_env_flags "$@" || fail "usage: $0 [--restart-agent]"

[[ $EUID -eq 0 ]] || fail "Must be run as root (sudo bash $0)"

exec 9>/run/lock/iceslab-bootstrap-naive.lock
flock -x 9

# The agent finds caddy-naive at its default path on its own; the block says
# where it is anyway, so a CADDY_NAIVE_BIN override reaches the agent too.
# (The installer used to write NAIVE_BINARY, which the agent never read.)
wire_env() {
  node_env_block naive \
    "CADDY_NAIVE_BIN=$CADDY_NAIVE_BIN" \
    "NAIVE_CONFIG=$(node_env_keep NAIVE_CONFIG /etc/caddy/Caddyfile)"
}

unwire_env() {
  node_env_unblock naive CADDY_NAIVE_BIN NAIVE_CONFIG NAIVE_BINARY NAIVE_PORT
}

# --remove: the built Caddy and the Caddyfile the agent rendered. Kept: Go and
# xcaddy (build tools other things may use), Caddy's data directory with its
# ACME certificates, /etc/caddy itself.
remove_core() {
  local config
  config="$(node_env_keep NAIVE_CONFIG /etc/caddy/Caddyfile)"
  node_env_refuse_if_running caddy-naive "$(node_env_pids caddy-naive)"
  rm -f "$CADDY_NAIVE_BIN" "$config" "$receipt"
  unwire_env
  log "caddy-naive removed"
}

if [[ "$NODE_ENV_REMOVE" == 1 ]]; then
  remove_core
  node_env_done naive
  exit 0
fi

# verify_caddy <binary>: it runs, and the naive forward_proxy handler is linked
# in. Fails in words otherwise.
#
# E33, 25.09 on nl-01: this check failed on one run and passed on the next with
# the module in the binary all along. It read `list-modules | grep -q` under
# `set -o pipefail`: grep -q exits at the first match and closes the pipe,
# caddy, still writing its list, dies of SIGPIPE, and the pipeline answers
# 141, which `!` read as "no module". Whether caddy had finished writing before
# grep left was a race. And `2>/dev/null` threw away whatever caddy said. So
# the output is taken whole first, stderr with it, and searched after; a line
# is matched with surrounding blanks and a CR allowed.
verify_caddy() {
  local bin="$1" out
  out=$("$bin" version 2>&1) || fail "$bin does not run: ${out:-no output}"
  log "$bin $(printf '%s\n' "$out" | grep -v '^[[:space:]]*{' | sed -n '1p')"
  out=$("$bin" list-modules 2>&1) || fail "$bin list-modules failed: ${out:-no output}"
  # A here-string, not a pipe: nothing upstream to be cut off when grep -q leaves.
  if ! grep -Eq '^[[:space:]]*http\.handlers\.forward_proxy[[:space:]]*$' <<<"${out//$'\r'/}"; then
    fail "forward_proxy module not present in the built Caddy; the build was misconfigured"
  fi
}
# The same Go the node installer puts on, pinned with go.dev's sha256 (see
# install-iceslab-node.sh, step 3; bootstrap_checks_test.go holds both to
# apps/node/go.mod). Another version comes only with its sum.
GO_PINNED_VERSION=1.27.3
declare -A GO_PINNED_SHA256=(
  [amd64]=65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
  [arm64]=a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49
)
if [[ -n "${GO_VERSION:-}" && -z "${GO_SHA256:-}" ]] || [[ -z "${GO_VERSION:-}" && -n "${GO_SHA256:-}" ]]; then
  fail "GO_VERSION and GO_SHA256 go together: a Go without its checksum is not installed"
fi
GO_VERSION=${GO_VERSION:-$GO_PINNED_VERSION}

# ───── 1. Distro check ─────
if [[ ! -r /etc/os-release ]]; then
  fail "Cannot read /etc/os-release; unsupported distro"
fi
. /etc/os-release
case "${ID:-}" in
  ubuntu|debian) ;;
  *) fail "Only Ubuntu/Debian are supported here. Detected ID=${ID:-unknown}." ;;
esac
log "Detected $PRETTY_NAME"

if installed_version >/dev/null; then
  verify_caddy "$CADDY_NAIVE_BIN"
  wire_env
  node_env_done naive
  log "NaiveProxy $CADDY_VERSION already installed"
  exit 0
fi
# ───── 2. Prereqs ─────
log "Installing apt prereqs (curl, ca-certificates, git)"
DEBIAN_FRONTEND=noninteractive apt-get update -y
DEBIAN_FRONTEND=noninteractive apt-get install -y \
  curl ca-certificates git build-essential

# ───── 3. Go toolchain ─────
# Ubuntu's apt go can lag the Caddy/xcaddy minimum, so install the upstream
# tarball in /usr/local/go regardless of what apt has.
NEED_GO=true
if command -v go >/dev/null; then
  CUR=$(go version | awk '{print $3}' | sed 's/^go//')
  if [[ "$(printf '%s\n' "$GO_VERSION" "$CUR" | sort -V | head -1)" == "$GO_VERSION" ]]; then
    log "Go $CUR already meets >= $GO_VERSION"
    NEED_GO=false
  fi
fi
if $NEED_GO; then
  log "Installing Go $GO_VERSION to /usr/local/go"
  ARCH=$(dpkg --print-architecture)
  case "$ARCH" in
    amd64) GO_ARCH=amd64 ;;
    arm64) GO_ARCH=arm64 ;;
    *) fail "Unsupported arch: $ARCH" ;;
  esac
  GO_WANT_SHA=${GO_SHA256:-${GO_PINNED_SHA256[$GO_ARCH]}}
  TARBALL="go${GO_VERSION}.linux-${GO_ARCH}.tar.gz"
  TMPDL=$(mktemp -d)
  curl -fsSL "https://go.dev/dl/${TARBALL}" -o "${TMPDL}/${TARBALL}"
  GO_GOT_SHA=$(sha256sum "${TMPDL}/${TARBALL}" | awk '{print $1}')
  if [[ "$GO_GOT_SHA" != "$GO_WANT_SHA" ]]; then
    rm -rf "$TMPDL"
    fail "Go ${GO_VERSION} archive checksum mismatch: got ${GO_GOT_SHA}, expected ${GO_WANT_SHA}"
  fi
  rm -rf /usr/local/go
  tar -C /usr/local -xzf "${TMPDL}/${TARBALL}"
  rm -rf "$TMPDL"
fi
export PATH=/usr/local/go/bin:$PATH

# ───── 4. xcaddy, Caddy and the naive fork, pinned as a set ─────
#
# A-216, 22.10: the fork's naive branch moved (e747854e7874, "Do not break
# authenticated stream after read_body_idle") onto a Caddy API that no Caddy
# release has yet (caddyhttp.IdleTimeoutsFromContext), and every fresh naive
# node failed to build against the latest Caddy that xcaddy took. Nothing here
# floats any more: the three below build together, checked on 22.10 (Go
# 1.27.3: forward_proxy linked, the agent's admin-socket live test passes on
# the result). CI builds the same set for that test (ci.yml, node-agent job);
# bootstrap_checks_test.go holds the two to each other and to exact versions.
# Moving one means moving the set, with a build behind it.
# Always the pinned xcaddy, whatever an earlier run left on PATH.
log "Installing xcaddy ${XCADDY_VERSION}"
WORKDIR=$(mktemp -d)
trap 'rm -rf -- "$WORKDIR"' EXIT
install -d -m 0755 "$WORKDIR/bin"
GOBIN="$WORKDIR/bin" go install "github.com/caddyserver/xcaddy/cmd/xcaddy@${XCADDY_VERSION}"
export PATH="$WORKDIR/bin:$PATH"
[[ "$(module_version "$WORKDIR/bin/xcaddy" github.com/caddyserver/xcaddy)" == "$XCADDY_VERSION" ]] || fail "xcaddy version mismatch"

# ───── 5. Build caddy + forwardproxy@naive ─────
#
# The replacement target on the LEFT MUST be
# `github.com/caddyserver/forwardproxy@caddy2` (the module path Caddy v2
# expects), not plain `github.com/caddyserver/forwardproxy`. Without the
# @caddy2 suffix xcaddy still produces a binary, but the forward_proxy
# handler never registers: `caddy list-modules` shows nothing under
# http.handlers.forward_proxy and runtime fails silently. Caught in prod
# on a second xcaddy build, when the module cache resolved a different
# inner version than the first attempt and exposed the missing suffix.
#
# The fork is named by a commit pseudo-version (FORWARDPROXY_VERSION), not a
# v2.x tag: klzgrad's repo doesn't follow the Go-modules /v2 path convention,
# and Go semver rejects tags >= v2.0 unless the module path ends in /v2. The
# README's `@naive` branch resolves to the same kind of pseudo-version, but to
# whatever the branch holds that day, which is how A-216 broke the build.
log "Building Caddy ${CADDY_VERSION} + klzgrad/forwardproxy ${FORWARDPROXY_VERSION} -> $CADDY_NAIVE_BIN"


# Built into the work directory, checked THERE, and only then put in place:
# a build that fails the check never replaces a caddy-naive that works.
BUILT="$WORKDIR/caddy-naive"
pushd "$WORKDIR" > /dev/null
# xcaddy splits these shell-style, so the quotes keep -s -w one -ldflags.
XCADDY_GO_BUILD_FLAGS="-trimpath -ldflags='-s -w'" \
  xcaddy build "$CADDY_VERSION" \
  --with "github.com/caddyserver/forwardproxy@caddy2=github.com/klzgrad/forwardproxy@${FORWARDPROXY_VERSION}" \
  --output "$BUILT"
popd > /dev/null

# ───── 6. Verify ─────
verify_caddy "$BUILT"
[[ "$(module_version "$BUILT" github.com/caddyserver/caddy/v2)" == "$CADDY_VERSION" &&
   "$(module_version "$BUILT" github.com/klzgrad/forwardproxy)" == "$FORWARDPROXY_VERSION" ]] || fail "Caddy or forwardproxy version mismatch"
log "✓ forward_proxy module is linked"

# install -o root, then rename over the old one: the agent may be running the
# old binary, and a rename leaves its open file alone where writing into it
# would not ("text file busy").
install -m 0755 -o root -g root "$BUILT" "$CADDY_NAIVE_BIN.new"
mv -f "$CADDY_NAIVE_BIN.new" "$CADDY_NAIVE_BIN"
hash=$(sha256sum <"$CADDY_NAIVE_BIN" | cut -d' ' -f1)
tmp_receipt=$(mktemp "${receipt}.XXXXXXXX")
printf '%s %s %s %s\n' "$CADDY_VERSION" "$XCADDY_VERSION" "$FORWARDPROXY_VERSION" "$hash" >"$tmp_receipt"
chmod 0644 "$tmp_receipt"
mv -fT -- "$tmp_receipt" "$receipt"
log "Installed to $CADDY_NAIVE_BIN"

# ───── 7. Agent env ─────
mkdir -p /etc/caddy
wire_env
node_env_done naive

# ───── 8. Summary ─────
echo
log "✓ Caddy + NaiveProxy fork is ready."
echo
echo "Next steps:"
echo "  - Point the DNS A-record at this VPS so Caddy can auto-fetch LE certs"
echo "    via tls-alpn-01 / http-01."
echo
warn "NaiveProxy bumps Chromium roughly every 30 days. Re-run this script"
warn "periodically; a stale TLS fingerprint is easier to fingerprint."
