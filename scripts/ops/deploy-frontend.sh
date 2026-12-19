#!/usr/bin/env bash
# deploy-frontend.sh: fast path for SPA-only changes.
#
# Skips Prisma migrate + backend rebuild. Use when you only edited files
# under apps/panel-web/. --no-cache is ON by default: the Vite bundle
# is content-hashed, but the COPY layer occasionally gets a Docker cache hit
# that lands a stale dist/ in the image. Roughly 30s slower, but what you see
# is what shipped.
#
# Usage:
#   ./scripts/deploy-frontend.sh           # default --no-cache
#   ./scripts/deploy-frontend.sh --cache   # use Docker layer cache (faster,
#                                            occasionally stale; only when you
#                                            trust the diff)

set -euo pipefail

ops_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
source "$ops_dir/go-route.sh"
go_root="${GO_INSTALL_ROOT:-/opt/${GO_PROJECT:-iceslab-go}}"
legacy_root=$(go_route_inventory_root) || { printf 'iceslab: ICESLAB_DIR and ICESLAB_LEGACY_DIR disagree.\n' >&2; exit 3; }
cutover_lock=$(go_route_lock_path)
exec 8>"$cutover_lock"
flock -n 8 || { printf 'iceslab: another Iceslab cutover is running.\n' >&2; exit 3; }
route_state=$(go_route_state "$go_root" "$legacy_root")
if [[ "$route_state" == legacy ]]; then
    go_route_require_legacy_compatibility "$go_root" "$legacy_root" "$route_state" || exit 3
fi
[[ "$route_state" == legacy ]] || { printf 'iceslab: direct legacy frontend deploy is blocked without a detected legacy inventory.\n' >&2; exit 3; }
[[ ${ICESLAB_LEGACY_DEPLOY:-0} == 1 ]] || { printf 'iceslab: use an explicit legacy-deploy-frontend action.\n' >&2; exit 3; }
go_route_cwd_matches "$legacy_root" || { printf 'iceslab: legacy root does not match the current compose working directory.\n' >&2; exit 3; }
legacy_compose_root "$legacy_root" || { printf 'iceslab: legacy compose root is incomplete.\n' >&2; exit 3; }
legacy_source_sha=''
go_target_sha=''
if go_install_present "$go_root" || go_install_partial "$go_root"; then
    go_recovery_pending "$go_root" && { printf 'iceslab: unfinished Go recovery is pending; complete the explicit recovery path first.\n' >&2; exit 3; }
    legacy_writers_stopped "$legacy_root" || { printf 'iceslab: legacy writers are not stopped for rollback.\n' >&2; exit 3; }
    go_writers_stopped "$go_root" "${GO_PROJECT:-iceslab-go}" || { printf 'iceslab: Go writers are not stopped or cannot be inventoried for rollback.\n' >&2; exit 3; }
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || { printf 'iceslab: legacy source SHA is not verifiable.\n' >&2; exit 3; }
    go_target_sha=$(cat "$go_root/installed" 2>/dev/null || true)
    legacy_rollback_gate_valid "${LEGACY_ROLLBACK_GUARD:-}" "${GO_PROJECT:-iceslab-go}" "$legacy_source_sha" "$go_target_sha" || { printf 'iceslab: rollback gate is not bound to this project, source/target SHA or backup.\n' >&2; exit 3; }
fi

LIB_PREFIX="deploy-fe"
# shellcheck source=_lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/_lib.sh"
trap 'on_err $LINENO' ERR

# This script and its library before step 1 can replace them on disk: see
# reexec_if_updated in _lib.sh (A-272). Absolute, because require_compose_root
# may cd.
DEPLOY_SELF="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")"
DEPLOY_SELF_SUM="$(deploy_self_sum "$DEPLOY_SELF")"

# ───── Args ─────
NO_CACHE=1
for arg in "$@"; do
    case "$arg" in
        --no-cache|--fresh) NO_CACHE=1 ;;
        --cache)            NO_CACHE=0 ;;
        -h|--help)
            sed -n '2,15p' "$0" | sed 's/^# \?//'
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

DC=(docker compose -f "$COMPOSE_FILE" --env-file "$ENV_FILE")
STEP_TOTAL=3

# ───── Step 1: sync source to ICESLAB_REF ─────
# Honors ICESLAB_REF (branch or pinned tag); defaults to the current branch.
# git_sync_to_ref in _lib.sh avoids the detached-HEAD trap that bare `git pull` hits.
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
    # The sync may have replaced this script or _lib.sh; bash would go on
    # with the copy it already read (A-272, see deploy.sh).
    reexec_if_updated "$DEPLOY_SELF_SUM" "$DEPLOY_SELF" "$@"
fi

if [[ -n "${LEGACY_ROLLBACK_GUARD:-}" ]]; then
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || { printf 'iceslab: legacy source SHA is not verifiable after sync/reexec.\n' >&2; exit 3; }
    legacy_writers_stopped "$legacy_root" || { printf 'iceslab: legacy writers or migrate became active before legacy writer start.\n' >&2; exit 3; }
    legacy_rollback_gate_valid "$LEGACY_ROLLBACK_GUARD" "${GO_PROJECT:-iceslab-go}" "$legacy_source_sha" "$go_target_sha" || { printf 'iceslab: rollback gate no longer matches the post-sync source SHA.\n' >&2; exit 3; }
    go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || { printf 'iceslab: reverse route changed before rollback-gate consumption; no legacy writers started.\n' >&2; exit 3; }
    go_route_consume_gate "$LEGACY_ROLLBACK_GUARD" legacy_rollback_gate_valid "${GO_PROJECT:-iceslab-go}" "$legacy_source_sha" "$go_target_sha" || { printf 'iceslab: rollback gate could not be consumed; no legacy writers started.\n' >&2; exit 3; }
fi

# ───── Step 2: rebuild frontend ─────
go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || exit 3
if [[ $NO_CACHE -eq 1 ]]; then
    step 2 "rebuild frontend (--no-cache)"
    retry 3 "${DC[@]}" build --no-cache frontend
    go_route_require_legacy_compatibility "$go_root" "$legacy_root" legacy || exit 3
    "${DC[@]}" up -d frontend
else
    step 2 "rebuild + restart frontend (cached)"
    retry 3 "${DC[@]}" up -d --build frontend
fi
step_done

# ───── Step 3: status ─────
step 3 "status"
"${DC[@]}" ps frontend
step_done

echo
log_ok "frontend deploy complete in $(elapsed_total), now serving ${SHA_AFTER}"
