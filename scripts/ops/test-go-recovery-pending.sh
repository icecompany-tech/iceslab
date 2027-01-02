#!/usr/bin/env bash
# Exercise installed and standalone recovery gates without Docker or network.
set -Eeuo pipefail
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
[[ $EUID == 0 ]] || { printf 'Installer test requires root in an isolated test environment.\n' >&2; exit 1; }

tmp=$(mktemp -d "${TMPDIR:-/tmp}/iceslab-go-recovery-pending.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
mkdir -p "$tmp"/{bin,with-helper/ops,standalone,cases}
installer="$tmp/standalone/install-go.sh"
cp "$script_dir/../install-go.sh" "$installer"
cp "$installer" "$tmp/with-helper/install-go.sh"
cp "$script_dir/go-route.sh" "$tmp/with-helper/ops/"
helper="$tmp/with-helper/ops/go-route.sh"

# The second definition shadows the first in standalone mode. Test both independently.
for copy in 1 2; do
    awk -v copy="$copy" '
        /^    go_recovery_pending\(\) \{$/ { selected = ++seen == copy }
        selected { print }
        selected && /^    }$/ { exit }
    ' "$installer" >"$tmp/fallback-$copy.sh"
    [[ -s "$tmp/fallback-$copy.sh" ]]
done

export TEST_REAL_FIND
TEST_REAL_FIND=$(command -v find)
export TEST_TOOL_LOG="$tmp/tools.log"
cat >"$tmp/bin/find" <<'MOCK'
#!/usr/bin/env bash
printf 'find\n' >>"$TEST_TOOL_LOG"
[[ ${TEST_FIND_EXIT_1:-0} != 1 ]] || exit 1
exec "$TEST_REAL_FIND" "$@"
MOCK
cat >"$tmp/bin/docker" <<'MOCK'
#!/usr/bin/env bash
case "$*" in
    'compose version'|info) exit 0 ;;
esac
printf 'unexpected Docker command\n' >>"$TEST_TOOL_LOG"
exit 91
MOCK
cat >"$tmp/bin/git" <<'MOCK'
#!/usr/bin/env bash
printf 'unexpected Git command\n' >>"$TEST_TOOL_LOG"
exit 91
MOCK
cp "$tmp/bin/git" "$tmp/bin/curl"
chmod 700 "$tmp"/bin/*
export PATH="$tmp/bin:$PATH"
export ICESLAB_CUTOVER_LOCK="$tmp/cutover.lock"
export ICESLAB_DIR="$tmp/empty-legacy"
unset ICESLAB_LEGACY_DIR

for fixture in no-rollback empty-rollback marker find-failure invalid-dir symlink dangling-symlink linked-attempt linked-marker; do
    mkdir -p "$tmp/cases/$fixture"
done
mkdir -p "$tmp/cases/empty-rollback/rollback" "$tmp/cases/find-failure/rollback"
mkdir -p "$tmp/cases/marker/rollback/attempt" "$tmp/cases/linked-attempt/rollback" "$tmp/cases/linked-marker/rollback/attempt"
touch "$tmp/cases/marker/rollback/attempt/rollback-required" "$tmp/cases/invalid-dir/rollback"
ln -s "$tmp/cases/empty-rollback/rollback" "$tmp/cases/symlink/rollback"
ln -s "$tmp/missing" "$tmp/cases/dangling-symlink/rollback"
ln -s "$tmp/cases/empty-rollback/rollback" "$tmp/cases/linked-attempt/rollback/attempt"
ln -s "$tmp/missing" "$tmp/cases/linked-marker/rollback/attempt/rollback-required"

assert_helper() (
    local file=$1 root=$2 expected=$3 status=0
    source "$file"
    go_recovery_pending "$root" || status=$?
    if [[ $status != "$expected" ]]; then
        printf 'FAIL %s fixture %s: expected %s, got %s\n' "$file" "$root" "$expected" "$status" >&2
        exit 1
    fi
)

assert_installer() {
    local file=$1 root=$2 expected=$3 output status=0
    output=$(GO_INSTALL_ROOT="$root" GO_PROJECT=iceslab-go-recovery-test GO_HTTP_PORT=invalid \
        PANEL_DOMAIN=fixture.example.test ICESLAB_RELEASE=blackhole bash "$file" 2>&1) || status=$?
    if [[ $status != 1 || $output != *"$expected"* ]]; then
        printf 'FAIL %s fixture %s: expected %s, got exit %s with %s\n' \
            "$file" "$root" "$expected" "$status" "$output" >&2
        return 1
    fi
}

for fixture in missing-base no-rollback empty-rollback marker find-failure invalid-dir symlink dangling-symlink linked-attempt linked-marker; do
    root="$tmp/cases/$fixture"
    if [[ $fixture == find-failure ]]; then
        export TEST_FIND_EXIT_1=1
    else
        export TEST_FIND_EXIT_1=0
    fi
    case "$fixture" in
        missing-base|no-rollback|empty-rollback)
            expected_status=1
            expected_output='invalid local port'
            ;;
        *)
            expected_status=0
            expected_output='unfinished Go recovery is pending'
            ;;
    esac
    for definition in "$helper" "$tmp/fallback-1.sh" "$tmp/fallback-2.sh"; do
        : >"$TEST_TOOL_LOG"
        assert_helper "$definition" "$root" "$expected_status"
        if [[ $fixture == find-failure ]]; then grep -Fxq 'find' "$TEST_TOOL_LOG"; fi
    done
    for entry in "$tmp/with-helper/install-go.sh" "$installer"; do
        : >"$TEST_TOOL_LOG"
        assert_installer "$entry" "$root" "$expected_output"
        if [[ $fixture == find-failure ]]; then grep -Fxq 'find' "$TEST_TOOL_LOG"; fi
        if grep -q '^unexpected ' "$TEST_TOOL_LOG"; then
            printf 'FAIL unexpected external operation in fixture %s\n' "$fixture" >&2
            exit 1
        fi
    done
    printf 'PASS %s (shared helper, both fallback definitions and both installer paths)\n' "$fixture"
done

# Exercise the same field order and SHA constraints in the shared and embedded validators.
awk '
    /^    (go_route_field|go_route_backup_valid|go_cutover_gate_valid|legacy_rollback_gate_valid|go_route_consume_gate)\(\) \{$/ { selected = 1 }
    selected { print }
    selected && /^    }$/ { selected = 0 }
' "$installer" >"$tmp/fallback-gates.sh"

check_gate_shas() (
    source "$1"
    local direction validator source_sha target_sha malformed gate authorization
    source_sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    target_sha=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
    gate="$tmp/recovery-test.gate"
    printf 'synthetic backup\n' >"$tmp/recovery-test.backup"
    local digest
    digest=$(sha256sum "$tmp/recovery-test.backup" | cut -d' ' -f1)

    write_gate() {
        printf '%s\n' direction="$direction" project=iceslab-go-recovery-test \
            source-sha="$1" target-sha="$2" backup-path="$tmp/recovery-test.backup" \
            backup-sha256="$digest" schema-verified backup-verified writers-stopped \
            "$authorization" go-writers-stopped >"$gate"
    }

    keep_invalid_gate() {
        cp "$gate" "$gate.expected"
        if go_route_consume_gate "$gate" "$validator" iceslab-go-recovery-test "$1" "$2"; then
            printf 'FAIL %s accepted malformed or swapped gate endpoints in %s\n' "$validator" "${1@Q}" >&2
            exit 1
        fi
        cmp "$gate" "$gate.expected"
    }

    for direction in legacy-to-go go-to-legacy; do
        case "$direction" in
            legacy-to-go) validator=go_cutover_gate_valid; authorization=go-writers-authorized ;;
            go-to-legacy) validator=legacy_rollback_gate_valid; authorization=legacy-writers-authorized ;;
        esac
        for malformed in RECOVERY_PENDING iceslab-update-pending:fixture:20261215T120000Z \
            aaaaaaa AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaag; do
            write_gate "$malformed" "$target_sha"
            keep_invalid_gate "$malformed" "$target_sha"
            write_gate "$source_sha" "$malformed"
            keep_invalid_gate "$source_sha" "$malformed"
        done
        write_gate "$source_sha" "$target_sha"
        keep_invalid_gate "$target_sha" "$source_sha"
        go_route_consume_gate "$gate" "$validator" iceslab-go-recovery-test "$source_sha" "$target_sha"
        [[ ! -e "$gate" ]]
    done
)

check_gate_shas "$helper"
check_gate_shas "$tmp/fallback-gates.sh"
printf 'PASS canonical SHA endpoints in both gate directions and both validator implementations\n'
