#!/usr/bin/env bash
# Iceslab one-command installer.
#
# What it does:
#   1. Verifies Docker + Compose plugin (installs them on Ubuntu/Debian if missing)
#   2. Clones this repo into $ICESLAB_DIR (default /opt/iceslab)
#   3. Generates `.env.production` with random JWT_SECRET + Postgres password
#   4. Builds the panel-backend / panel-web images locally
#   5. Runs Prisma migrate deploy (one-shot service)
#   6. Brings up the full stack and waits for health
#
# Idempotent, safe to rerun. Won't overwrite an existing .env.production.
#
# Usage (as root):
#   bash <(curl -fsSL https://raw.githubusercontent.com/icecompany-tech/iceslab/main/scripts/install-iceslab.sh)
#
# Or with a specific tag/branch:
#   ICESLAB_REF=v0.3.1 bash <(curl ...)
#
# Customisation via env:
#   ICESLAB_DIR        Install dir (default /opt/iceslab)
#   ICESLAB_REPO       Git URL (default https://github.com/icecompany-tech/iceslab.git)
#   ICESLAB_REF        Branch/tag/sha (default v0.3.1, pinned for alpha)
#   ICESLAB_REF_SHA    Optional commit SHA to verify after checkout. Defeats
#                      upstream tag re-pointing. Recommended for prod.
#   ICESLAB_HANDOVER_SCRIPT_SHA256  Required SHA-256 of a non-default installer
#                      before control is handed to that legacy version.
#   FRONTEND_PORT        Host port the SPA listens on (default 8080)
#   CORS_ORIGIN          Allowed origin for the API (default http://<vps-ip>:<FRONTEND_PORT>)
#   PANEL_DOMAIN         If set (e.g. panel.example.com), install + configure Caddy
#                        with auto-TLS. CORS_ORIGIN is auto-set to https://$PANEL_DOMAIN.
#                        DNS A record for the domain MUST already point at this VPS,
#                        otherwise Let's Encrypt HTTP-01 challenge will fail.

set -euo pipefail

# The Go installer is the default clean-install path. This large script is
# retained as an explicit legacy fallback for rollback/maintenance only; it
# must not be selected accidentally on a fresh host.
if [[ ${ICESLAB_LEGACY_INSTALL:-0} != 1 ]]; then
  script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
  if [[ -r "$script_dir/install-go.sh" ]]; then
    exec bash "$script_dir/install-go.sh" "$@"
  fi
  printf 'iceslab: legacy installer is disabled by default. Run scripts/install-go.sh from the checked-out release.\n' >&2
  printf 'For an approved legacy rollback only, set ICESLAB_LEGACY_INSTALL=1 explicitly.\n' >&2
  exit 2
fi

# Even the explicit legacy fallback is refused on a clean host or a Go-only
# host. If both stacks exist, it needs the opposite-direction one-shot rollback
# gate and the common cutover lock before this script can create writers.
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
legacy_gate_pending=0
if [[ -r "$script_dir/ops/go-route.sh" ]]; then
  source "$script_dir/ops/go-route.sh"
  if go_only_checkout "$(cd "$script_dir/.." && pwd -P)"; then
    printf 'iceslab: legacy install requires the separate v0.3.1 checkout pinned to 5db461a9bb486d67992abec21a69ee7e04ab7950.\n' >&2
    exit 3
  fi
  legacy_root=$(go_route_inventory_root) || { printf 'iceslab: ICESLAB_DIR and ICESLAB_LEGACY_DIR disagree.\n' >&2; exit 3; }
  go_root="${GO_INSTALL_ROOT:-/opt/${GO_PROJECT:-iceslab-go}}"
  cutover_lock=$(go_route_lock_path)
  exec 8>"$cutover_lock"
  flock -n 8 || { printf 'iceslab: another Iceslab cutover is running.\n' >&2; exit 3; }
  route_state=$(go_route_state "$go_root" "$legacy_root")
  if [[ "$route_state" == legacy ]]; then
    go_route_require_legacy_compatibility "$go_root" "$legacy_root" "$route_state" || exit 3
  fi
  [[ "$route_state" == legacy ]] || { printf 'iceslab: explicit legacy install requires a detected legacy inventory.\n' >&2; exit 3; }
  go_route_cwd_matches "$legacy_root" || { printf 'iceslab: legacy root does not match the current compose working directory.\n' >&2; exit 3; }
  legacy_compose_root "$legacy_root" || { printf 'iceslab: legacy compose root is incomplete.\n' >&2; exit 3; }
  if go_install_present "$go_root" || go_install_partial "$go_root"; then
    go_recovery_pending "$go_root" && { printf 'iceslab: unfinished Go recovery is pending; complete the explicit recovery path first.\n' >&2; exit 3; }
    legacy_writers_stopped "$legacy_root" || { printf 'iceslab: legacy writers are not stopped for rollback.\n' >&2; exit 3; }
    go_writers_stopped "$go_root" "${GO_PROJECT:-iceslab-go}" || { printf 'iceslab: Go writers are not stopped or cannot be inventoried for rollback.\n' >&2; exit 3; }
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || { printf 'iceslab: legacy source SHA is not verifiable.\n' >&2; exit 3; }
    go_target_sha=$(cat "$go_root/installed" 2>/dev/null || true)
    legacy_rollback_gate_valid "${LEGACY_ROLLBACK_GUARD:-}" "${GO_PROJECT:-iceslab-go}" "$legacy_source_sha" "$go_target_sha" || { printf 'iceslab: rollback gate is not bound to this project, source/target SHA or backup.\n' >&2; exit 3; }
    legacy_gate_pending=1
  fi
else
  printf 'iceslab: explicit legacy install requires the checked-out router and inventory guard.\n' >&2
  exit 3
fi

log()  { printf '\033[1;34m[iceslab]\033[0m %s\n' "$*"; }
warn() { printf '\033[1;33m[warn]\033[0m %s\n' "$*"; }
fail() { printf '\033[1;31m[fail]\033[0m %s\n' "$*" >&2; exit 1; }
ok()   { printf '\033[1;32m  ✓\033[0m %s\n' "$*"; }

# Captured once at start so step() and the final summary can report total
# install duration, and the operator can tell "stuck" from "slow".
INSTALL_START_TS=$(date +%s)
LAST_STEP_TS=$INSTALL_START_TS
LAST_STEP_LABEL="(pre-flight)"

fmt_duration() {
  # Format seconds as Xm SSs (e.g. "3m07s"), or SSs if under 60.
  local total=$1
  local m=$((total / 60))
  local s=$((total % 60))
  if [[ "$m" -gt 0 ]]; then
    printf '%dm%02ds' "$m" "$s"
  else
    printf '%ds' "$s"
  fi
}

elapsed_total() {
  fmt_duration "$(( $(date +%s) - INSTALL_START_TS ))"
}

elapsed_step() {
  fmt_duration "$(( $(date +%s) - LAST_STEP_TS ))"
}

STEP_N=0
# 1 Prereqs, 2 Firewall, 3 Docker, 4 Source, 5 Config, 6 Pre-pull, 7 Build,
# 8 Migrate, 9 Launch. +1 Caddy if PANEL_DOMAIN set (set further below).
STEP_TOTAL=9
step() {
  # Print the previous step's duration before moving on (skipped on the first
  # step, where LAST_STEP_LABEL is still the placeholder).
  if [[ "$STEP_N" -gt 0 ]]; then
    printf '\033[2m       step %d done in %s\033[0m\n' "$STEP_N" "$(elapsed_step)"
  fi
  STEP_N=$((STEP_N + 1))
  LAST_STEP_TS=$(date +%s)
  LAST_STEP_LABEL="$*"
  printf '\n\033[1;36m[%d/%d]\033[0m \033[1m%s\033[0m  \033[2m(+%s total)\033[0m\n' \
    "$STEP_N" "$STEP_TOTAL" "$*" "$(elapsed_total)"
}

# ERR trap: fires when any unguarded command exits non-zero under `set -e`.
# Prints the failing line, the command, the step we were on, and a tail of
# the install log if the operator was teeing into one. Beats the bare `set -e`
# exit that leaves you staring at a half-finished terminal.
on_error() {
  local exit_code=$?
  local line_no=$1
  local cmd=$2
  printf '\n\033[1;31m✗ install-iceslab.sh failed\033[0m\n' >&2
  printf '  Step:    [%d/%d] %s\n' "$STEP_N" "$STEP_TOTAL" "$LAST_STEP_LABEL" >&2
  printf '  Where:   %s line %d\n' "${BASH_SOURCE[0]:-script}" "$line_no" >&2
  printf '  Command: %s\n' "$cmd" >&2
  printf '  Exit:    %d\n' "$exit_code" >&2
  printf '  Step time:  %s\n' "$(elapsed_step)" >&2
  printf '  Total time: %s\n' "$(elapsed_total)" >&2
  printf '\n' >&2
  # If the operator used the recommended `tee /tmp/install-panel.log`, show
  # the tail so they don't have to scroll terminal history. Filter out our
  # own error-block lines, otherwise tee (which also captures stderr into the
  # same file we're reading) makes the tail echo this very message back.
  if [[ -r /tmp/install-panel.log ]]; then
    printf '  Last 30 log lines (/tmp/install-panel.log):\n' >&2
    # Strip lines that belong to a prior error-block (this very block, since
    # `tee` captures stderr into the log we're reading). Match all known
    # error-block patterns: the header, all field lines, the tail header,
    # the trailing instructions, and the indented body lines (4 spaces).
    tail -80 /tmp/install-panel.log \
      | grep -v -E '^(\s*)?(✗ install-iceslab|  (Step|Where|Command|Exit|Step time|Total time):|  Last [0-9]+ log lines|  Re-run is idempotent|  install command again|    )' \
      | tail -30 \
      | sed "s/^/    /" >&2
    printf '\n' >&2
  fi
  printf '  Re-run is idempotent: fix the cause above, then run the same\n' >&2
  printf '  install command again. State from previous attempts is reused.\n' >&2
  exit "$exit_code"
}
trap 'on_error $LINENO "$BASH_COMMAND"' ERR

banner() {
  printf '\n'
  printf '\033[1;36m  ___ ___ ___ ___  _      _   ___\n'
  printf ' |_ _/ __| __/ __|| |    /_\\ | _ )\n'
  printf '  | | (__| _|\\__ \\| |__ / _ \\| _ \\\n'
  printf ' |___\\___|___|___/|____/_/ \\_\\___/\033[0m\n'
  printf '\n'
  printf '  Self-hosted multi-core proxy panel\n'
  printf '  v0.3.1  ·  github.com/icecompany-tech/iceslab\n'
  printf '\n'
}

[[ $EUID -eq 0 ]] || fail "Must run as root (sudo bash $0)"

ICESLAB_REPO=${ICESLAB_REPO:-https://github.com/icecompany-tech/iceslab.git}
ICESLAB_REF=${ICESLAB_REF:-v0.3.1}
# Exported, so the installer handed over to installs exactly the ref it was
# fetched for, whatever its own default is.
export ICESLAB_REF

# ───── The installer of the version being installed ─────
# This script is fetched from main, and main moves on: on 27.10 main carried
# the v0.3.0-rc.1 installer while the default checkout was still v0.2.1, so
# the README's command ran one version's steps over another version's tree
# (and the node installer refused the e-mail the v0.2.1 panel prints). When
# ICESLAB_REF names another version than this script's own, the script of
# THAT ref runs instead, before anything is touched here.
#
# A ref that is not a tag (main, develop, a commit) is handed over as well:
# the script of that branch or commit installs that branch or commit. Its
# own check (ICESLAB_REF_SHA, ICESLAB_NODE_REF_SHA) runs there, on the
# environment it inherits. $0 is /dev/fd/N under `bash <(curl ...)`, so the
# script is always fetched, never read back from itself.
#
# ICESLAB_SCRIPT_REF is the tag this script is released with, not the
# default ref above: it moves with every tag (RELEASING §4b), the default
# moves only with a final. The same function is in install-iceslab-node.sh
# (apps/node/installer_handover_test.go holds the two together).
ICESLAB_SCRIPT_REF="v0.3.1"

# handover_to_ref <ref> <repo url> <path in repo> [args...]: exec that ref's
# copy of <path> with the same arguments and environment, once
# (ICESLAB_HANDOVER marks the second run). Stdin stays the terminal: exec
# keeps every descriptor. A copy that cannot be fetched stops the install
# here, in words: running this version over that tree is what this prevents.
handover_to_ref() {
  local ref="$1" repo="$2" path="$3" owner_name github_repo url tmp expected_sha expected_script_sha actual_script_sha required
  shift 3
  [[ -n "${ICESLAB_HANDOVER:-}" || "$ref" == "$ICESLAB_SCRIPT_REF" ]] && return 0
  owner_name="${repo%/}"
  owner_name="${owner_name%.git}"
  if [[ ! "$owner_name" =~ ^https://github\.com/([^/]+/[^/]+)$ ]]; then
    fail "This installer is $ICESLAB_SCRIPT_REF and you asked for $ref from $repo, which is not a GitHub repository it can fetch $path from. Run $path from $ref of that repository, or set ICESLAB_HANDOVER=off to run this one over it."
  fi
  expected_sha=${ICESLAB_REF_SHA:-}
  [[ "$expected_sha" =~ ^[0-9a-f]{40}$ ]] ||
    fail "ICESLAB_REF_SHA must pin the handover ref to a full commit SHA before legacy control is transferred."
  expected_script_sha=${ICESLAB_HANDOVER_SCRIPT_SHA256:-}
  [[ "$expected_script_sha" =~ ^[0-9a-f]{64}$ ]] ||
    fail "ICESLAB_HANDOVER_SCRIPT_SHA256 must pin the handover installer bytes before legacy control is transferred."
  command -v sha256sum >/dev/null 2>&1 || fail "sha256sum is required to verify the handover installer before legacy control is transferred"
  github_repo=${owner_name#https://github.com/}
  url="https://raw.githubusercontent.com/${github_repo}/${ref}/${path}"
  tmp="$(mktemp "${TMPDIR:-/tmp}/iceslab-installer.XXXXXX")" || fail "cannot create a temp file for the $ref installer"
  if ! curl -fsSL --proto '=https' --retry 3 -o "$tmp" "$url"; then
    rm -f "$tmp"
    fail "This installer is $ICESLAB_SCRIPT_REF and you asked for $ref, but its installer could not be fetched from $url. Check the ref, or run that installer yourself. Nothing was changed."
  fi
  if [[ "$(head -c 2 "$tmp")" != '#!' ]]; then
    rm -f "$tmp"
    fail "$url is not an installer script. Nothing was changed."
  fi
  actual_script_sha=$(sha256sum -- "$tmp" | awk '{print $1}')
  if [[ "$actual_script_sha" != "$expected_script_sha" ]]; then
    rm -f "$tmp"
    fail "$url does not match ICESLAB_HANDOVER_SCRIPT_SHA256; legacy control was not transferred"
  fi
  for required in go_route_inventory_root legacy_writers_stopped go_writers_stopped legacy_rollback_gate_valid go_route_consume_gate; do
    if ! grep -Fq "$required" "$tmp"; then
      rm -f "$tmp"
      fail "handover ref $ref lacks the cutover safety contract ($required); legacy control was not transferred"
    fi
  done
  log "Handing over to the installer of $ref ($url)"
  export ICESLAB_HANDOVER="$ref"
  exec bash "$tmp" "$@"
}
handover_to_ref "$ICESLAB_REF" "$ICESLAB_REPO" scripts/install-iceslab.sh "$@"

banner

# ───── Concurrency + apt lock hygiene ─────
# Caught live 2026-05-13: operator ran the installer twice (impatient retry
# after the curl looked like it hung), the 2nd run crashed on an `apt-get`
# lock held by the 1st. Three layered protections:
#
# 1. flock(1) on /var/run/iceslab-install.lock: refuses a second concurrent
#    install-iceslab.sh on the same host.
# 2. APT_OPTS sets DPkg::Lock::Timeout=300, so apt waits up to 5 min for the
#    lock instead of failing instantly. Covers the boot-time case where
#    Ubuntu's `unattended-upgrades` is running.
# 3. A wait for a running apt before the first call, and NO lock deletion:
#    apt locks with fcntl on files that always exist, a crashed apt leaves
#    nothing locked, and deleting a held file lets two package managers write
#    at once. Same code and reasons as install-iceslab-node.sh (wait_for_apt,
#    26.09); then `dpkg --configure -a` finishes any half-applied state.
exec 9>/var/run/iceslab-install.lock || fail "cannot open install lockfile"
if ! flock -n 9; then
  fail "another install-iceslab.sh is already running (lock held). Wait for it, or 'rm /var/run/iceslab-install.lock' if you're sure it crashed."
fi

APT_OPTS=(-o "DPkg::Lock::Timeout=300" -o "Dpkg::Options::=--force-confold" -o "Dpkg::Options::=--force-confdef")
APT_ENV=(env DEBIAN_FRONTEND=noninteractive APT_LISTCHANGES_FRONTEND=none)

APT_LOCKS="/var/lib/dpkg/lock-frontend /var/lib/dpkg/lock /var/lib/apt/lists/lock /var/cache/apt/archives/lock"
APT_WAIT_SECONDS="${APT_WAIT_SECONDS:-300}"

# apt_busy / wait_for_apt: the same as in install-iceslab-node.sh, where the
# reasons are written out (unattended-upgrades by its command line, so the
# idle unattended-upgrade-shutdown does not count).
apt_busy() {
  local p locks f holders
  for p in apt apt-get aptitude dpkg; do
    if pgrep -x "$p" >/dev/null 2>&1; then
      printf '%s is running' "$p"
      return 0
    fi
  done
  if pgrep -f '(^|[/ ])unattended-upgrade( |$)' >/dev/null 2>&1; then
    printf 'unattended-upgrade is running'
    return 0
  fi
  locks="$(lslocks -n -o PATH 2>/dev/null || true)"
  for f in $APT_LOCKS; do
    if grep -qxF "$f" <<<"$locks"; then
      printf '%s is locked' "$f"
      return 0
    fi
    if command -v fuser >/dev/null 2>&1 && [[ -e "$f" ]]; then
      holders="$(fuser "$f" 2>/dev/null || true)"
      if [[ -n "${holders// /}" ]]; then
        printf '%s is held by pid%s' "$f" "$holders"
        return 0
      fi
    fi
  done
  return 0
}

wait_for_apt() {
  local why waited=0
  why="$(apt_busy)"
  [[ -z "$why" ]] && { dpkg --configure -a >/dev/null 2>&1 || true; return 0; }
  log "apt is busy ($why), waiting up to ${APT_WAIT_SECONDS}s"
  while [[ -n "$why" ]]; do
    if (( waited >= APT_WAIT_SECONDS )); then
      fail "apt busy ($why) for ${APT_WAIT_SECONDS}s; retry later, once it has finished (the lock files are left alone on purpose)"
    fi
    sleep 5
    waited=$((waited + 5))
    why="$(apt_busy)"
  done
  dpkg --configure -a >/dev/null 2>&1 || true
}
wait_for_apt

ICESLAB_DIR=${ICESLAB_DIR:-/opt/iceslab}
# ICESLAB_REPO and ICESLAB_REF are set above, before the handover.
FRONTEND_PORT=${FRONTEND_PORT:-8080}
PANEL_DOMAIN=${PANEL_DOMAIN:-}
ACME_DEFAULT_EMAIL=${ACME_DEFAULT_EMAIL:-}

# ───── Interactive domain prompt ─────
# If PANEL_DOMAIN wasn't passed via env AND we have a real TTY (admin running
# this hands-on, not from cron / cloud-init), ask. The `bash <(curl ...)` flow
# eats stdin with the curl pipe, so we read from /dev/tty directly: that's the
# actual terminal regardless of how stdin is wired.
if [[ -z "$PANEL_DOMAIN" && -r /dev/tty ]]; then
  printf '\n'
  printf '\033[1;36m═══════════════════════════════════════════════════════\033[0m\n'
  printf '\033[1;36m  Iceslab installer\033[0m\n'
  printf '\033[1;36m═══════════════════════════════════════════════════════\033[0m\n'
  printf '\n'
  printf 'На каком домене разместить панель?\n'
  printf '  Пример:    panel.example.com\n'
  printf '  Требование: A-запись домена ДОЛЖНА уже указывать на этот VPS\n'
  printf '              (иначе Let'\''s Encrypt не выпустит TLS-сертификат)\n'
  printf '\n'
  printf 'Оставь пустым и нажми Enter: установим без TLS, доступ по IP:%s\n' "$FRONTEND_PORT"
  printf '\n'
  printf '\033[1;33mДомен:\033[0m '
  read -r PANEL_DOMAIN </dev/tty || PANEL_DOMAIN=""

  if [[ -n "$PANEL_DOMAIN" ]]; then
    # Strip protocol if admin pasted full URL by accident.
    PANEL_DOMAIN="${PANEL_DOMAIN#http://}"
    PANEL_DOMAIN="${PANEL_DOMAIN#https://}"
    PANEL_DOMAIN="${PANEL_DOMAIN%/}"
    STEP_TOTAL=11

    # Quick sanity-check on the value before we commit to it. Catches
    # the typo case where the admin types a single word without a dot.
    if [[ ! "$PANEL_DOMAIN" =~ \. ]]; then
      printf '\033[1;31m"%s" не похож на домен (нет точки). Установка прервана.\033[0m\n' "$PANEL_DOMAIN" >&2
      exit 1
    fi

    log "Будет установлено на https://${PANEL_DOMAIN} (Caddy + auto-TLS)"
  else
    log "Домен не указан: установка в bare-IP режиме (доступ по http://<ip>:${FRONTEND_PORT})"
  fi
  printf '\n'
fi

# ───── Interactive ACME email prompt ─────
# Caught live 2026-05-12: with this empty, the panel's install-node emitter
# fell back to `--hysteria-email admin@example.com`, which Let's Encrypt
# rejects as a forbidden test domain. The operator only finds out 15 min later
# when the fresh Hysteria node crashloops on cert obtain. Since A-276 the panel
# leaves the flag out when this is empty and the agent asks without one, so the
# address is optional; it is the ACME contact for Caddy and the Hysteria nodes.
if [[ -z "$ACME_DEFAULT_EMAIL" && -r /dev/tty ]]; then
  printf 'Контактный email для Let'\''s Encrypt (необязательно):\n'
  printf '  Контакт ACME-аккаунта для Caddy панели, и автоматом подставляется в команду\n'
  printf '  установки Hysteria-нод как --hysteria-email.\n'
  printf '\n'
  printf 'Оставь пустым: сертификаты выпускаются и без него.\n'
  printf '\n'
  printf '\033[1;33mEmail:\033[0m '
  read -r ACME_DEFAULT_EMAIL </dev/tty || ACME_DEFAULT_EMAIL=""

  if [[ -n "$ACME_DEFAULT_EMAIL" ]]; then
    # ASCII-only on purpose, and this has to stay in step with what the panel
    # accepts. The old check was `[^@[:space:]]+@...`, which happily took a
    # Cyrillic character: caught live 2026-08-10, an operator whose keyboard
    # layout had not switched yet typed one Russian letter into the address.
    # The installer accepted it, wrote it to .env.production, and the panel then
    # refused to boot on it eleven minutes later, at step 9 of 9, reported as
    # "container is unhealthy". Reject it here, where the operator can just
    # retype it.
    if [[ ! "$ACME_DEFAULT_EMAIL" =~ ^[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$ ]]; then
      printf '\033[1;31m"%s" не похож на email. Установка прервана.\033[0m\n' "$ACME_DEFAULT_EMAIL" >&2
      printf '\033[1;33mПроверь раскладку: одна русская буква в адресе выглядит\n' >&2
      printf 'как латинская, но панель такой адрес не примет.\033[0m\n' >&2
      exit 1
    fi
    if [[ "${ACME_DEFAULT_EMAIL,,}" =~ @(example\.com|example\.net|example\.org)$ ]]; then
      printf '\033[1;31m"%s": LE отвергает example.* как forbidden test domain. Введи реальный.\033[0m\n' "$ACME_DEFAULT_EMAIL" >&2
      exit 1
    fi
    log "Email для ACME: ${ACME_DEFAULT_EMAIL}"
  else
    log "Email не указан: Hysteria-ноды получат сертификат без контакта (A-276)"
  fi
  printf '\n'
fi

step "Prerequisites"
if [[ ! -r /etc/os-release ]]; then
  fail "Cannot read /etc/os-release; only Ubuntu/Debian supported here"
fi
. /etc/os-release
case "${ID:-}" in
  ubuntu|debian) ;;
  *) fail "Only Ubuntu/Debian are supported. Detected ID=${ID:-unknown}." ;;
esac
ok "$PRETTY_NAME"

# RAM / swap check: the panel-backend build (Prisma + native modules) OOMs on
# a 2 GB VPS without swap. Confirmed on a Hetzner CX22 (2 GB, no swap)
# 2026-05-19: pnpm install hangs forever, the BuildKit context dies. Auto-create
# a 4 GB swap file unless the operator opted out.
TOTAL_RAM_MB=$(free -m | awk '/^Mem:/ {print $2}')
CURRENT_SWAP_MB=$(free -m | awk '/^Swap:/ {print $2}')
ok "RAM: ${TOTAL_RAM_MB} MB · swap: ${CURRENT_SWAP_MB} MB"

if [[ "$TOTAL_RAM_MB" -lt 3500 && "$CURRENT_SWAP_MB" -lt 1000 ]]; then
  if [[ "${SKIP_SWAP:-0}" == "1" ]]; then
    warn "RAM=${TOTAL_RAM_MB} MB and swap is empty; Docker build will likely OOM."
    warn "SKIP_SWAP=1 was set, not creating swap. Build may hang or be killed."
  else
    SWAP_SIZE=${SWAP_SIZE_MB:-4096}
    log "Creating ${SWAP_SIZE} MB swap at /swapfile (small-RAM VPS insurance)"
    log "  (opt out with SKIP_SWAP=1 if you'd rather manage swap yourself)"
    # Re-run safe: a leftover /swapfile from a prior partial run may still be
    # ACTIVE swap, which makes dd/fallocate fail with "Text file busy". Disable
    # and remove it first so we can (re)create cleanly. Only /swapfile is
    # touched; any distro-default swap (e.g. /swap.img) is left alone.
    if [[ -e /swapfile ]]; then
      swapoff /swapfile 2>/dev/null || true
      rm -f /swapfile
    fi
    if ! fallocate -l "${SWAP_SIZE}M" /swapfile 2>/dev/null; then
      log "fallocate not supported on this FS, falling back to dd (slower)"
      dd if=/dev/zero of=/swapfile bs=1M count="${SWAP_SIZE}" status=none
    fi
    chmod 600 /swapfile
    mkswap /swapfile >/dev/null
    swapon /swapfile
    grep -q "^/swapfile" /etc/fstab || echo '/swapfile none swap sw 0 0' >> /etc/fstab
    sysctl -w vm.swappiness=10 >/dev/null
    ok "swap online: $(free -h | awk '/^Swap:/ {print $2}') (persisted via /etc/fstab)"
  fi
fi

# ───── 2a. OS upgrade (idempotent) ─────
# Apply pending security + package updates before installing anything heavy.
# Opt-in: dist-upgrade is intrusive on alpha (reboots kernel, restarts sshd).
# Pass DO_OS_UPGRADE=1 if you actually want it; default is now off.
if [[ "${DO_OS_UPGRADE:-0}" == "1" ]]; then
  log "Upgrading OS packages (apt-get update + dist-upgrade)"
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" update -y
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" dist-upgrade -y
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" autoremove -y
else
  # Even when skipping the full dist-upgrade, the apt package list still has
  # to be fresh: Ubuntu cloud images ship a stale cache from image-build day,
  # and `apt-get install <new package>` then fails with "Unable to locate
  # package" until the list is refreshed. Cheap (~3-5s), so always run it when
  # we're not doing the full upgrade.
  log "Refreshing apt package list"
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" update -y
fi

step "Firewall (ufw)"
# Order matters: allow SSH FIRST so we don't lock ourselves out, only then
# flip the defaults to deny + enable.
if [[ "${SKIP_FIREWALL:-0}" != "1" ]]; then
  if ! command -v ufw >/dev/null; then
    "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y ufw
  fi
  ufw allow 22/tcp                       >/dev/null 2>&1 || true
  # 80+443 always open: needed for Caddy TLS + ACME HTTP-01 challenges
  ufw allow 80/tcp                       >/dev/null 2>&1 || true
  ufw allow 443/tcp                      >/dev/null 2>&1 || true
  # In domain mode the SPA port stays internal - but note that what keeps it
  # internal is FRONTEND_BIND=127.0.0.1 (set further below), NOT this firewall:
  # ufw has no say over a docker-published port. Not opening it here only keeps
  # `ufw status` honest about what the firewall is actually doing.
  # In bare-IP / testing mode the browser hits the port directly, so allow it.
  if [[ -z "$PANEL_DOMAIN" ]]; then
    ufw allow "${FRONTEND_PORT}/tcp"     >/dev/null 2>&1 || true
  fi
  ufw default deny incoming  >/dev/null
  ufw default allow outgoing >/dev/null
  ufw --force enable         >/dev/null
  if [[ -n "$PANEL_DOMAIN" ]]; then
    ok "allowed 22, 80, 443; default deny incoming (domain mode)"
  else
    ok "allowed 22, 80, 443, ${FRONTEND_PORT}; default deny incoming (bare-IP mode)"
  fi
else
  ok "skipped (SKIP_FIREWALL=1)"
fi

step "Docker + Compose"
# We used to do `curl -fsSL https://get.docker.com | sh` (unpinned, run as
# root). A compromise of get.docker.com, or a TLS MITM at install time, gave
# an attacker root on every panel install. Now we use Docker's official apt
# repository: the gpg key fetch is still trust-on-first-use (same TOFU window
# as before), but every later `apt-get install` verifies the .deb against this
# key, so once the keyring is set even a compromised mirror can't ship rogue
# binaries.
if ! command -v docker >/dev/null; then
  log "Installing Docker via official apt-repo (signed-by /etc/apt/keyrings/docker.gpg)"
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y ca-certificates curl gnupg
  install -m 0755 -d /etc/apt/keyrings
  if [[ ! -s /etc/apt/keyrings/docker.gpg ]]; then
    curl -fsSL https://download.docker.com/linux/ubuntu/gpg \
      | gpg --dearmor -o /etc/apt/keyrings/docker.gpg
    chmod a+r /etc/apt/keyrings/docker.gpg
  fi
  printf 'deb [arch=%s signed-by=/etc/apt/keyrings/docker.gpg] https://download.docker.com/linux/ubuntu %s stable\n' \
    "$(dpkg --print-architecture)" \
    "$(. /etc/os-release && echo "$VERSION_CODENAME")" \
    > /etc/apt/sources.list.d/docker.list
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" update -y
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y \
    docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
fi
# Compose plugin should already be installed via docker-compose-plugin above,
# but legacy installs from get.docker.com may not have it.
if ! docker compose version >/dev/null 2>&1; then
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y docker-compose-plugin
fi
ok "$(docker --version | sed 's/Docker version //;s/, build.*//')"
ok "Compose $(docker compose version --short)"

# docker-compose.prod.yml uses `depends_on.<svc>.condition:
# service_completed_successfully` to gate on the migrate service. That
# condition landed in Docker Compose v2.20; older versions reject the compose
# file with a parse error like
#   "service_completed_successfully" is not a valid condition
# Ubuntu 22.04's apt-repo docker-compose-plugin shipped 2.17. Catch it up front
# so operators get a clear error, not a half-deployed stack.
COMPOSE_VER=$(docker compose version --short 2>/dev/null || echo "0.0.0")
COMPOSE_MAJOR=$(printf '%s' "$COMPOSE_VER" | cut -d. -f1)
COMPOSE_MINOR=$(printf '%s' "$COMPOSE_VER" | cut -d. -f2)
if [[ "$COMPOSE_MAJOR" -lt 2 ]] || { [[ "$COMPOSE_MAJOR" -eq 2 ]] && [[ "$COMPOSE_MINOR" -lt 20 ]]; }; then
  fail "Docker Compose ≥ 2.20.0 required (have $COMPOSE_VER). docker-compose.prod.yml uses 'service_completed_successfully' which older compose rejects. Upgrade docker-compose-plugin: apt-get install --only-upgrade docker-compose-plugin (after enabling Docker's apt repo per https://docs.docker.com/engine/install/)."
fi

step "Source checkout (${ICESLAB_REF})"
if [[ ! -d "$ICESLAB_DIR/.git" ]]; then
  log "Cloning $ICESLAB_REPO@$ICESLAB_REF into $ICESLAB_DIR"
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y git
  # Full clone (NOT --depth 1 / single-branch): a shallow single-branch clone
  # leaves origin/main and other tags unreachable, so later `deploy.sh` /
  # updates get stuck on the pinned tag with no way forward (detached-HEAD
  # trap, caught live 2026-06-10). The repo is tiny, so a full clone is cheap.
  git clone --branch "$ICESLAB_REF" "$ICESLAB_REPO" "$ICESLAB_DIR"
else
  log "Updating existing checkout at $ICESLAB_DIR"
  # Detect operator-edited working tree before nuking it. The installer
  # auto-runs `git reset --hard` on every re-run, which silently wipes
  # any in-place patches an operator applied to debug a node. Refuse
  # unless they explicitly pass FORCE_RESET=1.
  if ! git -C "$ICESLAB_DIR" diff --quiet HEAD -- 2>/dev/null ||
     ! git -C "$ICESLAB_DIR" diff --quiet --cached HEAD -- 2>/dev/null; then
    if [[ "${FORCE_RESET:-0}" != "1" ]]; then
      fail "Checkout at $ICESLAB_DIR has uncommitted changes. Re-run with FORCE_RESET=1 to discard them, or stash before retrying."
    fi
    log "FORCE_RESET=1: discarding local edits in $ICESLAB_DIR"
  fi
  # Fetch ALL branches + tags (not --depth 1 / single ref) so origin/main and
  # new release tags stay reachable for future updates.
  git -C "$ICESLAB_DIR" fetch origin '+refs/heads/*:refs/remotes/origin/*' --tags --prune
  git -C "$ICESLAB_DIR" checkout --force "$ICESLAB_REF"
  git -C "$ICESLAB_DIR" reset --hard "origin/$ICESLAB_REF" 2>/dev/null || true
fi

# GitHub tags are mutable: if the upstream repo or a maintainer token is
# compromised, an attacker can re-point v0.1.7 at a hostile commit. Operators
# who care can pin the expected commit SHA via ICESLAB_REF_SHA; we then verify
# the checkout matches and abort if the tag was re-pointed since that SHA was
# published.
if [[ -n "${ICESLAB_REF_SHA:-}" ]]; then
  actual_sha=$(git -C "$ICESLAB_DIR" rev-parse HEAD)
  if [[ "$actual_sha" != "$ICESLAB_REF_SHA" ]]; then
    fail "ICESLAB_REF_SHA mismatch: tag $ICESLAB_REF resolved to $actual_sha, expected $ICESLAB_REF_SHA. Tag may have been re-pointed upstream, aborting."
  fi
  ok "commit SHA verified ($actual_sha)"
fi
cd "$ICESLAB_DIR"

step "Configuration (.env.production)"
ENV_FILE="$ICESLAB_DIR/.env.production"
if [[ -f "$ENV_FILE" ]]; then
  ok ".env.production already exists, keeping current secrets"
else
  log "Generating with fresh secrets (openssl rand -hex)"
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y openssl >/dev/null 2>&1 || true
  PG_PASSWORD=$(openssl rand -hex 24)
  JWT_SECRET=$(openssl rand -hex 32)
  PUBLIC_IP=$(curl -fsSL https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')
  if [[ -n "$PANEL_DOMAIN" ]]; then
    CORS_ORIGIN_VAL=${CORS_ORIGIN:-https://${PANEL_DOMAIN}}
    PUBLIC_URL_VAL=${PUBLIC_URL:-https://${PANEL_DOMAIN}}
  else
    CORS_ORIGIN_VAL=${CORS_ORIGIN:-http://${PUBLIC_IP}:${FRONTEND_PORT}}
    PUBLIC_URL_VAL=${PUBLIC_URL:-http://${PUBLIC_IP}:${FRONTEND_PORT}}
  fi
  # Where the SPA port gets published. In domain mode Caddy proxies it from this
  # same machine, so loopback is enough - and loopback is the ONLY way to keep
  # it off the internet: docker publishes ports via DNAT in nat/PREROUTING,
  # which runs before ufw's filter chains, so the firewall cannot close them.
  # Until 2026-08-10 this was always 0.0.0.0, and the ufw step below told the
  # admin "default deny incoming" while the panel answered plain HTTP to the
  # whole internet on :8080.
  if [[ -z "${FRONTEND_BIND:-}" ]]; then
    if [[ -n "$PANEL_DOMAIN" ]]; then FRONTEND_BIND=127.0.0.1; else FRONTEND_BIND=0.0.0.0; fi
  fi
  # How many proxies in front of the backend add to X-Forwarded-For: the
  # frontend's nginx always; in domain mode the host Caddy too, and a
  # Cloudflare in front of it. One more than there are lets a client name any
  # address in that header and have the panel take it as theirs, so every
  # per-address limit (the sign-in one included) can be dodged with a new
  # value per request. Until A-008 this was 2 everywhere, which a bare-IP
  # panel did not have.
  # Domain mode is 3 with or without Cloudflare (A-009). Caddy keeps the
  # header only from Cloudflare's addresses (trusted_proxies, write_caddyfile)
  # and replaces it with the address it got the request from otherwise. So
  # behind Cloudflare the third hop is Cloudflare and the panel sees the
  # client; straight to the origin there are two, and the count past the end
  # of the chain stops at the address Caddy wrote. Either way a client cannot
  # choose what the panel takes as their address (checked live, 31.10).
  # An operator's own extra proxy sets TRUST_PROXY_HOPS for the install.
  if [[ -z "${TRUST_PROXY_HOPS:-}" ]]; then
    if [[ -n "$PANEL_DOMAIN" ]]; then TRUST_PROXY_HOPS=3; else TRUST_PROXY_HOPS=1; fi
  fi
  # The backend refuses to start on anything outside 0..8 (config.ts); say so
  # here, before the panel is half up.
  [[ "$TRUST_PROXY_HOPS" =~ ^[0-8]$ ]] || fail "TRUST_PROXY_HOPS must be a number from 0 to 8, got '$TRUST_PROXY_HOPS'"
  cat > "$ENV_FILE" <<EOF
# Generated by install-iceslab.sh on $(date -u +%Y-%m-%dT%H:%M:%SZ)
POSTGRES_USER=iceslab
POSTGRES_PASSWORD=${PG_PASSWORD}
POSTGRES_DB=iceslab

DATABASE_URL=postgres://iceslab:${PG_PASSWORD}@postgres:5432/iceslab
REDIS_URL=redis://redis:6379

JWT_SECRET=${JWT_SECRET}
JWT_EXPIRES_IN=24h
LOG_LEVEL=info

CORS_ORIGIN=${CORS_ORIGIN_VAL}
PUBLIC_URL=${PUBLIC_URL_VAL}
FRONTEND_PORT=${FRONTEND_PORT}
# Host address the SPA port is published on. Loopback behind a reverse proxy,
# 0.0.0.0 only when the browser must reach this port directly. The firewall
# cannot undo a wrong value here - see .env.production.example.
FRONTEND_BIND=${FRONTEND_BIND}

# ───── security & alerts ─────
# TRUST_PROXY_HOPS: proxies that add to X-Forwarded-For in front of the
# backend. 1 = the frontend's nginx alone (no domain). 3 = domain: nginx, the
# host Caddy and a Cloudflare if there is one (Caddy keeps the header only
# from Cloudflare's addresses). Higher = clients can spoof their address.
TRUST_PROXY_HOPS=${TRUST_PROXY_HOPS}

# Per-route rate limits + login lockout (defaults are fine for small panel).
RATE_LIMIT_SUB_PER_MIN=30
RATE_LIMIT_BOOTSTRAP_PER_MIN=10
RATE_LIMIT_HEARTBEAT_PER_MIN=120
LOGIN_LOCKOUT_FAILURES=10
LOGIN_LOCKOUT_DURATION_MIN=5
LOGIN_LOCKOUT_WINDOW_MIN=10

# ACME contact email auto-injected into Hysteria/Naive install commands.
# Leave empty to make the UI emit a placeholder admin fills manually.
ACME_DEFAULT_EMAIL=${ACME_DEFAULT_EMAIL}

# Telegram alerts (Tier-1). Empty = disabled, set both to enable. See
# .env.production.example for what fires.
TELEGRAM_BOT_TOKEN=
TELEGRAM_CHAT_ID=

# Geo-block /api/* by CF-IPCountry. Empty = disabled. Requires Cloudflare
# orange-cloud + CF-IPCountry header.
ADMIN_ALLOWED_COUNTRIES=

# Honeypot scanner-trap blacklist TTL (seconds).
HONEYPOT_BLACKLIST_TTL_SEC=3600

# Honey-user tripwire: tokens admin plants in suspicious places. Any hit
# on /sub/<honey> fires Telegram alert + IP blacklist. CSV. Empty = disabled.
HONEY_USER_TOKENS=
EOF
  chmod 600 "$ENV_FILE"
fi

step "Pre-pull base images"
# Pulling these in parallel before the build keeps the build stages from
# competing for bandwidth, steadies build time, and gives the operator visible
# progress instead of a silent first-run delay.
# Tags MUST match the Dockerfile ARGs / compose images, else the pre-pull
# caches an image the build never uses (we once had node:22-alpine vs the
# Dockerfile's 22.22-alpine, and golang:1.23 vs 1.22: both dead pulls).
log "Caching postgres:16-alpine, redis:7-alpine, nginx:1.27-alpine, node:22.22-alpine, golang:1.22-alpine"
docker pull postgres:16-alpine >/dev/null 2>&1 &
docker pull redis:7-alpine >/dev/null 2>&1 &
docker pull nginx:1.27-alpine >/dev/null 2>&1 &
docker pull node:22.22-alpine >/dev/null 2>&1 &
docker pull golang:1.22-alpine >/dev/null 2>&1 &
wait
ok "base images cached locally"

step "Build images (first run ≈ 5-10 min)"
# --progress=plain shows real-time build output instead of a collapsing summary.
# Critical for low-RAM VPS where operators can't tell stuck-vs-slow without it.
# COMPOSE_PARALLEL_LIMIT=1 forces backend and frontend to build sequentially,
# halving peak memory pressure (backend builder + frontend builder otherwise
# both run pnpm install at the same time = 2× RAM spike).
COMPOSE_PARALLEL_LIMIT=1 DOCKER_BUILDKIT=1 \
  docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" build --progress=plain

step "Database migrations"
if [[ "$legacy_gate_pending" == 1 ]]; then
  # Consume the one-shot rollback authorization only after any ref handover
  # and checkout have completed, immediately before the first legacy writer.
  # The SHA and inventory are deliberately re-read here: an early validation
  # must not authorize a different checkout later in this process.
  legacy_root=$(go_route_inventory_root) || { printf 'iceslab: ICESLAB_DIR and ICESLAB_LEGACY_DIR disagree after checkout.\n' >&2; exit 3; }
  go_route_cwd_matches "$legacy_root" || { printf 'iceslab: legacy root changed after checkout.\n' >&2; exit 3; }
  legacy_compose_root "$legacy_root" || { printf 'iceslab: canonical legacy compose root is incomplete after checkout.\n' >&2; exit 3; }
  go_root="${GO_INSTALL_ROOT:-/opt/${GO_PROJECT:-iceslab-go}}"
  go_writers_stopped "$go_root" "${GO_PROJECT:-iceslab-go}" || { printf 'iceslab: Go writers became active or cannot be inventoried before legacy migration.\n' >&2; exit 3; }
  legacy_source_sha=$(go_route_git_sha "$legacy_root") || { printf 'iceslab: legacy source SHA is not verifiable after checkout.\n' >&2; exit 3; }
  go_target_sha=$(cat "$go_root/installed" 2>/dev/null || true)
  legacy_writers_stopped "$legacy_root" || { printf 'iceslab: legacy writers are not stopped before rollback migration.\n' >&2; exit 3; }
  legacy_rollback_gate_valid "${LEGACY_ROLLBACK_GUARD:-}" "${GO_PROJECT:-iceslab-go}" "$legacy_source_sha" "$go_target_sha" || { printf 'iceslab: rollback gate changed or is not bound to this checkout.\n' >&2; exit 3; }
  go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || { printf 'iceslab: reverse route changed before rollback-gate consumption; no legacy writers started.\n' >&2; exit 3; }
  go_route_consume_gate "${LEGACY_ROLLBACK_GUARD:-}" legacy_rollback_gate_valid "${GO_PROJECT:-iceslab-go}" "$legacy_source_sha" "$go_target_sha" || { printf 'iceslab: rollback gate could not be consumed.\n' >&2; exit 3; }
  legacy_gate_pending=0
fi
go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || exit 3
docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" run --rm migrate

step "Launch stack + health check"
# Show the backend's own log when the stack refuses to come up. Without this the
# operator gets "container is unhealthy" plus a tail of THIS script's output,
# which says nothing about the cause: the reason is inside the container, and it
# is usually one line. Caught live 2026-08-10, where a single mistyped character
# in the ACME email failed config validation and the install ended in eleven
# minutes of build followed by a message naming nothing.
#
# Backend first, and the frontend, the only published port, after the first admin
# exists: a panel with no admin must never be reachable, or whoever gets there
# first owns it.
go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || exit 3
if ! docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" up -d backend; then
  printf '\n\033[1;31mThe stack did not come up. The backend says:\033[0m\n' >&2
  docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" logs --tail 30 backend >&2 || true
  printf '\n' >&2
  fail "docker compose up failed, see the backend log above"
fi
for i in $(seq 1 60); do
  # The answer into a variable first, never `| grep -q` (E33): under pipefail
  # grep leaving at the first match can kill the writer with SIGPIPE, and a
  # healthy backend then reads as "not yet".
  health=$(docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" exec -T backend \
       wget -qO- http://127.0.0.1:3000/health 2>/dev/null || true)
  if grep -q '"status":"ok"' <<<"$health"; then
    ok "backend healthy in ${i}s"
    break
  fi
  sleep 1
  if [[ $i -eq 60 ]]; then
    warn "Backend didn't reach /health within 60s. Its log:"
    docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" logs --tail 30 backend >&2 || true
    warn "Full log: docker compose -f $ICESLAB_DIR/docker-compose.prod.yml logs backend"
    fail "the backend is not healthy, so the panel port was not published"
  fi
done

first_admin_rc=0
bash "$ICESLAB_DIR/scripts/ops/first-admin.sh" || first_admin_rc=$?
case "$first_admin_rc" in
  0) FIRST_ADMIN_CREATED=1 ;;
  3) FIRST_ADMIN_CREATED=0 ;;
  *) fail "the first admin was not created, so the panel port was not published. Fix the cause above and run this installer again" ;;
esac

if ! docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" up -d; then
  printf '\n\033[1;31mThe frontend did not come up:\033[0m\n' >&2
  docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" logs --tail 30 frontend >&2 || true
  printf '\n' >&2
  fail "docker compose up failed, see the frontend log above"
fi

# write_caddyfile <path>: the host Caddy in front of the panel, for
# PANEL_DOMAIN, proxying to FRONTEND_PORT.
#
# Two access logs (A-267). The default one, /var/log/caddy/access.log, is what
# fail2ban reads (iceslab-auth-bf: /api/auth/login, iceslab-probe-bf: scanner
# paths). Ordinary requests and their HTTP redirects retain the full client
# address, method, URI and status. The paths that carry a secret in
# the URL, the subscription (SUB_PREFIX, default /sub), the public page data
# (/v1/subscriptions/<token>), the node bootstrap
# (/api/internal/bootstrap/<token>) and the two admin routes that take a
# subscription token in the path (/api/users/by-subscription-token/<token>,
# /api/settings/subscription/preview/<token>), go to their own log (log_name),
# where the token is replaced by <token> and the client's address is cut to
# its /24 (IPv6: /48). Neither jail matches those paths, so fail2ban loses
# nothing. Both loggers are named and every request is sent to one of them by
# path: with an unnamed `log` beside a named one, Caddy 2.11's adapter makes
# the LAST block the site's default logger, and the named one written last
# took every request, the login and the probes too (seen 26.10 in a local
# run: access.log stayed empty). The plain one is still last, so anything
# that skips routing lands there, not in the masked file.
# A prefix changed in .env.production later is followed by the next deploy.sh,
# which re-renders this file (refresh_host_caddyfile in scripts/ops/_lib.sh).
#
# ⚠ The same function, byte for byte, is in scripts/ops/_lib.sh: this
# installer runs curl-piped, without the rest of scripts/, so it cannot source
# it. bootstrap_checks_test.go holds the two copies to each other.
#
# Rotation is Caddy's own for `output file`: 100MiB per file, 10 files, 90
# days (https://caddyserver.com/docs/caddyfile/directives/log, roll_size /
# roll_keep / roll_keep_for). The masked log is smaller and keeps 7 days.
# The error logger is the global `log` option, include / exclude by namespace
# (https://caddyserver.com/docs/caddyfile/options#log); it stays on stderr,
# that is journald, where it was.
write_caddyfile() {
  local prefix="${SUB_PREFIX:-/sub}"
  # The backend's own rule for the prefix (config.ts): anything else and the
  # backend refuses to start, so falling back cannot hide a working setup.
  [[ "$prefix" =~ ^/[A-Za-z0-9_-]+$ ]] || prefix=/sub
  # Path routing normalizes the request, but the log filters see raw path
  # text. Replace the whole field when the path could change meaning under
  # normalization. Canonical paths keep their existing per-token masking.
  local secret="(/v1/subscriptions/|${prefix}/|/api/internal/bootstrap/|/api/internal/core-files/[a-f0-9]+/|/api/users/by-subscription-token/|/api/settings/subscription/preview/)[^/?#]+"
  local ambiguous='/(?:/[^?#]*|[^?#]*(?:[%\x5c]|[^!-~]|//)[^?#]*|(?:[^?#]*/)?[^/?#]*[.](?:/[^?#]*)?)'
  local tail='(?:[?#].*)?$'
  local authority='(?:[a-z][a-z0-9+.-]*://[^/?#]+)?'
  # RequestURI can contain a full request-target. Only origin-form may
  # retain diagnostic text. An entire unacceptable target becomes a mask.
  local non_origin='(?s:(?:[^/].*|/[^#]*#.*)?)$'
  local uri="(?:${non_origin}|${ambiguous}${tail}|${secret})"
  # Also hide rootless or scheme-relative links, which lack an unambiguous
  # path in isolation. A normal absolute URL keeps its authority.
  local reference="(?:${authority}${ambiguous}${tail}|[^/:?#]+(?:/[^?#]*)?${tail}|(${authority})${secret})"
  cat > "$1" <<EOF
# Caddy's error log (http.log.error, a failed upstream and the like) carries
# the request, uri and address included, into journald. Not silenced, the
# upstream's diagnostics are needed: taken out of the default logger and
# written by its own, with the same mask as the access log below.
{
  log default {
    exclude http.log.error
    format filter {
      wrap json
      request>uri regexp "(?i)^${uri}" "\${1}<token>"
      request>headers>Referer regexp "(?i)^${reference}" "\${1}\${2}<token>"
      resp_headers>Location regexp "(?i)^${reference}" "\${1}\${2}<token>"
    }
  }
  log iceslab_errors {
    include http.log.error
    format filter {
      wrap json
      request>uri regexp "(?i)^${uri}" "\${1}<token>"
      request>headers>Referer regexp "(?i)^${reference}" "\${1}\${2}<token>"
      resp_headers>Location regexp "(?i)^${reference}" "\${1}\${2}<token>"
      request>headers>X-Forwarded-For delete
      request>headers>Cf-Connecting-Ip delete
      request>headers>X-Real-Ip delete
      request>headers>Forwarded delete
      request>client_ip ip_mask 24 48
      request>remote_ip ip_mask 24 48
    }
  }
  # Cloudflare's addresses (A-009), from https://www.cloudflare.com/ips-v4 and
  # /ips-v6 as of 2026-10-31. A request from one of them keeps the
  # X-Forwarded-For Cloudflare sends, so the panel sees the client behind it;
  # from anywhere else Caddy replaces the header with the address it got the
  # request from. The list changes with this file: a deploy re-renders it.
  # trusted_proxies_strict (Caddy 2.8+) reads that header from the right, so
  # client_ip in the access log is the address Cloudflare appended, not the
  # leftmost one the client may have written itself. Without it Caddy took the
  # first untrusted address from the left, and fail2ban, which bans client_ip,
  # banned whatever a client put in the header (seen live 31.10).
  servers {
    trusted_proxies static 173.245.48.0/20 103.21.244.0/22 103.22.200.0/22 103.31.4.0/22 141.101.64.0/18 108.162.192.0/18 190.93.240.0/20 188.114.96.0/20 197.234.240.0/22 198.41.128.0/17 162.158.0.0/15 104.16.0.0/13 104.24.0.0/14 172.64.0.0/13 131.0.72.0/22 2400:cb00::/32 2606:4700::/32 2803:f800::/32 2405:b500::/32 2405:8100::/32 2a06:98c0::/29 2c0f:f248::/32
    trusted_proxies_strict
  }
}

${PANEL_DOMAIN}, http://${PANEL_DOMAIN} {
  log iceslab_secret_paths {
    output file /var/log/caddy/access-masked.log {
      roll_size 10MiB
      roll_keep 5
      roll_keep_for 168h
    }
    format filter {
      wrap json
      request>uri regexp "(?i)^${uri}" "\${1}<token>"
      request>headers>Referer regexp "(?i)^${reference}" "\${1}\${2}<token>"
      resp_headers>Location regexp "(?i)^${reference}" "\${1}\${2}<token>"
      request>headers>X-Forwarded-For delete
      request>headers>Cf-Connecting-Ip delete
      request>headers>X-Real-Ip delete
      request>headers>Forwarded delete
      request>client_ip ip_mask 24 48
      request>remote_ip ip_mask 24 48
    }
  }
  log iceslab_access {
    output file /var/log/caddy/access.log
    format filter {
      wrap json
      request>uri regexp "(?i)^${uri}" "\${1}<token>"
      request>headers>Referer regexp "(?i)^${reference}" "\${1}\${2}<token>"
      resp_headers>Location regexp "(?i)^${reference}" "\${1}\${2}<token>"
    }
  }
  @secret_paths path ${prefix}/* /api/internal/bootstrap/* /api/internal/core-files/* /api/users/by-subscription-token/* /api/settings/subscription/preview/* /v1/subscriptions/*
  @other_paths not path ${prefix}/* /api/internal/bootstrap/* /api/internal/core-files/* /api/users/by-subscription-token/* /api/settings/subscription/preview/* /v1/subscriptions/*
  @plain_http protocol http
  # Route the HTTP redirect through the same access logger as the HTTPS request.
  route {
    log_name @secret_paths iceslab_secret_paths
    log_name @other_paths iceslab_access
    redir @plain_http https://{http.request.host}{http.request.uri} 308
    reverse_proxy 127.0.0.1:${FRONTEND_PORT}
  }
}

# Anti-probing: bare-IP / unknown hostname requests on :443 get a silent 204
# so scanners can't fingerprint Iceslab.
:443 {
  tls internal
  respond 204
}
EOF
}

# prepare_caddy_logs <Caddyfile>: every `output file` the Caddyfile names is
# there and belongs to the user the caddy service runs as (User= of its unit,
# caddy by default), before Caddy loads the file. A log Caddy cannot open fails
# the whole reload. 26.10 on the stand: `caddy validate`, run as root, opened
# the new access-masked.log and left it root:root 0600, and the reload, running
# as caddy, got permission denied. The directory is made writable for that user
# too, because rotation (roll_size) renames files in it. Same text in
# scripts/ops/_lib.sh; apps/node/caddyfile_test.go holds the two together.
prepare_caddy_logs() {
  local u g f d
  u="$(systemctl show -p User --value caddy 2>/dev/null || true)"
  u="${u:-caddy}"
  id -u "$u" >/dev/null 2>&1 || return 0
  g="$(id -gn "$u")"
  while read -r f; do
    [[ -n "$f" ]] || continue
    d="$(dirname "$f")"
    [[ -d "$d" ]] || install -d -o "$u" -g "$g" -m 0750 "$d"
    if ! command -v runuser >/dev/null 2>&1 || ! runuser -u "$u" -- test -w "$d" 2>/dev/null; then
      chown "$u:$g" "$d"
    fi
    [[ -e "$f" ]] || install -o "$u" -g "$g" -m 0640 /dev/null "$f"
    chown "$u:$g" "$f"
  done < <(sed -nE 's/^[[:space:]]*output file ([^[:space:]{]+).*/\1/p' "$1")
}

if [[ -n "$PANEL_DOMAIN" ]]; then
  step "Caddy + TLS for ${PANEL_DOMAIN}"
  if ! command -v caddy >/dev/null; then
    "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y debian-keyring debian-archive-keyring apt-transport-https curl gnupg
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/gpg.key' \
      | gpg --dearmor -o /usr/share/keyrings/caddy-stable-archive-keyring.gpg
    curl -1sLf 'https://dl.cloudsmith.io/public/caddy/stable/debian.deb.txt' \
      > /etc/apt/sources.list.d/caddy-stable.list
    "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" update -y
    "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y caddy
  fi
  SUB_PREFIX="$(sed -n 's/^SUBSCRIPTION_PATH_PREFIX=//p' "$ENV_FILE" 2>/dev/null | tail -n 1 || true)"
  write_caddyfile /etc/caddy/Caddyfile
  # What we wrote, so deploy.sh can tell this file from one the operator has
  # edited since, and rewrite only the former.
  sha256sum /etc/caddy/Caddyfile | cut -d' ' -f1 > /etc/caddy/.iceslab-caddyfile.sha256
  prepare_caddy_logs /etc/caddy/Caddyfile
  systemctl enable --now caddy >/dev/null 2>&1 || true
  systemctl reload caddy || systemctl restart caddy
  ok "TLS will be issued by Let's Encrypt on first request"

  # Network-layer brute-force / probe defense. The Fastify rate limit +
  # per-(IP+username) lockout handle the request-level cases; fail2ban kicks in
  # earlier (drops packets at iptables/nft) so sustained bot traffic doesn't
  # cost us CPU/IO. Caveat: an iptables-level ban only works for direct
  # connections. Behind Cloudflare the log's client_ip is the client
  # (trusted_proxies + trusted_proxies_strict in write_caddyfile), so the ban
  # names the right address, but that client's requests reach this host from
  # Cloudflare's addresses, which the ban does not drop: it stops the same
  # client only when it comes straight to the origin. For CF deploys, add a CF
  # WAF rule as well (docs/SECURITY.md, TODO).
  step "fail2ban (auth brute-force + probe scanner jails)"
  "${APT_ENV[@]}" apt-get "${APT_OPTS[@]}" install -y fail2ban
  install -d -m 0755 /etc/fail2ban/filter.d /etc/fail2ban/jail.d
  cat > /etc/fail2ban/filter.d/iceslab-auth-bf.conf <<'EOF'
# Match 401/429 responses on /api/auth/login in Caddy's JSON access log.
# <HOST> binds to client_ip: behind Cloudflare the address Cloudflare
# appended to X-Forwarded-For (read from the right, trusted_proxies_strict),
# never one the client wrote; straight to the origin the header is not
# trusted and it is remote_ip. Order of "uri" vs "status" in JSON is stable
# inside one Caddy release; .* between them tolerates field reordering across
# versions.
[Definition]
failregex = "client_ip":"<HOST>".*"uri":"/api/auth/login".*"status":(401|429)
ignoreregex =
EOF
  cat > /etc/fail2ban/filter.d/iceslab-probe-bf.conf <<'EOF'
# Match obvious probe scanners. We do NOT serve WordPress / phpMyAdmin /
# .env / .git, so a single hit is high-signal: it's a scanner. 3-strike
# threshold lets a hand-typed mistype through.
[Definition]
failregex = "client_ip":"<HOST>".*"uri":"/(wp-login\.php|wp-admin|\.env|\.git/config|phpmyadmin|xmlrpc\.php)
ignoreregex =
EOF
  cat > /etc/fail2ban/jail.d/iceslab.local <<'EOF'
[iceslab-auth-bf]
enabled  = true
filter   = iceslab-auth-bf
logpath  = /var/log/caddy/access.log
maxretry = 10
findtime = 1h
bantime  = 24h
backend  = polling

[iceslab-probe-bf]
enabled  = true
filter   = iceslab-probe-bf
logpath  = /var/log/caddy/access.log
maxretry = 3
findtime = 1h
bantime  = 7d
backend  = polling
EOF
  systemctl enable --now fail2ban >/dev/null 2>&1 || true
  systemctl restart fail2ban
  ok "fail2ban active: iceslab-auth-bf (10/1h → 24h ban), iceslab-probe-bf (3/1h → 7d ban)"
fi

PUBLIC_IP=$(curl -fsSL https://api.ipify.org 2>/dev/null || hostname -I | awk '{print $1}')
if [[ -n "$PANEL_DOMAIN" ]]; then
  SPA_URL="https://${PANEL_DOMAIN}"
else
  SPA_URL="http://${PUBLIC_IP}:${FRONTEND_PORT}"
fi

# Final per-step duration (last step doesn't get one from the next step() call).
printf '\033[2m       step %d done in %s\033[0m\n' "$STEP_N" "$(elapsed_step)"

printf '\n'
printf '\033[1;32m──────────────────────────────────────────────────────────────\033[0m\n'
printf '\033[1;32m  ✓ Iceslab is up\033[0m  \033[2m(total %s)\033[0m\n' "$(elapsed_total)"
printf '\033[1;32m──────────────────────────────────────────────────────────────\033[0m\n'
printf '\n'
printf '  SPA          %s\n' "$SPA_URL"
printf '  Install dir  %s\n' "$ICESLAB_DIR"
printf '  Env file     %s  (chmod 600)\n' "$ENV_FILE"
printf '\n'
if [[ "$FIRST_ADMIN_CREATED" -eq 1 ]]; then
  printf '  Next:  open the SPA, sign in as admin. The password is in /root/iceslab-first-admin.txt\n'
  printf '         (chmod 600). Change it, then delete that file.\n'
else
  printf '  Next:  open the SPA and sign in. This panel already had an admin.\n'
fi
printf '\n'
if [[ -z "$PANEL_DOMAIN" ]]; then
  printf '\033[1;33m  ⚠  Plain HTTP on :%s, fine for testing, NOT for production.\033[0m\n' "$FRONTEND_PORT"
  printf '     For TLS: re-run with PANEL_DOMAIN=panel.example.com\n'
  printf '\n'
fi
printf '  Logs       cd %s && docker compose -f docker-compose.prod.yml --env-file .env.production logs -f\n' "$ICESLAB_DIR"
printf '  Restart    docker compose -f docker-compose.prod.yml --env-file .env.production restart backend\n'
printf '  Update     git pull && docker compose -f docker-compose.prod.yml --env-file .env.production up -d --build\n'
printf '\n'
