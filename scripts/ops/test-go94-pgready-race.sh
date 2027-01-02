#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
mock_bin="$root/scripts/ops/go94-test/bin"

fail() { printf 'FAIL %s\n' "$*" >&2; exit 1; }
preflight_mocks() {
    local name path resolved
    for name in docker git flock; do
        path="$mock_bin/$name"
        [[ -f "$path" && ! -L "$path" && -x "$path" ]] || fail "mock $name must be a regular executable"
        hash -r
        resolved=$(PATH="$mock_bin:$PATH" command -v "$name" || true)
        [[ "$resolved" == "$path" ]] || fail "PATH escaped mock $name: $resolved"
    done
}
preflight_mocks

audit="$root/audit/go94"
logs="$audit/logs"
mkdir -p "$logs"
work=$(mktemp -d "$audit/work.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

contains() { grep -Fq -- "$2" "$1"; }
not_contains() { ! grep -Fq -- "$2" "$1"; }

make_fixture() {
    local case_root=$1
    legacy="$case_root/legacy"
    go_root="$case_root/go"
    mkdir -p "$legacy/apps/panel-backend" "$go_root"
    printf 'synthetic=1\n' >"$legacy/.env.production"
    printf 'services:\n  backend:\n    image: synthetic\n' >"$legacy/docker-compose.prod.yml"
    printf 'gate-sentinel\n' >"$case_root/rollback.guard"
}

run_case() {
    local label=$1 script=$2 state=$3
    case_name="pgready-${label}-${state}"
    case_root="$work/$case_name"
    mkdir -p "$case_root"
    make_fixture "$case_root"
    gate_before=$(sha256sum "$case_root/rollback.guard" | awk '{print $1}')
    : >"$logs/$case_name.log"
    export PATH="$mock_bin:$PATH"
    export GO94_LOG="$logs/$case_name.log" GO94_PG_STATE="$state" GO94_PG_MARKER="$case_root/pgready.marker"
    export ICESLAB_DIR="$legacy" ICESLAB_LEGACY_DIR="$legacy"
    export GO_INSTALL_ROOT="$go_root" GO_PROJECT=go94
    export ICESLAB_CUTOVER_LOCK="$case_root/cutover.lock"
    unset LEGACY_ROLLBACK_GUARD
    export ICESLAB_LEGACY_DEPLOY=1 ICESLAB_DEPLOY_REEXEC=1
    if (cd "$legacy" && bash "$root/$script" >"$logs/$case_name.out" 2>&1); then rc=0; else rc=$?; fi
    [[ $rc == 3 ]] || fail "$label/$state returned $rc instead of 3"
    contains "$logs/$case_name.out" 'while waiting for postgres'
    contains "$logs/$case_name.log" 'pg_isready'
    not_contains "$logs/$case_name.log" 'migrate'
    not_contains "$logs/$case_name.log" 'up -d --build'
    not_contains "$logs/$case_name.log" 'up -d backend'
    [[ $(sha256sum "$case_root/rollback.guard" | awk '{print $1}') == "$gate_before" ]] || fail "$label/$state consumed gate"
    printf 'PASS %s-%s-after-pgready-before-migrate-start\n' "$label" "$state"
}

run_case deploy scripts/ops/deploy.sh partial
run_case deploy scripts/ops/deploy.sh complete
run_case backend scripts/ops/deploy-backend.sh partial
run_case backend scripts/ops/deploy-backend.sh complete
printf 'PASS Go94 pg_isready races fail closed for partial and complete Go\n'
