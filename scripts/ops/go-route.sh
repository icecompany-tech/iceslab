#!/usr/bin/env bash
# Sourcing this file has no side effects. Callers explicitly request local
# image inspection or installation state before acting.

# Use a build-only overlay so older Dockerfiles need no new build args.
# These labels bind the local artifact to a checkout and role, not a signature.
go_build_overlay() {
    local service=$1 revision=$2
    [[ $revision =~ ^[0-9a-f]{40}$ && $service =~ ^(migrate|frontend|sub)$ ]] || return 1
    printf '{"services":{"%s":{"build":{"labels":{"org.opencontainers.image.revision":"%s","io.iceslab.service":"%s"}}}}}\n' "$service" "$revision" "$service"
}

# Inspect ID and both labels in one read of the tag.
go_local_image_id() {
    local ref=$1 service=$2 revision=$3 row id
    row=$(docker image inspect --format '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "io.iceslab.service"}}' "$ref") || return 1
    id=${row%% *}
    [[ $id =~ ^sha256:[0-9a-f]{64}$ && $row == "$id $revision $service" ]] || return 1
    printf '%s\n' "$id"
}

go_install_present() {
    local root=${1:?go install root}
    [[ -d "$root/src" && -f "$root/installed" && -f "$root/go.env" ]]
}

go_install_partial() {
    local root=${1:?go install root}
    [[ -e "$root/src" || -e "$root/installed" || -e "$root/go.env" ]] && ! go_install_present "$root"
}

go_only_checkout() {
    local root=${1:?checkout root}
    [[ -f "$root/docker-compose.go.yml" && -f "$root/apps/panel/Dockerfile" &&
        ! -d "$root/apps/panel-backend" && ! -d "$root/apps/panel-frontend" ]]
}

legacy_install_present() {
    local root=${1:?legacy install root}
    [[ -f "$root/.env.production" ]] ||
        [[ -f "$root/docker-compose.prod.yml" && -d "$root/apps/panel-backend" ]]
}

go_route_inventory_root() {
    local primary=${ICESLAB_DIR:-} legacy=${ICESLAB_LEGACY_DIR:-}
    local root
    [[ -z "$primary" || -z "$legacy" || "$primary" == "$legacy" ]] || return 1
    root=${legacy:-${primary:-/opt/iceslab}}
    [[ "$root" = /* ]] || return 1
    printf '%s\n' "$root"
}

legacy_compose_root() {
    local root=${1:?legacy install root}
    [[ -f "$root/docker-compose.prod.yml" && -f "$root/.env.production" && -d "$root/apps/panel-backend" ]]
}

go_route_cwd_matches() {
    local root=${1:?legacy install root} cwd
    cwd=$(pwd -P) || return 1
    [[ "$cwd" == "$root" || "$cwd" == "$root/"* ]]
}

go_route_git_sha() {
    local root=${1:?checkout root} sha
    sha=$(git -C "$root" rev-parse --verify HEAD 2>/dev/null) || return 1
    [[ "$sha" =~ ^[0-9a-f]{40}$ ]] || return 1
    printf '%s\n' "$sha"
}

legacy_writers_stopped() {
    local root=${1:?legacy install root} running
    legacy_compose_root "$root" || return 1
    command -v docker >/dev/null 2>&1 || return 1
    if ! running=$(docker compose --project-directory "$root" -f "$root/docker-compose.prod.yml" --env-file "$root/.env.production" ps -q --status running backend migrate 2>/dev/null); then
        return 1
    fi
    [[ -z "$running" ]]
}

go_writers_stopped() {
    local root=${1:?go install root} project=${2:?go project} running
    [[ -f "$root/go.env" && -f "$root/src/docker-compose.go.yml" ]] || return 1
    command -v docker >/dev/null 2>&1 || return 1
    if ! running=$(docker compose -p "$project" --project-directory "$root/src" --env-file "$root/go.env" -f "$root/src/docker-compose.go.yml" ps -q --status running api sub frontend memberships scheduler geo notifications migrate 2>/dev/null); then
        return 1
    fi
    [[ -z "$running" ]]
}

go_recovery_pending() {
    local root=${1:?go install root} marker
    [[ ! -L "$root" ]] || return 0
    [[ -e "$root" ]] || return 1
    [[ -d "$root" ]] || return 0

    # An unsafe path or an unsuccessful scan blocks recovery like a marker.
    marker=$(
        cd -- "$root" >/dev/null &&
            find . -mindepth 1 -maxdepth 3 \
                \( ! -path ./rollback ! -path './rollback/*' \) -prune -o \
                \( -type l -o -path ./rollback ! -type d -o -path './rollback/*/rollback-required' \) \
                -print -quit
    ) 2>/dev/null || return 0
    [[ -n "$marker" ]]
}

go_route_lock_path() {
    printf '%s\n' "${ICESLAB_CUTOVER_LOCK:-/opt/iceslab-cutover.lock}"
}

# Re-read the route while the common cutover lock is held. A clean legacy
# observation is not authorization to start reverse writers: Go may appear
# after the first inventory or during source synchronization.
go_route_require_legacy_compatibility() {
    local go_root=${1:?go install root}
    local legacy_root=${2:?legacy install root}
    local expected_state=${3:-legacy} current_state
    current_state=$(go_route_state "$go_root" "$legacy_root") || {
        printf 'iceslab: cannot re-inventory route before legacy startup; refusing reverse operation.\n' >&2
        return 1
    }
    if [[ "$current_state" != "$expected_state" ]]; then
        printf 'iceslab: route changed from %s to %s before legacy startup; refusing reverse operation.\n' "$expected_state" "$current_state" >&2
        return 1
    fi
    if go_install_present "$go_root" || go_install_partial "$go_root"; then
        printf 'iceslab: Go→legacy compatibility verifier is unavailable; refusing legacy writers, migrate, and rollback-gate consumption.\n' >&2
        printf 'iceslab: leave recovery pending and complete the approved live compatibility check before reverse startup.\n' >&2
        return 1
    fi
    return 0
}

# legacy = legacy detected, go = complete Go install, go-incomplete = partial
# Go install, clean = neither install exists. Legacy intentionally wins when
# both roots exist: coexistence is a cutover state, never an automatic route.
go_route_state() {
    local go_root=${1:?go install root}
    local legacy_root=${2:?legacy install root}
    # A legacy marker under the installed src is ambiguous even if ignored
    # legacy build artifacts remain. Also reject a separate Go-only legacy root.
    if [[ -e "$go_root/src/.env.production" || -L "$go_root/src/.env.production" ]] ||
        { [[ -e "$legacy_root/.env.production" || -L "$legacy_root/.env.production" ]] &&
            go_only_checkout "$legacy_root"; }; then
        printf 'iceslab: ambiguous legacy inventory in a Go checkout; verify the separate legacy root.\n' >&2
        return 3
    fi
    if legacy_install_present "$legacy_root"; then
        printf '%s\n' legacy
        return
    fi
    if go_install_present "$go_root"; then
        printf '%s\n' go
    elif go_install_partial "$go_root"; then
        printf '%s\n' go-incomplete
    else
        printf '%s\n' clean
    fi
}

go_route_field() {
    local gate=${1:?gate} key=${2:?field} count value
    count=$(awk -F= -v key="$key" '$1 == key { count++ } END { print count + 0 }' "$gate") || return 1
    [[ "$count" == 1 ]] || return 1
    value=$(awk -F= -v key="$key" '$1 == key { print substr($0, index($0, "=") + 1); exit }' "$gate") || return 1
    [[ -n "$value" ]] || return 1
    printf '%s\n' "$value"
}

go_cutover_gate_valid() {
    local gate=${1:-} project=${2:-} source_sha=${3:-} target_sha=${4:-}
    [[ $source_sha =~ ^[0-9a-f]{40}$ && $target_sha =~ ^[0-9a-f]{40}$ ]] || return 1
    [[ -n "$gate" && -f "$gate" ]] || return 1
    [[ "$(go_route_field "$gate" direction)" == legacy-to-go ]] || return 1
    [[ "$(go_route_field "$gate" project)" == "$project" ]] || return 1
    [[ "$(go_route_field "$gate" source-sha)" == "$source_sha" ]] || return 1
    [[ "$(go_route_field "$gate" target-sha)" == "$target_sha" ]] || return 1
    grep -Fxq 'go-writers-authorized' "$gate" || return 1
    local marker
    for marker in schema-verified backup-verified writers-stopped; do
        grep -Fxq "$marker" "$gate" || return 1
    done
    go_route_backup_valid "$gate"
}

legacy_rollback_gate_valid() {
    # The fields still bind the legacy checkout first and the installed Go checkout second.
    local gate=${1:-} project=${2:-} source_sha=${3:-} target_sha=${4:-}
    [[ $source_sha =~ ^[0-9a-f]{40}$ && $target_sha =~ ^[0-9a-f]{40}$ ]] || return 1
    [[ -n "$gate" && -f "$gate" ]] || return 1
    [[ "$(go_route_field "$gate" direction)" == go-to-legacy ]] || return 1
    [[ "$(go_route_field "$gate" project)" == "$project" ]] || return 1
    [[ "$(go_route_field "$gate" source-sha)" == "$source_sha" ]] || return 1
    [[ "$(go_route_field "$gate" target-sha)" == "$target_sha" ]] || return 1
    grep -Fxq 'legacy-writers-authorized' "$gate" || return 1
    grep -Fxq 'go-writers-stopped' "$gate" || return 1
    local marker
    for marker in schema-verified backup-verified writers-stopped; do
        grep -Fxq "$marker" "$gate" || return 1
    done
    go_route_backup_valid "$gate"
}

go_route_backup_valid() {
    local gate=${1:?gate} path expected actual
    path=$(awk -F= '$1 == "backup-path" { print $2; exit }' "$gate")
    expected=$(awk -F= '$1 == "backup-sha256" { print $2; exit }' "$gate")
    [[ "$path" = /* && "$expected" =~ ^[[:xdigit:]]{64}$ && -f "$path" ]] || return 1
    actual=$(sha256sum -- "$path" | awk '{print $1}')
    [[ "$actual" == "$expected" ]]
}

# Gates are one-shot capabilities. Removing the validated file prevents an
# old acceptance mark from being reused after the other stack becomes active.
go_route_consume_gate() {
    local gate=${1:-} validator=${2:-}
    [[ -n "$gate" && -n "$validator" ]] || return 1
    "$validator" "$gate" "${@:3}" && rm -f -- "$gate"
}

if [[ "${BASH_SOURCE[0]}" == "$0" ]]; then
    set -Eeuo pipefail
    if [[ $# -ne 3 || "$1" != route ]]; then
        printf 'usage: %s route GO_INSTALL_ROOT LEGACY_INSTALL_ROOT\n' "$0" >&2
        exit 2
    fi
    go_route_state "$2" "$3"
fi
