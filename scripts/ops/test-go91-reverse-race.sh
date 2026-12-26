#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
mock_bin="$root/scripts/ops/go91-test/bin"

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

audit="$root/audit/go91"
logs="$audit/logs"
mkdir -p "$logs"
work=$(mktemp -d "$audit/work.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

contains() { grep -Fq -- "$2" "$1"; }
not_contains() { ! grep -Fq -- "$2" "$1"; }

all_entries=(
    'deploy|scripts/ops/deploy.sh'
    'backend|scripts/ops/deploy-backend.sh'
    'frontend|scripts/ops/deploy-frontend.sh'
    'installer|scripts/install-iceslab.sh'
    'iceslab-legacy|scripts/iceslab.sh'
)
sync_entries=(
    'deploy|scripts/ops/deploy.sh'
    'backend|scripts/ops/deploy-backend.sh'
    'frontend|scripts/ops/deploy-frontend.sh'
    'iceslab-legacy|scripts/iceslab.sh'
)

make_fixture() {
    local case_root=$1
    legacy="$case_root/legacy"
    go_root="$case_root/go"
    mkdir -p "$legacy/apps/panel-backend" "$legacy/scripts/ops" "$go_root"
    cp "$root/scripts/iceslab.sh" "$root/scripts/install-iceslab.sh" "$legacy/scripts/"
    cp "$root/scripts/ops/"{go-route.sh,_lib.sh,deploy.sh} "$legacy/scripts/ops/"
    printf 'synthetic=1\n' >"$legacy/.env.production"
    printf 'services:\n  backend:\n    image: synthetic\n' >"$legacy/docker-compose.prod.yml"
}

run_entry() {
    local label=$1 rel=$2 case_root=$3 out rc
    out="$logs/$case_name.$label.out"
    if [[ $label == iceslab-legacy ]]; then
        if (cd "$case_root/legacy" && bash "$legacy/$rel" legacy-deploy >"$out" 2>&1); then rc=0; else rc=$?; fi
    elif [[ $label == installer ]]; then
        if (cd "$case_root/legacy" && bash "$legacy/$rel" >"$out" 2>&1); then rc=0; else rc=$?; fi
    else
        if (cd "$case_root/legacy" && bash "$root/$rel" >"$out" 2>&1); then rc=0; else rc=$?; fi
    fi
    printf '%s=%s\n' "$label" "$rc" >>"$logs/$case_name.rcs.log"
}

prepare_env() {
    export PATH="$mock_bin:$PATH"
    export ICESLAB_DIR="$legacy" ICESLAB_LEGACY_DIR="$legacy"
    export GO_INSTALL_ROOT="$go_root" GO_PROJECT=go91
    export ICESLAB_CUTOVER_LOCK="$case_root/cutover.lock"
    export ICESLAB_LEGACY_DEPLOY=1 ICESLAB_LEGACY_INSTALL=1
    export ICESLAB_DEPLOY_REEXEC=1
    unset LEGACY_ROLLBACK_GUARD
}

run_lock_race() {
    case_name=lock-race-all-entrypoints
    case_root="$work/$case_name"
    mkdir -p "$case_root"
    make_fixture "$case_root"
    printf 'gate-sentinel\n' >"$case_root/rollback.guard"
    gate_before=$(sha256sum "$case_root/rollback.guard" | awk '{print $1}')
    : >"$logs/$case_name.mock.log"
    : >"$logs/$case_name.rcs.log"
    prepare_env
    export GO91_MOCK_LOG="$logs/$case_name.mock.log" GO91_LOCK_RACE=1 GO91_POST_SYNC=0
    for entry in "${all_entries[@]}"; do
        label=${entry%%|*}; rel=${entry#*|}
        run_entry "$label" "$rel" "$case_root"
        contains "$logs/$case_name.$label.out" 'compatibility verifier is unavailable' || fail "$label missed lock-race block"
    done
    while IFS='=' read -r label rc; do [[ $rc == 3 ]] || fail "$label returned $rc in lock race"; done <"$logs/$case_name.rcs.log"
    not_contains "$logs/$case_name.mock.log" 'docker '
    not_contains "$logs/$case_name.mock.log" 'git '
    [[ $(sha256sum "$case_root/rollback.guard" | awk '{print $1}') == "$gate_before" ]] || fail 'lock race changed gate'
    printf 'PASS lock-race-all-entrypoints-before-consume-start-migrate\n'
}

run_post_sync() {
    case_name=post-sync-four-writer-entrypoints
    case_root="$work/$case_name"
    mkdir -p "$case_root"
    make_fixture "$case_root"
    : >"$logs/$case_name.mock.log"
    : >"$logs/$case_name.rcs.log"
    prepare_env
    export GO91_MOCK_LOG="$logs/$case_name.mock.log" GO91_LOCK_RACE=0 GO91_POST_SYNC=1
    for entry in "${sync_entries[@]}"; do
        label=${entry%%|*}; rel=${entry#*|}
        run_entry "$label" "$rel" "$case_root"
        contains "$logs/$case_name.$label.out" 'compatibility verifier is unavailable' || fail "$label missed post-sync block"
    done
    while IFS='=' read -r label rc; do [[ $rc == 3 ]] || fail "$label returned $rc after sync"; done <"$logs/$case_name.rcs.log"
    contains "$logs/$case_name.mock.log" 'git '
    not_contains "$logs/$case_name.mock.log" 'docker '
    printf 'PASS post-sync-before-consume-start-migrate\n'
}

run_clean_legacy() {
    case_name=clean-legacy-control
    case_root="$work/$case_name"
    mkdir -p "$case_root"
    make_fixture "$case_root"
    : >"$logs/$case_name.mock.log"
    prepare_env
    export GO91_MOCK_LOG="$logs/$case_name.mock.log" GO91_LOCK_RACE=0 GO91_POST_SYNC=0
    if (cd "$legacy" && bash "$root/scripts/ops/deploy.sh" >"$logs/$case_name.deploy.out" 2>&1); then rc=0; else rc=$?; fi
    [[ $rc != 3 ]] || fail 'clean legacy was blocked as a race'
    not_contains "$logs/$case_name.deploy.out" 'compatibility verifier is unavailable'
    contains "$logs/$case_name.mock.log" 'git '
    contains "$logs/$case_name.mock.log" 'docker '
    unset ICESLAB_LEGACY_DEPLOY ICESLAB_LEGACY_INSTALL
    if (cd "$legacy" && bash "$root/scripts/iceslab.sh" deploy >"$logs/$case_name.iceslab-deploy.out" 2>&1); then rc=0; else rc=$?; fi
    [[ $rc == 3 ]] || fail "plain deploy returned $rc"
    contains "$logs/$case_name.iceslab-deploy.out" 'automatic Go cutover is blocked'
    printf 'PASS clean-legacy-control\n'
}

run_lock_race
run_post_sync
run_clean_legacy
printf 'PASS Go91 exact-lock-recheck and pre-start guards\n'
