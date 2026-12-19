#!/usr/bin/env bash
# deploy.sh: full panel re-deploy
#
# Pulls latest code, applies new Prisma migrations, rebuilds all containers
# (--no-cache by default so an nginx.conf / dist / env change never lands on
# a stale layer), then prints status and a tail of the backend log so you can
# catch a startup error before tabbing away.
#
# Usage:
#   ./scripts/deploy.sh             # re-deploy (--no-cache default)
#   ./scripts/deploy.sh --cache     # skip --no-cache for a faster deploy when
#                                     you only changed code, not nginx.conf or
#                                     the Dockerfile
#   ./scripts/deploy.sh --cleanup   # also prune old images/build cache after
#                                     the rebuild lands
#   ./scripts/deploy.sh --caddy-only  # only the host Caddy step (5), nothing
#                                     synced, built or restarted
#
# Run from the panel project root (where docker-compose.prod.yml lives).

set -euo pipefail

ops_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
source "$ops_dir/go-route.sh"
if [[ $ops_dir =~ ^/opt/(iceslab-go(-[a-z0-9]+)*)/src/scripts/ops$ ]]; then
    export GO_PROJECT=${BASH_REMATCH[1]}
    exec bash "$ops_dir/deploy-go.sh" "$@"
fi

project=${GO_PROJECT:-iceslab-go}
go_root="${GO_INSTALL_ROOT:-/opt/$project}"
legacy_root=$(go_route_inventory_root) || { printf 'iceslab: ICESLAB_DIR and ICESLAB_LEGACY_DIR disagree.\n' >&2; exit 3; }
cutover_lock=$(go_route_lock_path)
exec 8>"$cutover_lock"
flock -n 8 || { printf 'iceslab: another Iceslab cutover is running.\n' >&2; exit 3; }
route_state=$(go_route_state "$go_root" "$legacy_root")
if [[ "$route_state" == legacy ]]; then
    go_route_require_legacy_compatibility "$go_root" "$legacy_root" "$route_state" || exit 3
fi
if [[ "$route_state" == go ]]; then
    printf 'iceslab: direct legacy deploy entrypoint is blocked while Go is installed.\n' >&2
    printf 'Use scripts/iceslab.sh deploy or deploy-go for the Go path.\n' >&2
    exit 3
fi
if [[ "$route_state" == legacy && ${ICESLAB_LEGACY_DEPLOY:-0} != 1 ]]; then
    printf 'iceslab: legacy installation detected at %s; refusing implicit legacy deploy.\n' "$legacy_root" >&2
    printf 'Use scripts/iceslab.sh legacy-deploy only for an approved rollback after schema/backup/writer checks.\n' >&2
    exit 3
fi
legacy_gate=''
legacy_source_sha=''
go_target_sha=''
if [[ "$route_state" == legacy && ${ICESLAB_LEGACY_DEPLOY:-0} == 1 ]] &&
    { go_install_present "$go_root" || go_install_partial "$go_root"; }; then
    go_recovery_pending "$go_root" && { printf 'iceslab: unfinished Go recovery is pending; complete the explicit recovery path first.\n' >&2; exit 3; }
    go_route_cwd_matches "$legacy_root" || { printf 'iceslab: legacy root does not match the current compose working directory.\n' >&2; exit 3; }
    legacy_compose_root "$legacy_root" || { printf 'iceslab: legacy compose root is incomplete.\n' >&2; exit 3; }
    legacy_writers_stopped "$legacy_root" || { printf 'iceslab: legacy writers are not stopped for rollback.\n' >&2; exit 3; }
    go_writers_stopped "$go_root" "$project" || { printf 'iceslab: Go writers are not stopped or cannot be inventoried for rollback.\n' >&2; exit 3; }
    legacy_gate=${LEGACY_ROLLBACK_GUARD:-}
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || { printf 'iceslab: legacy source SHA is not verifiable.\n' >&2; exit 3; }
    go_target_sha=$(cat "$go_root/installed" 2>/dev/null || true)
    legacy_rollback_gate_valid "$legacy_gate" "$project" "$legacy_source_sha" "$go_target_sha" || {
        printf 'iceslab: Go/partial-Go and legacy installations coexist; rollback requires a fresh go-to-legacy gate.\n' >&2
        exit 3
    }
fi
if [[ "$route_state" == clean ]]; then
    printf 'iceslab: no completed Go installation found; use scripts/install-go.sh.\n' >&2
    exit 2
fi
if [[ "$route_state" == go-incomplete ]]; then
    printf 'iceslab: incomplete Go installation at %s; refusing legacy deploy.\n' "$go_root" >&2
    exit 3
fi

LIB_PREFIX="deploy"
# shellcheck source=_lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/_lib.sh"
trap 'on_err $LINENO' ERR

# This script and its library as they are now, before step 1 can replace
# them on disk: see reexec_if_updated in _lib.sh. Absolute, because
# require_compose_root may cd.
DEPLOY_SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
DEPLOY_SELF_SUM="$(deploy_self_sum "$DEPLOY_SELF")"

# ───── Args ─────
CLEANUP_AFTER=0
NO_CACHE=1   # default on: ~30s cost buys "what I see is what shipped"
CADDY_ONLY=0
for arg in "$@"; do
    case "$arg" in
        --cleanup|--prune) CLEANUP_AFTER=1 ;;
        --cache)           NO_CACHE=0 ;;
        --no-cache)        NO_CACHE=1 ;;
        --caddy-only)      CADDY_ONLY=1 ;;
        -h|--help)
            sed -n '2,20p' "$0" | sed 's/^# \?//'
            exit 0
            ;;
        *)
            log_err "unknown arg: $arg"
            exit 2
            ;;
    esac
done

COMPOSE_FILE="docker-compose.prod.yml"
ENV_FILE=".env.production"
require_compose_root

# --caddy-only: the host Caddy step and nothing else. For a panel updated by a
# deploy.sh from before this step existed (v0.2.1 and older): that run swaps
# the files but goes on with its own old copy, so step 5 never runs, and this
# is the way to run it without a second full rebuild.
if [[ $CADDY_ONLY -eq 1 ]]; then
    STEP_TOTAL=1
    step 1 "host Caddy"
    refresh_host_caddyfile
    step_done
    exit 0
fi

# ───── Safety: snapshot the secrets file before touching anything ─────
# .env.production is the only copy of JWT_SECRET, POSTGRES_PASSWORD and the
# node mTLS CA on this host. A bad edit or git op could wipe it, taking every
# node's trust and every admin session with it. Keep a ring of timestamped
# copies (last 5) next to it. cp -p preserves the 600 perms. Not again in the
# run reexec_if_updated starts: the first one has just made the copy.
if [[ -f "$ENV_FILE" && "${ICESLAB_DEPLOY_REEXEC:-0}" != 1 ]]; then
    cp -p "$ENV_FILE" "${ENV_FILE}.bak.$(date +%Y%m%d-%H%M%S)"
    ls -1t "${ENV_FILE}".bak.* 2>/dev/null | tail -n +6 | xargs -r rm -f
    log_info "backed up ${ENV_FILE} (keeping last 5)"
fi

DC=(docker compose -f "$COMPOSE_FILE" --env-file "$ENV_FILE")
STEP_TOTAL=6

# ───── Step 1: sync source to ICESLAB_REF ─────
# Honors ICESLAB_REF (branch like `main`, or pinned tag like v0.1.4); defaults
# to the current branch. See git_sync_to_ref in _lib.sh for why this replaced a
# bare `git pull` (the tag-pinned detached-HEAD silent-no-op trap).
if [[ "${ICESLAB_DEPLOY_REEXEC:-0}" == 1 ]]; then
    # The previous copy of this script synced and handed over to this one.
    SHA_AFTER=$(git_short_sha)
    step 1 "sync source (done before the hand-over: ${SHA_BEFORE:-?} -> ${SHA_AFTER})"
    step_done
else
    step 1 "sync source (ICESLAB_REF=${ICESLAB_REF:-auto: branch or main})"
    git_sync_to_ref
    if [[ "$SHA_BEFORE" == "$SHA_AFTER" ]]; then
        log_info "  ${SYNC_TARGET}: no new commits, re-deploying ${SHA_AFTER}"
    else
        log_info "  ${SYNC_TARGET}: ${SHA_BEFORE} -> ${SHA_AFTER}"
    fi
    step_done
    # The sync may have replaced this script or _lib.sh. bash goes on with
    # the copy it already read, so the new steps would not run until the next
    # deploy (26.10 on the stand: step 5 skipped after a v0.2.1-era update).
    reexec_if_updated "$DEPLOY_SELF_SUM" "$DEPLOY_SELF" "$@"
fi

# Consume the one-shot rollback capability only after the possible source
# re-exec. Otherwise the first copy could spend it and hand the new copy a
# stale/missing capability before any writer is launched.
if [[ -n "$legacy_gate" ]]; then
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || {
        printf 'iceslab: legacy source SHA is not verifiable after sync/reexec.\n' >&2
        exit 3
    }
    legacy_writers_stopped "$legacy_root" || {
        printf 'iceslab: legacy writers or migrate became active before legacy writer start.\n' >&2
        exit 3
    }
    legacy_rollback_gate_valid "$legacy_gate" "$project" "$legacy_source_sha" "$go_target_sha" || {
        printf 'iceslab: rollback gate no longer matches the post-sync source SHA.\n' >&2
        exit 3
    }
    go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || {
        printf 'iceslab: reverse route changed before rollback-gate consumption; no legacy writers started.\n' >&2
        exit 3
    }
    go_route_consume_gate "$legacy_gate" legacy_rollback_gate_valid "$project" "$legacy_source_sha" "$go_target_sha" || {
        printf 'iceslab: rollback gate could not be consumed; no legacy writers started.\n' >&2
        exit 3
    }
fi

# ───── Step 2: rebuild (BEFORE migrate) ─────
# Build first. The migrate one-shot below runs the same iceslab-backend:latest
# image, so the migration files baked into it must already be the new ones.
# If migrate ran first against the previous image, a deploy that adds a
# migration would skip it and the fresh backend would boot on an un-migrated
# DB. So: build, then migrate.
go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || exit 3
if [[ $NO_CACHE -eq 1 ]]; then
    step 2 "rebuild backend + frontend (--no-cache)"
    # retry: the build pulls base images + npm/prisma engine over the network,
    # which flakes with transient ECONNRESET/ETIMEDOUT (caught live). 3 attempts
    # turn a blip into a slower deploy instead of a failed one.
    retry 3 "${DC[@]}" build --no-cache backend frontend
else
    step 2 "rebuild backend + frontend (cached)"
    retry 3 "${DC[@]}" build backend frontend
fi
step_done

# ───── Step 3: prisma migrate deploy ─────
step 3 "prisma migrate deploy"
# Bring postgres up first: some compose backends (notably podman's docker shim)
# don't reliably attach `run --rm` containers to the project network, which
# makes postgres:5432 unresolvable. Starting postgres first and using
# `up --abort-on-container-exit` for the one-shot migrate sidesteps that.
# Runs the image built in step 2, so new migrations are present.
go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || exit 3
"${DC[@]}" up -d postgres
# Wait for postgres to accept connections before the one-shot migrate; a cold
# start otherwise races and migrate fails with a confusing "connection refused".
for _i in $(seq 1 30); do
    if "${DC[@]}" exec -T postgres pg_isready -q 2>/dev/null; then break; fi
    if [[ $_i -eq 30 ]]; then log_warn "postgres not ready after 30s; running migrate anyway"; fi
    sleep 1
done
go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || {
    printf 'iceslab: reverse route changed while waiting for postgres; no migrate or legacy writers started.\n' >&2
    exit 3
}
# migrate runs ONCE (no retry): success = migrations applied; a non-zero here is
# a real migration/SQL error (shown inline above), not a transient blip.
"${DC[@]}" up --abort-on-container-exit --exit-code-from migrate migrate
"${DC[@]}" rm -fsv migrate >/dev/null 2>&1 || true
step_done

# ───── Step 4: restart all services ─────
step 4 "restart all services"
go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || exit 3
"${DC[@]}" up -d --build
step_done

# ───── Step 5: the host Caddy's file ─────
# The installer writes /etc/caddy/Caddyfile once; without this step a fix to
# it never reaches an installed panel (A-267: the masked logs, so Caddy stops
# writing subscription tokens into access.log). Rewritten only while it is
# still the file we wrote, then `systemctl reload caddy`; an edited one is
# named and left alone. No host Caddy (bare-IP install): nothing to do.
step 5 "host Caddy"
refresh_host_caddyfile
step_done

# ───── Step 6: status + backend tail ─────
step 6 "status + backend tail"
"${DC[@]}" ps
echo
log_info "backend tail (last 30 lines):"
"${DC[@]}" logs --tail=30 backend || true
step_done

# ───── Optional cleanup ─────
if [[ $CLEANUP_AFTER -eq 1 ]]; then
    echo
    log_info "running cleanup"
    SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
    bash "$SCRIPT_DIR/cleanup.sh"
fi

echo
log_ok "deploy complete in $(elapsed_total), now serving ${SHA_AFTER}"
