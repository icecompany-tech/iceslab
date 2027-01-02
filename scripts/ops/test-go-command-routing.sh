#!/usr/bin/env bash
# No-Docker regression test for installation/deploy command routing.
set -Eeuo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
source "${GO_ROUTE_TEST_HELPER:-$SCRIPT_DIR/go-route.sh}"

assert_rejected() {
    if "$@"; then
        printf 'FAIL expected rejection: %s\n' "$*" >&2
        return 1
    fi
}

assert_no_text() {
    local text=$1 body=$2
    if [[ "$body" == *"$text"* ]]; then
        printf 'FAIL unexpected text: %s\n' "$text" >&2
        return 1
    fi
}

first_matching_line() {
    local pattern=$1 file=$2 line
    IFS=: read -r line _ < <(grep -m1 -n -- "$pattern" "$file") || return 1
    printf '%s\n' "$line"
}

last_matching_line() {
    local pattern=$1 file=$2
    awk -v pattern="$pattern" 'index($0, pattern) { line = NR } END { if (line) print line }' "$file"
}

tmp=$(mktemp -d "${TMPDIR:-/tmp}/iceslab-route.XXXXXXXX")
cleanup() {
    local status=$?
    trap - EXIT INT TERM
    rm -rf -- "$tmp"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
export ICESLAB_CUTOVER_LOCK="$tmp/cutover.lock"

go_root=$tmp/go
legacy_root=$tmp/legacy
mkdir -p "$go_root" "$legacy_root"

[[ $(go_route_state "$go_root" "$legacy_root") == clean ]]

launcher="$SCRIPT_DIR/../iceslab.sh"
set +e
clean_output=$(GO_PROJECT=iceslab-go-route-clean ICESLAB_DIR="$tmp/no-legacy" bash "$launcher" deploy 2>&1)
clean_status=$?
set -e
[[ $clean_status == 2 && "$clean_output" == *'scripts/install-go.sh'* ]]

mkdir -p "$legacy_root/apps/panel-backend"
touch "$legacy_root/docker-compose.prod.yml"
[[ $(go_route_state "$go_root" "$legacy_root") == legacy ]]

set +e
legacy_output=$(GO_PROJECT=iceslab-go-route-legacy ICESLAB_DIR="$legacy_root" bash "$launcher" deploy 2>&1)
legacy_status=$?
set -e
[[ $legacy_status == 3 && "$legacy_output" == *'automatic Go cutover is blocked'* ]]

set +e
partial_output=$(GO_INSTALL_ROOT="$go_root" ICESLAB_DIR="$legacy_root" bash "$SCRIPT_DIR/deploy.sh" 2>&1)
partial_status=$?
set -e
[[ $partial_status == 3 && "$partial_output" == *'legacy installation detected'* ]]

gate=$tmp/cutover.ready
backup=$tmp/verified.backup
source_sha=1111111111111111111111111111111111111111
target_sha=2222222222222222222222222222222222222222
printf 'synthetic-backup\n' >"$backup"
backup_sha=$(sha256sum "$backup" | awk '{print $1}')
{
    printf '%s\n' 'direction=legacy-to-go'
    printf '%s\n' 'project=iceslab-go-route-legacy'
    printf 'source-sha=%s\n' "$source_sha"
    printf 'target-sha=%s\n' "$target_sha"
    printf 'backup-path=%s\n' "$backup"
    printf 'backup-sha256=%s\n' "$backup_sha"
    printf '%s\n' schema-verified backup-verified writers-stopped go-writers-authorized
} >"$gate"
go_cutover_gate_valid "$gate" iceslab-go-route-legacy "$source_sha" "$target_sha"
assert_rejected go_cutover_gate_valid "$gate" iceslab-go-route-legacy "$target_sha" "$source_sha"
assert_rejected legacy_rollback_gate_valid "$gate" iceslab-go-route-legacy "$source_sha" "$target_sha"
go_route_consume_gate "$gate" go_cutover_gate_valid iceslab-go-route-legacy "$source_sha" "$target_sha"
[[ ! -e "$gate" ]]

rollback_gate=$tmp/rollback.ready
{
    printf '%s\n' 'direction=go-to-legacy'
    printf '%s\n' 'project=iceslab-go-route-legacy'
    printf 'source-sha=%s\n' "$source_sha"
    printf 'target-sha=%s\n' "$target_sha"
    printf 'backup-path=%s\n' "$backup"
    printf 'backup-sha256=%s\n' "$backup_sha"
    printf '%s\n' schema-verified backup-verified writers-stopped legacy-writers-authorized go-writers-stopped
} >"$rollback_gate"
legacy_rollback_gate_valid "$rollback_gate" iceslab-go-route-legacy "$source_sha" "$target_sha"
assert_rejected go_cutover_gate_valid "$rollback_gate" iceslab-go-route-legacy "$source_sha" "$target_sha"
go_route_consume_gate "$rollback_gate" legacy_rollback_gate_valid iceslab-go-route-legacy "$source_sha" "$target_sha"
[[ ! -e "$rollback_gate" ]]

duplicate_gate=$tmp/duplicate.ready
cp "$gate" "$duplicate_gate" 2>/dev/null || true
{
    printf '%s\n' 'direction=legacy-to-go'
    printf '%s\n' 'project=iceslab-go-route-legacy'
    printf 'source-sha=%s\n' "$source_sha"
    printf 'target-sha=%s\n' "$target_sha"
    printf 'target-sha=%s\n' "$source_sha"
    printf 'backup-path=%s\n' "$backup"
    printf 'backup-sha256=%s\n' "$backup_sha"
    printf '%s\n' schema-verified backup-verified writers-stopped go-writers-authorized
} >"$duplicate_gate"
assert_rejected go_cutover_gate_valid "$duplicate_gate" iceslab-go-route-legacy "$source_sha" "$target_sha"

mkdir -p "$go_root/src"
touch "$go_root/installed" "$go_root/go.env"
[[ $(go_route_state "$go_root" "$legacy_root") == legacy ]]

rm -f "$go_root/installed"
[[ $(go_route_state "$go_root" "$legacy_root") == legacy ]]
set +e
partial_output=$(GO_INSTALL_ROOT="$go_root" ICESLAB_DIR="$legacy_root" bash "$SCRIPT_DIR/deploy.sh" 2>&1)
partial_status=$?
set -e
[[ $partial_status == 3 && "$partial_output" == *'Go→legacy compatibility verifier is unavailable'* ]]

rm -rf "$legacy_root"
touch "$go_root/installed"
[[ $(go_route_state "$go_root" "$legacy_root") == go ]]

set +e
direct_output=$(GO_INSTALL_ROOT="$go_root" ICESLAB_DIR="$tmp/no-legacy" bash "$SCRIPT_DIR/deploy.sh" 2>&1)
direct_status=$?
set -e
[[ $direct_status == 3 && "$direct_output" == *'direct legacy deploy entrypoint is blocked'* ]]

for legacy_entrypoint in deploy-backend.sh deploy-frontend.sh; do
    set +e
    direct_output=$(GO_INSTALL_ROOT="$go_root" ICESLAB_DIR="$tmp/no-legacy" ICESLAB_LEGACY_DEPLOY=1 bash "$SCRIPT_DIR/$legacy_entrypoint" 2>&1)
    direct_status=$?
    set -e
    [[ $direct_status == 3 && "$direct_output" == *'blocked'* ]]
done

# An archive without the two legacy applications must only expose Go commands.
go_only="$tmp/go-only-installed"
mkdir -p "$go_only/src/apps/panel" "$go_only/src/scripts/ops"
cp "$SCRIPT_DIR/../iceslab.sh" "$SCRIPT_DIR/../install-iceslab.sh" "$go_only/src/scripts/"
cp "$SCRIPT_DIR/go-route.sh" "$go_only/src/scripts/ops/"
touch "$go_only/installed" "$go_only/go.env" "$go_only/src/apps/panel/Dockerfile" \
    "$go_only/src/docker-compose.go.yml"
[[ "$(go_route_state "$go_only" "$go_only/src")" == go ]]
touch "$go_only/src/.env.production"
for pair in "$go_only|$go_only/src" "$go_only|$tmp/no-legacy" "$go_root|$go_only/src"; do
    if output=$(go_route_state "${pair%%|*}" "${pair#*|}" 2>&1); then
        printf 'FAIL ambiguous legacy deployment became a writer route\n' >&2
        exit 1
    else
        [[ $? == 3 && "$output" == *'ambiguous legacy inventory'* ]]
    fi
done
if output=$(ICESLAB_DIR="$go_only/src" ICESLAB_LEGACY_DIR="$go_only/src" GO_INSTALL_ROOT="$go_only" \
    bash "$go_only/src/scripts/iceslab.sh" deploy 2>&1); then
    exit 1
else
    [[ $? == 3 && "$output" == *'ambiguous legacy inventory'* ]]
fi
for cmd in legacy-deploy legacy-deploy-backend legacy-deploy-frontend first-admin logs backup restore; do
    if output=$(ICESLAB_DIR="$go_only/src" ICESLAB_LEGACY_DIR="$go_only/src" GO_INSTALL_ROOT="$go_only" \
        bash "$go_only/src/scripts/iceslab.sh" "$cmd" 2>&1); then
        exit 1
    else
        [[ $? == 2 && "$output" == *'separate v0.3.1 checkout'* ]]
    fi
done
if output=$(ICESLAB_LEGACY_INSTALL=1 ICESLAB_DIR="$go_only/src" ICESLAB_LEGACY_DIR="$go_only/src" GO_INSTALL_ROOT="$go_only" \
    bash "$go_only/src/scripts/install-iceslab.sh" 2>&1); then
    exit 1
else
    [[ $? == 3 && "$output" == *'separate v0.3.1 checkout'* ]]
fi
mkdir -p "$go_only/src/apps/panel-backend/node_modules" "$go_only/src/apps/panel-frontend/dist"
if output=$(go_route_state "$go_only" "$tmp/no-legacy" 2>&1); then
    printf 'FAIL installed src marker was ignored after legacy build residues appeared\n' >&2
    exit 1
else
    [[ $? == 3 && "$output" == *'ambiguous legacy inventory'* ]]
fi
printf 'PASS Go-only archive routing and legacy CLI refusal\n'

rollback_body=$(sed -n '/^rollback()/,/^pre_migration_failure()/p' "$SCRIPT_DIR/deploy-go.sh")
[[ "$rollback_body" == *'restore-verified-backup-on-separate-volumes'* ]]
assert_no_text 'dc up' "$rollback_body"
marker_line=$(first_matching_line 'cat >"\$saved/rollback-required"' "$SCRIPT_DIR/deploy-go.sh")
down_line=$(first_matching_line 'dc down --timeout 30' "$SCRIPT_DIR/deploy-go.sh")
[[ ${marker_line:-0} -gt 0 && ${down_line:-0} -gt ${marker_line:-0} ]]
consume_line=$(last_matching_line 'go_route_consume_gate' "$SCRIPT_DIR/deploy-go.sh")
swap_line=$(first_matching_line 'mv -T "\$saved/next" src' "$SCRIPT_DIR/deploy-go.sh")
[[ ${consume_line:-0} -gt ${swap_line:-0} ]]
prepare_line=$(first_matching_line 'GO_PREPARE_ONLY' "$SCRIPT_DIR/../install-go.sh")
consume_install_line=$(last_matching_line 'go_route_consume_gate' "$SCRIPT_DIR/../install-go.sh")
[[ ${consume_install_line:-0} -gt ${prepare_line:-0} ]]

legacy_handover_line=$(first_matching_line 'handover_to_ref "$ICESLAB_REF"' "$SCRIPT_DIR/../install-iceslab.sh")
legacy_consume_line=$(last_matching_line 'go_route_consume_gate' "$SCRIPT_DIR/../install-iceslab.sh")
legacy_migrate_line=$(first_matching_line 'docker compose -f docker-compose.prod.yml --env-file "$ENV_FILE" run --rm migrate' "$SCRIPT_DIR/../install-iceslab.sh")
[[ ${legacy_handover_line:-0} -lt ${legacy_consume_line:-0} && ${legacy_consume_line:-0} -lt ${legacy_migrate_line:-0} ]]
legacy_go_stop_line=$(last_matching_line 'go_writers_stopped "$go_root"' "$SCRIPT_DIR/../install-iceslab.sh")
[[ ${legacy_handover_line:-0} -lt ${legacy_go_stop_line:-0} && ${legacy_go_stop_line:-0} -lt ${legacy_consume_line:-0} ]]

mismatched_legacy_root=$tmp/mismatched-legacy
mkdir -p "$mismatched_legacy_root"
if ICESLAB_DIR="$legacy_root" ICESLAB_LEGACY_DIR="$mismatched_legacy_root" go_route_inventory_root >/dev/null; then
    printf 'FAIL mismatched ICESLAB_LEGACY_DIR was accepted\n' >&2
    exit 1
fi

# Offline handover smoke: a substituted installer SHA and an old unsafe
# installer must both stop before exec. The rollback gate remains available,
# and no legacy writer command is reached.
handover_mock_bin=$tmp/handover-mock-bin
handover_root=$tmp/handover-legacy
handover_go_root=$tmp/handover-go
mkdir -p "$handover_mock_bin" "$handover_root/apps/panel-backend" "$handover_go_root"
touch "$handover_root/docker-compose.prod.yml" "$handover_root/.env.production"
mkdir -p "$handover_root/scripts/ops"
cp "$SCRIPT_DIR/../install-iceslab.sh" "$handover_root/scripts/"
cp "$SCRIPT_DIR/go-route.sh" "$handover_root/scripts/ops/"

cat >"$handover_mock_bin/git" <<'MOCK_HANDOVER_GIT'
#!/usr/bin/env bash
set -Eeuo pipefail
[[ ${1:-} == -C ]] || exit 2
root=$2; shift 2
case "${1:-}" in
    rev-parse) printf '%s\n' "$MOCK_HANDOVER_SOURCE_SHA" ;;
    *) exit 2 ;;
esac
MOCK_HANDOVER_GIT
chmod 700 "$handover_mock_bin/git"
cat >"$handover_mock_bin/docker" <<'MOCK_HANDOVER_DOCKER'
#!/usr/bin/env bash
set -Eeuo pipefail
printf '%s\n' "$*" >>"$MOCK_HANDOVER_ACTIONS"
exit 0
MOCK_HANDOVER_DOCKER
chmod 700 "$handover_mock_bin/docker"
cat >"$handover_mock_bin/curl" <<'MOCK_HANDOVER_CURL'
#!/usr/bin/env bash
set -Eeuo pipefail
output=''
previous=''
for arg in "$@"; do
    [[ "$previous" == -o ]] && output=$arg
    previous=$arg
done
cp "$MOCK_OLD_INSTALLER" "$output"
MOCK_HANDOVER_CURL
chmod 700 "$handover_mock_bin/curl"

old_installer="$tmp/old-installer.sh"
cat >"$old_installer" <<'OLD_INSTALLER'
#!/usr/bin/env bash
: >"$HANDOVER_WRITER"
OLD_INSTALLER
chmod 700 "$old_installer"
handover_script_sha=$(sha256sum "$old_installer" | awk '{print $1}')
handover_source_sha=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
handover_target_sha=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
handover_backup="$tmp/handover.backup"
printf 'verified-handover-backup\n' >"$handover_backup"
handover_backup_sha=$(sha256sum "$handover_backup" | awk '{print $1}')
handover_gate="$tmp/handover.rollback.ready"
{
    printf '%s\n' direction=go-to-legacy project=iceslab-go-handover source-sha="$handover_source_sha" target-sha="$handover_target_sha"
    printf 'backup-path=%s\n' "$handover_backup"
    printf 'backup-sha256=%s\n' "$handover_backup_sha"
    printf '%s\n' schema-verified backup-verified writers-stopped legacy-writers-authorized go-writers-stopped
} >"$handover_gate"
handover_actions="$tmp/handover.actions"
handover_writer="$tmp/handover.writer"
: >"$handover_actions"
rm -f "$handover_writer"
handover_no_writers() {
    local line
    while IFS= read -r line; do
        [[ "$line" == *' up '* || "$line" == *' run '* ]] && return 1
    done <"$handover_actions"
    return 0
}
run_handover() {
    local expected_script_sha=$1 output=$2
    set +e
    (
        cd "$handover_root"
        PATH="$handover_mock_bin:$PATH" \
        MOCK_HANDOVER_SOURCE_SHA="$handover_source_sha" MOCK_HANDOVER_ACTIONS="$handover_actions" \
        MOCK_OLD_INSTALLER="$old_installer" HANDOVER_WRITER="$handover_writer" \
        ICESLAB_LEGACY_INSTALL=1 ICESLAB_DIR="$handover_root" ICESLAB_LEGACY_DIR="$handover_root" \
        GO_INSTALL_ROOT="$handover_go_root" GO_PROJECT=iceslab-go-handover \
        LEGACY_ROLLBACK_GUARD="$handover_gate" ICESLAB_REF=v0.3.0 \
        ICESLAB_REF_SHA="$handover_source_sha" ICESLAB_HANDOVER_SCRIPT_SHA256="$expected_script_sha" \
        bash "$handover_root/scripts/install-iceslab.sh"
    ) >"$output" 2>&1
    local status=$?
    set -e
    printf '%s\n' "$status"
}
bad_handover_sha=0000000000000000000000000000000000000000000000000000000000000000
handover_status=$(run_handover "$bad_handover_sha" "$tmp/handover-bad-sha.out")
if [[ $handover_status != 1 ]]; then cat "$tmp/handover-bad-sha.out" >&2; exit 1; fi
[[ $handover_status == 1 && "$(<"$tmp/handover-bad-sha.out")" == *'does not match ICESLAB_HANDOVER_SCRIPT_SHA256'* ]]
[[ -f "$handover_gate" && ! -e "$handover_writer" ]]
handover_no_writers
handover_status=$(run_handover "$handover_script_sha" "$tmp/handover-unsafe.out")
[[ $handover_status == 1 && "$(<"$tmp/handover-unsafe.out")" == *'lacks the cutover safety contract'* ]]
[[ -f "$handover_gate" && ! -e "$handover_writer" ]]
handover_no_writers

# GO_PREPARE_ONLY=1 must leave a self-identifying, resumable state without
# starting a writer. The following mock uses no Docker services: it only
# records compose commands and supplies the files/answers the installer reads.
install_mock_bin=$tmp/install-mock-bin
install_root=$tmp/install-root
mkdir -p "$install_mock_bin"
install_sha=3333333333333333333333333333333333333333

cat >"$install_mock_bin/git" <<'MOCK_GIT'
#!/usr/bin/env bash
set -Eeuo pipefail
if [[ ${1:-} == clone ]]; then
    target=${@: -1}
    mkdir -p "$target/scripts/ops"
    cp "$MOCK_SOURCE_WORKERS" "$target/scripts/ops/go-workers.sh"
    cp "$MOCK_SOURCE_GO_IMAGES" "$target/scripts/ops/go-images.sh"
    : >"$target/scripts/ops/go-queue-preflight.py"
    cp "$MOCK_SOURCE_COMPOSE" "$target/docker-compose.go.yml"
    cp "$MOCK_SOURCE_GHCR_COMPOSE" "$target/docker-compose.go-ghcr.yml"
    mkdir -p "$target/apps/panel"
    cp "$MOCK_SOURCE_DOCKERFILE" "$target/apps/panel/Dockerfile"
    exit 0
fi
[[ ${1:-} == -C ]] || exit 2
root=$2; shift 2
case "${1:-}" in
    remote) printf '%s\n' 'https://github.com/icecompany-tech/iceslab.git' ;;
    status) ;;
    branch) printf '%s\n' blackhole ;;
    sparse-checkout) cat >/dev/null ;;
    checkout) ;;
    ls-tree) ;;
    rev-parse)
        if [[ ${MOCK_INSTALL_SCENARIO:-} == legacy-sha-race && "$root" == "${MOCK_LEGACY_ROOT:-}" ]]; then
            n=0; [[ -f "$MOCK_LEGACY_SHA_COUNT" ]] && n=$(<"$MOCK_LEGACY_SHA_COUNT"); n=$((n + 1)); printf '%s\n' "$n" >"$MOCK_LEGACY_SHA_COUNT"
            if (( n >= 2 )); then printf '%s\n' "$MOCK_LATE_LEGACY_SHA"; else printf '%s\n' "$MOCK_SOURCE_SHA"; fi
        elif [[ ${MOCK_INSTALL_SCENARIO:-} == legacy-queue && "$root" == "$MOCK_LEGACY_ROOT" ]]; then
            printf '%s\n' "$MOCK_SOURCE_SHA"
        else
            printf '%s\n' "$MOCK_INSTALL_SHA"
        fi
        ;;
    *) exit 2 ;;
esac
MOCK_GIT
chmod 700 "$install_mock_bin/git"

cat >"$install_mock_bin/docker" <<'MOCK_DOCKER'
#!/usr/bin/env bash
set -Eeuo pipefail
if [[ ${1:-} == info ]]; then exit 0; fi
if [[ ${1:-} == ps ]]; then exit 0; fi
if [[ ${1:-} == volume ]]; then
    if [[ "${2:-}" == ls && "${3:-}" == --format && -n ${MOCK_UNLABELED_VOLUME:-} ]]; then
        printf '%s\n' "$MOCK_UNLABELED_VOLUME"
        exit 0
    fi
    if [[ "$*" == *' ls '* && ( "$*" == *' -q '* || "$*" == *' --format '* ) ]]; then exit 0; fi
    exit 2
fi
if [[ ${MOCK_GO_GHCR:-0} == 1 && ${1:-} == pull ]]; then
    ref=${2:-}
    if [[ ${MOCK_GO_GHCR_PULL_FAIL:-0} == 1 ]]; then
        printf 'ghcr-private-pull-failed:%s\n' "$ref" >>"$MOCK_INSTALL_LOG"
        exit 42
    fi
    case "$ref" in
        "ghcr.io/icecompany-tech/iceslab-backend:sha-${MOCK_INSTALL_SHA:0:7}"|\
        "ghcr.io/icecompany-tech/iceslab-frontend:sha-${MOCK_INSTALL_SHA:0:7}"|\
        "ghcr.io/icecompany-tech/iceslab-sub:sha-${MOCK_INSTALL_SHA:0:7}") ;;
        *) exit 43 ;;
    esac
    printf 'ghcr-pull:%s\n' "$ref" >>"$MOCK_INSTALL_LOG"
    exit 0
fi
if [[ ${MOCK_GO_GHCR:-0} == 1 && ${1:-} == image && ${2:-} == inspect ]]; then
    format=''
    refs=()
    for ((i=3; i<=$#; i++)); do
        if [[ ${!i} == --format ]]; then
            j=$((i + 1)); format=${!j}
        elif [[ ${!i} == ghcr.io/* ]]; then
            refs+=("${!i}")
        fi
    done
    for ref in "${refs[@]}"; do
        case "$ref" in
            *iceslab-backend*) role=backend; id=1; digest=0000000000000000000000000000000000000000000000000000000000000001 ;;
            *iceslab-frontend*) role=frontend; id=2; digest=0000000000000000000000000000000000000000000000000000000000000002 ;;
            *iceslab-sub*) role=sub; id=3; digest=0000000000000000000000000000000000000000000000000000000000000003 ;;
            *) exit 44 ;;
        esac
        if [[ $format == *RepoDigests* ]]; then
            printf 'ghcr.io/icecompany-tech/iceslab-%s@sha256:%s\n' "$([ "$role" = backend ] && printf backend || printf "$role")" "$digest"
        elif [[ $format == *'.Id'* && $format == *org.opencontainers.image.revision* ]]; then
            printf 'sha256:%064d %s %s\n' "$id" "$MOCK_INSTALL_SHA" "$role"
        elif [[ $format == *'.Config.Cmd'* ]]; then
            case "$role" in
                backend) printf '["api"]\n' ;;
                frontend) printf '["nginx","-g","daemon off;"]\n' ;;
                sub) printf '["sub"]\n' ;;
            esac
        elif [[ $format == *'.Config.Entrypoint'* ]]; then
            if [[ $role == frontend ]]; then
                printf '["/docker-entrypoint.sh"]\n'
            else
                printf '["iceslab"]\n'
            fi
        elif [[ $format == *'.Id'* ]]; then
            printf 'sha256:%064d\n' "$id"
        elif [[ $format == *org.opencontainers.image.revision* ]]; then
            printf '%s\n' "$MOCK_INSTALL_SHA"
        else
            printf '%s\n' "$digest"
        fi
    done
    exit 0
fi
if [[ ${1:-} == image && ${2:-} == inspect ]]; then
    [[ ${3:-} == --format && ${4:-} == '{{.Id}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{index .Config.Labels "io.iceslab.service"}}' ]]
    case $5 in
        iceslab-backend:*|iceslab-go-panel:*) role=backend; id=1 ;;
        iceslab-frontend:*|iceslab-go-web:*) role=frontend; id=2 ;;
        iceslab-sub:*) role=sub; id=3 ;;
        *) exit 2 ;;
    esac
    if [[ ${MOCK_INSTALL_MISSING_IMAGE:-} == "$role" ]]; then exit 44; fi
    if [[ ${MOCK_INSTALL_IMAGE_DRIFT:-} == "$role" ]] ||
        { [[ ${MOCK_INSTALL_DRIFT_AFTER_PULL:-0} == 1 && "$role" == sub ]] && grep -Fxq pull "$MOCK_INSTALL_LOG"; }; then
        id=9
    fi
    service=$role
    if [[ $role == backend ]]; then service=migrate; fi
    rev=$MOCK_INSTALL_SHA
    if [[ ${MOCK_MIXED_ROLE:-} == "$role" ]]; then rev="${rev:0:39}4"; fi
    if [[ ${MOCK_WRONG_SERVICE:-} == "$role" ]]; then service=migrate; fi
    if [[ ${MOCK_UNLABELED:-} == "$role" ]]; then rev=''; fi
    printf 'sha256:%064d %s %s\n' "$id" "$rev" "$service"
    exit 0
fi
if [[ ${1:-} == run ]]; then
    [[ "$*" == *'--pull never'* && "$*" == *'--network none'* ]]
    image=${@: -2:1}
    printf 'uid:%s\n' "$image" >>"$MOCK_INSTALL_LOG"
    case "$image" in
        "$(printf 'sha256:%064d' 1)") printf '1000\n' ;;
        "$(printf 'sha256:%064d' 3)") printf '1001\n' ;;
        *) exit 2 ;;
    esac
    exit 0
fi
if [[ ${MOCK_GO_GHCR:-0} != 1 && ${1:-} == inspect ]]; then
    id=${@: -1}
    case "$id" in
        1111111111111111) printf 'true 0 worker memberships\n' ;;
        2222222222222222) printf 'true 0 worker scheduler\n' ;;
        3333333333333333) printf 'true 0 worker geo\n' ;;
        4444444444444444) printf 'true 0 worker notifications\n' ;;
    esac
    exit 0
fi
if [[ ${MOCK_GO_GHCR:-0} == 1 && ${1:-} == inspect ]]; then
    format=''
    for ((i=2; i<=$#; i++)); do
        if [[ ${!i} == -f || ${!i} == --format ]]; then
            j=$((i + 1)); format=${!j}
        fi
    done
    id=${@: -1}
    case "$id" in
        000000000001) service=migrate ;;
        000000000002) service=api ;;
        000000000003) service=sub ;;
        000000000004) service=frontend ;;
        000000000005) service=memberships ;;
        000000000006) service=scheduler ;;
        000000000007) service=geo ;;
        000000000008) service=notifications ;;
        *) exit 45 ;;
    esac
    case "$service" in
        migrate|api|memberships|scheduler|geo|notifications) image=$(printf 'sha256:%064d' 1) ;;
        sub) image=$(printf 'sha256:%064d' 3) ;;
        frontend) image=$(printf 'sha256:%064d' 2) ;;
        *) exit 45 ;;
    esac
    if [[ $format == *RestartCount* ]]; then
        printf 'true 0 worker %s\n' "$service"
    elif [[ $format == *'.Image'* ]]; then
        printf 'inspected:%s\n' "$service" >>"$MOCK_INSTALL_LOG"
        printf '%s\n' "$image"
    elif [[ $format == *'join .Config.Cmd'* ]]; then
        case "$service" in
            migrate) printf 'api migrate\n' ;;
            api) printf 'api\n' ;;
            sub) printf 'sub\n' ;;
            frontend) printf 'nginx -g daemon off;\n' ;;
            memberships|scheduler|geo|notifications) printf 'worker %s\n' "$service" ;;
        esac
    elif [[ $format == *'.Config.Entrypoint'* ]]; then
        if [[ $service == frontend ]]; then printf '["/docker-entrypoint.sh"]\n'; else printf '["iceslab"]\n'; fi
    else
        exit 46
    fi
    exit 0
fi
[[ ${1:-} == compose ]] || exit 2
shift
ghcr_compose=0
[[ ${MOCK_GO_GHCR:-0} == 1 || "$*" == *docker-compose.go-ghcr.yml* ]] && ghcr_compose=1
if [[ "$*" == *' config --format json'* ]]; then
    env_file=''
    for ((i=1; i<$#; i++)); do
        if [[ ${!i} == --env-file ]]; then j=$((i + 1)); env_file=${!j}; break; fi
    done
    [[ -f "$env_file" ]]
    panel=$(sed -n 's/^GO_PANEL_IMAGE=//p' "$env_file")
    web=$(sed -n 's/^GO_WEB_IMAGE=//p' "$env_file")
    sub=$(sed -n 's/^GO_SUB_IMAGE=//p' "$env_file")
    if (( ghcr_compose )); then
        port=$(sed -n 's/^GO_HTTP_PORT=//p' "$env_file")
        project=''
        for ((i=1; i<$#; i++)); do
            if [[ ${!i} == -p ]]; then j=$((i + 1)); project=${!j}; break; fi
        done
        tls_dir=$(sed -n 's/^GO_TLS_DIR=//p' "$env_file")
        final_root=${tls_dir%/tls}
        /usr/bin/python3 -c '
import json, sys
panel, web, sub, port, project, tls_dir, caddyfile = sys.argv[1:]
services = {
    "postgres": {"image": "postgres:16-alpine", "pull_policy": "never", "volumes": [{"type": "volume", "source": "pgdata", "target": "/var/lib/postgresql/data"}]},
    "redis": {"image": "redis:7-alpine", "pull_policy": "never", "volumes": [{"type": "volume", "source": "redisdata", "target": "/data"}]},
    "migrate": {"image": panel, "pull_policy": "never"},
    "api": {"image": panel, "pull_policy": "never", "ports": [{"host_ip": "127.0.0.1", "published": port, "target": 80}], "volumes": [{"type": "bind", "source": tls_dir + "/api", "target": "/tls", "read_only": True}]},
    "sub": {"image": sub, "pull_policy": "never", "command": ["sub"], "network_mode": "service:api", "volumes": [{"type": "bind", "source": tls_dir + "/sub", "target": "/tls", "read_only": True}]},
    "frontend": {"image": web, "pull_policy": "never", "network_mode": "service:api"},
    "memberships": {"image": panel, "pull_policy": "never"},
    "scheduler": {"image": panel, "pull_policy": "never"},
    "geo": {"image": panel, "pull_policy": "never"},
    "notifications": {"image": panel, "pull_policy": "never"},
    "edge": {"image": "caddy:2-alpine", "network_mode": "host", "volumes": [{"type": "bind", "source": caddyfile, "target": "/etc/caddy/Caddyfile", "read_only": True}, {"type": "volume", "source": "edge_data", "target": "/data"}]},
}
volumes = {name: {"name": project + "_" + name} for name in ("pgdata", "redisdata", "edge_data")}
print(json.dumps({"services": services, "volumes": volumes}))
' "$panel" "$web" "$sub" "$port" "$project" "$tls_dir" "$final_root/Caddyfile"
        exit 0
    fi
    /usr/bin/python3 -c '
import json, sys
panel, web, sub, layout = sys.argv[1:]
services = {
    role: {"image": panel} for role in ("api", "migrate", "memberships", "scheduler", "geo", "notifications")
}
services["frontend"] = {"image": web}
services["sub"] = {"image": panel if layout == "shared" else sub, "command": ["sub"]}
if layout != "shared":
    services["sub"]["build"] = {"target": "sub"}
print(json.dumps({"services": services}))
' "$panel" "$web" "${GO_SUB_IMAGE:-${sub:-iceslab-sub:local}}" "${MOCK_INSTALL_IMAGE_LAYOUT:-split}"
    exit 0
fi
if [[ "$*" == *' config --quiet'* ]]; then exit 0; fi
if [[ "$*" == *' build '* ]]; then
    [[ "$*" == *' -f - build '* ]]
    service=${@: -1}
    /usr/bin/python3 -c '
import json,sys
name, revision = sys.argv[1:]
assert json.load(sys.stdin) == {"services": {name: {"build": {"labels": {
    "org.opencontainers.image.revision": revision, "io.iceslab.service": name}}}}}
' "$service" "$MOCK_INSTALL_SHA"
    printf 'build:%s\n' "${@: -1}" >>"$MOCK_INSTALL_LOG"
    n=0; [[ -f "$MOCK_BUILD_COUNT" ]] && n=$(<"$MOCK_BUILD_COUNT"); printf '%s\n' "$((n + 1))" >"$MOCK_BUILD_COUNT"
    exit 0
fi
if [[ "$*" == *' pull '* ]]; then printf 'pull\n' >>"$MOCK_INSTALL_LOG"; exit 0; fi
if [[ "$*" == *' up '* ]]; then
    if (( ghcr_compose )); then
        env_file=''
        for ((i=1; i<$#; i++)); do
            if [[ ${!i} == --env-file ]]; then j=$((i + 1)); env_file=${!j}; break; fi
        done
        root=${env_file%/go.env}
        : >"$root/.mock-writers.started"
    else
        : >"$MOCK_WRITERS_STARTED"
        printf 'up\n' >>"$MOCK_INSTALL_LOG"
    fi
    exit 0
fi
if [[ "$*" == *' exec '* ]]; then
    if [[ "$*" == *statement_timestamp* ]]; then printf '1000\n'
    elif [[ "$*" == *'count(*)'* ]]; then printf 't\n'
    else printf '%s\n' '{"registration":{"enabled":false}}'; fi
    exit 0
fi
if [[ "$*" == *' ps '* ]]; then
    service=${@: -1}
    if (( ghcr_compose )); then
        case "$service" in
            migrate) printf '000000000001\n'; exit 0 ;;
            api) printf '000000000002\n'; exit 0 ;;
            sub) printf '000000000003\n'; exit 0 ;;
            frontend) printf '000000000004\n'; exit 0 ;;
            memberships) printf '000000000005\n'; exit 0 ;;
            scheduler) printf '000000000006\n'; exit 0 ;;
            geo) printf '000000000007\n'; exit 0 ;;
            notifications) printf '000000000008\n'; exit 0 ;;
        esac
    fi
    case "$service" in
        memberships) printf '1111111111111111\n' ;;
        scheduler) printf '2222222222222222\n' ;;
        geo) printf '3333333333333333\n' ;;
        notifications) printf '4444444444444444\n' ;;
    esac
    exit 0
fi
if [[ "$*" == *' version'* ]]; then printf 'Docker Compose mock\n'; exit 0; fi
exit 0
MOCK_DOCKER
chmod 700 "$install_mock_bin/docker"

cat >"$install_mock_bin/openssl" <<'MOCK_OPENSSL'
#!/usr/bin/env bash
set -Eeuo pipefail
if [[ ${1:-} == rand ]]; then printf 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\n'; exit 0; fi
keyout=''; outfile=''; previous=''
for arg in "$@"; do
    if [[ "$previous" == -keyout ]]; then keyout=$arg; fi
    if [[ "$previous" == -out ]]; then outfile=$arg; fi
    previous=$arg
done
[[ -z "$keyout" ]] || : >"$keyout"
[[ -z "$outfile" ]] || : >"$outfile"
exit 0
MOCK_OPENSSL
chmod 700 "$install_mock_bin/openssl"

cat >"$install_mock_bin/python3" <<'MOCK_PYTHON'
#!/usr/bin/env bash
set -Eeuo pipefail
script=${2:-}
if [[ ${1:-} == -I ]]; then
    [[ "$script" == "$GO_INSTALL_ROOT/src/scripts/ops/go-queue-preflight.py" && -f "$script" && "$3" == "$ICESLAB_DIR" && -f "$4" ]]
    printf 'queue-preflight\n' >>"$MOCK_INSTALL_LOG"
    exit "${MOCK_QUEUE_PREFLIGHT_STATUS:?unexpected preflight}"
fi
exec /usr/bin/python3 "$@"
MOCK_PYTHON
chmod 700 "$install_mock_bin/python3"

cat >"$install_mock_bin/curl" <<'MOCK_CURL'
#!/usr/bin/env bash
exit 0
MOCK_CURL
chmod 700 "$install_mock_bin/curl"
cat >"$install_mock_bin/getent" <<'MOCK_GETENT'
#!/usr/bin/env bash
exit 0
MOCK_GETENT
chmod 700 "$install_mock_bin/getent"
cat >"$install_mock_bin/flock" <<'MOCK_FLOCK'
#!/usr/bin/env bash
exit 0
MOCK_FLOCK
chmod 700 "$install_mock_bin/flock"

export PATH="$install_mock_bin:$PATH"
export MOCK_SOURCE_WORKERS="$SCRIPT_DIR/go-workers.sh" MOCK_SOURCE_GO_IMAGES="$SCRIPT_DIR/go-images.sh" MOCK_INSTALL_SHA=$install_sha
export MOCK_SOURCE_COMPOSE="$SCRIPT_DIR/../../docker-compose.go.yml"
export MOCK_SOURCE_GHCR_COMPOSE="$SCRIPT_DIR/../../docker-compose.go-ghcr.yml"
export MOCK_SOURCE_DOCKERFILE="$SCRIPT_DIR/../../apps/panel/Dockerfile"
export MOCK_INSTALL_LOG="$tmp/install-mock.log" MOCK_BUILD_COUNT="$tmp/install-build.count" MOCK_WRITERS_STARTED="$tmp/install-writers.started"
export GO_PROJECT=iceslab-go-resume GO_INSTALL_ROOT="$install_root" PANEL_DOMAIN=resume.example GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3187 ICESLAB_RELEASE=blackhole GO_BOOT_RECOVERY=0
export GO_IMAGE_SOURCE=build
: >"$MOCK_INSTALL_LOG"
: >"$MOCK_BUILD_COUNT"
rm -f "$MOCK_WRITERS_STARTED"
# The downloaded installer must also reject its src marker with leftover
# legacy build artifacts and an unrelated legacy root.
cp "$SCRIPT_DIR/../install-go.sh" "$tmp/install-go-standalone.sh"
if output=$(GO_INSTALL_ROOT="$go_only" ICESLAB_DIR="$tmp/no-legacy" ICESLAB_LEGACY_DIR="$tmp/no-legacy" \
    bash "$tmp/install-go-standalone.sh" 2>&1); then
    exit 1
else
    [[ $? == 3 && "$output" == *'ambiguous legacy inventory'* ]]
fi
[[ ! -s "$MOCK_INSTALL_LOG" && ! -e "$MOCK_WRITERS_STARTED" ]]
printf 'PASS standalone install rejects ambiguous legacy inventory at its own src\n'

set +e
GO_PREPARE_ONLY=1 bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-prepare.out" 2>&1
install_prepare_status=$?
set -e
[[ $install_prepare_status == 0 ]]
[[ -f "$install_root/prepared" && -f "$install_root/prepared.meta" && $(<"$install_root/prepared") == "$install_sha" ]]
[[ ! -e "$install_root/installed" && ! -e "$MOCK_WRITERS_STARTED" && $(<"$MOCK_BUILD_COUNT") == 3 ]]
grep -Fxq 'build:sub' "$MOCK_INSTALL_LOG"
grep -Fxq "GO_PANEL_IMAGE=iceslab-backend:$install_sha" "$install_root/go.env"
grep -Fxq "GO_WEB_IMAGE=iceslab-frontend:$install_sha" "$install_root/go.env"
grep -Fxq "GO_SUB_IMAGE=iceslab-sub:$install_sha" "$install_root/go.env"
grep -Fxq 'GO_IMAGE_SOURCE=build' "$install_root/go.env"
[[ $(stat -c %u "$install_root/tls/api/server.key") == 1000 && $(stat -c %u "$install_root/tls/sub/client.key") == 1001 ]]

# I3: each image tag and ID still matches, but one build has a different
# revision. The first read must fail before recording a prepared receipt.
for bad_role in frontend backend sub; do
    bad_root="$tmp/mixed-$bad_role"
    : >"$MOCK_INSTALL_LOG"
    if output=$(MOCK_BUILD_COUNT="$tmp/count-$bad_role" GO_INSTALL_ROOT="$bad_root" MOCK_MIXED_ROLE="$bad_role" GO_PREPARE_ONLY=1 bash "$tmp/install-go-standalone.sh" 2>&1); then
        printf 'FAIL install accepted mixed %s\n' "$bad_role" >&2
        exit 1
    else
        [[ $? == 1 && "$output" == *'cannot verify built'* ]]
    fi
    [[ ! -e "$bad_root/prepared" && ! -e "$bad_root/prepared.meta" && ! -e "$bad_root/installed" && ! -e "$MOCK_WRITERS_STARTED" ]]
    ! grep -Eq '^(pull|uid:|up)' "$MOCK_INSTALL_LOG" || exit 1
done
: >"$MOCK_INSTALL_LOG"
if output=$(MOCK_MIXED_ROLE=frontend bash "$SCRIPT_DIR/../install-go.sh" 2>&1); then
    echo 'FAIL resume accepted mixed frontend' >&2
    exit 1
else
    [[ $? == 1 && "$output" == *'prepared image ID mismatch'* ]]
fi
[[ ! -s "$MOCK_INSTALL_LOG" && ! -e "$MOCK_WRITERS_STARTED" ]]
for key in MOCK_WRONG_SERVICE MOCK_UNLABELED; do
    if output=$(env "$key=frontend" bash "$SCRIPT_DIR/../install-go.sh" 2>&1); then
        exit 1
    else
        [[ $? == 1 && "$output" == *'prepared image ID mismatch'* ]]
    fi
    [[ ! -s "$MOCK_INSTALL_LOG" && ! -e "$MOCK_WRITERS_STARTED" ]]
done
printf 'PASS I3 mixed revisions blocked at install and resume\n'

# A complete prepare receipt cannot be resumed through a changed tag, ID or SHA.
cp "$install_root/go.env" "$tmp/prepared-env"
cp "$install_root/prepared.meta" "$tmp/prepared-receipt"
for case_name in renamed-sub missing-sub duplicate-sub retag-backend retag-frontend retag-sub absent-sub missing-id changed-sha; do
    cp "$tmp/prepared-env" "$install_root/go.env"
    cp "$tmp/prepared-receipt" "$install_root/prepared.meta"
    : >"$MOCK_INSTALL_LOG"
    drift='' missing='' expected='prepared image ID mismatch'
    case $case_name in
        renamed-sub)
            sed -i 's/^GO_SUB_IMAGE=.*/GO_SUB_IMAGE=iceslab-sub:alternate/' "$install_root/go.env"
            expected='saved GO_SUB_IMAGE differs'
            ;;
        missing-sub)
            sed -i '/^GO_SUB_IMAGE=/d' "$install_root/go.env"
            expected='subscription image differs from this checkout'
            ;;
        duplicate-sub)
            printf 'GO_SUB_IMAGE=iceslab-sub:%s\n' "$install_sha" >>"$install_root/go.env"
            expected='saved GO_SUB_IMAGE differs'
            ;;
        retag-*) drift=${case_name#retag-} ;;
        absent-sub) missing=sub ;;
        missing-id)
            sed -i '/^sub-image-id=/d' "$install_root/prepared.meta"
            expected='missing prepared subscription image ID'
            ;;
        changed-sha)
            sed -i 's/^sha=.*/sha=4444444444444444444444444444444444444444/' "$install_root/prepared.meta"
            expected='prepared state is damaged'
            ;;
    esac
    if output=$(MOCK_INSTALL_IMAGE_DRIFT="$drift" MOCK_INSTALL_MISSING_IMAGE="$missing" \
        bash "$SCRIPT_DIR/../install-go.sh" 2>&1); then
        printf 'FAIL install accepted %s\n' "$case_name" >&2
        exit 1
    else
        [[ $? == 1 && "$output" == *"$expected"* ]]
    fi
    [[ ! -e "$install_root/installed" && ! -e "$MOCK_WRITERS_STARTED" && ! -s "$MOCK_INSTALL_LOG" ]]
done
cp "$tmp/prepared-env" "$install_root/go.env"
cp "$tmp/prepared-receipt" "$install_root/prepared.meta"
: >"$MOCK_INSTALL_LOG"
if output=$(MOCK_INSTALL_DRIFT_AFTER_PULL=1 bash "$SCRIPT_DIR/../install-go.sh" 2>&1); then
    exit 1
else
    [[ $? == 1 && "$output" == *'prepared image ID mismatch before writer start'* ]]
fi
grep -Fxq pull "$MOCK_INSTALL_LOG"
[[ ! -e "$install_root/installed" && ! -e "$MOCK_WRITERS_STARTED" ]]
printf 'PASS resume rejects image and receipt drift before starting writers\n'

copy_root="$tmp/prepared-copy"
cp -a "$install_root" "$copy_root"
grep -Fq "$install_root/Caddyfile" "$copy_root/edge.yml"
: >"$MOCK_INSTALL_LOG"
rm -f "$MOCK_WRITERS_STARTED"
set +e
GO_INSTALL_ROOT="$copy_root" bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-copy.out" 2>&1
install_copy_status=$?
set -e
[[ $install_copy_status == 1 && "$(<"$tmp/install-copy.out")" == *'prepared state is damaged'* ]]
[[ ! -e "$MOCK_WRITERS_STARTED" && ! -s "$MOCK_INSTALL_LOG" ]]

printf 'synthetic-row=keep\n' >"$install_root/storage.yml"
printf 'GO_SYNTHETIC_DATA=keep\n' >>"$install_root/go.env"
env_digest=$(sha256sum "$install_root/go.env" | awk '{print $1}')
storage_digest=$(sha256sum "$install_root/storage.yml" | awk '{print $1}')
edge_digest=$(sha256sum "$install_root/edge.yml" | awk '{print $1}')
set +e
bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-resume.out" 2>&1
install_resume_status=$?
set -e
if [[ $install_resume_status != 0 ]]; then
    cat "$tmp/install-resume.out" >&2
    exit 1
fi
[[ $install_resume_status == 0 && -f "$install_root/installed" && $(<"$install_root/installed") == "$install_sha" ]]
[[ $(<"$MOCK_BUILD_COUNT") == 3 && -e "$MOCK_WRITERS_STARTED" ]]
[[ $(sha256sum "$install_root/go.env" | awk '{print $1}') == "$env_digest" ]]
[[ $(sha256sum "$install_root/storage.yml" | awk '{print $1}') == "$storage_digest" ]]
[[ $(sha256sum "$install_root/edge.yml" | awk '{print $1}') == "$edge_digest" ]]

# Format 1 did not record image IDs. Rebuild the verified source for either
# layout before recording format 2; do not adopt the old mutable tags as proof.
for layout in split shared; do
    prepared_root="$tmp/prepared-$layout"
    export GO_INSTALL_ROOT="$prepared_root" MOCK_INSTALL_IMAGE_LAYOUT="$layout"
    : >"$MOCK_INSTALL_LOG"
    printf '0\n' >"$MOCK_BUILD_COUNT"
    rm -f "$MOCK_WRITERS_STARTED"
    GO_PREPARE_ONLY=1 bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-$layout-prepare.out" 2>&1
    sed -i '/^GO_SUB_IMAGE=/d; s/^GO_PANEL_IMAGE=iceslab-backend:/GO_PANEL_IMAGE=iceslab-go-panel:/; s/^GO_WEB_IMAGE=iceslab-frontend:/GO_WEB_IMAGE=iceslab-go-web:/' "$prepared_root/go.env"
    sed -i 's/^format=2$/format=1/; /^image-layout=/d; /-image-id=/d' "$prepared_root/prepared.meta"
    cp "$prepared_root/go.env" "$tmp/env-$layout-before"
    : >"$MOCK_INSTALL_LOG"
    bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-$layout-resume.out" 2>&1
    [[ -e "$MOCK_WRITERS_STARTED" && -f "$prepared_root/installed" ]]
    grep -Fxq 'format=2' "$prepared_root/prepared.meta"
    grep -Fxq "backend-image-id=$(printf 'sha256:%064d' 1)" "$prepared_root/prepared.meta"
    grep -Fxq "frontend-image-id=$(printf 'sha256:%064d' 2)" "$prepared_root/prepared.meta"
    if [[ $layout == split ]]; then
        [[ $(grep -c '^build:' "$MOCK_INSTALL_LOG") == 3 ]]
        grep -Fxq "sub-image-id=$(printf 'sha256:%064d' 3)" "$prepared_root/prepared.meta"
        grep -Fxq 'build:sub' "$MOCK_INSTALL_LOG"
        [[ $(grep -c '^GO_SUB_IMAGE=' "$prepared_root/go.env") == 1 ]]
        grep -Fxq "GO_SUB_IMAGE=iceslab-sub:$install_sha" "$prepared_root/go.env"
        [[ $(stat -c %u "$prepared_root/tls/sub/client.key") == 1001 ]]
    else
        [[ $(grep -c '^build:' "$MOCK_INSTALL_LOG") == 2 ]]
        grep -Fxq "sub-image-id=$(printf 'sha256:%064d' 1)" "$prepared_root/prepared.meta"
        cmp "$prepared_root/go.env" "$tmp/env-$layout-before"
        [[ $(stat -c %u "$prepared_root/tls/sub/client.key") == 1000 ]]
    fi
done
export GO_INSTALL_ROOT="$install_root"
unset MOCK_INSTALL_IMAGE_LAYOUT
printf 'PASS prepared split and old shared subscription image resumes\n'

race_root="$tmp/install-legacy-sha-race"
race_legacy="$tmp/install-legacy-root"
mkdir -p "$race_legacy/apps/panel-backend"
touch "$race_legacy/docker-compose.prod.yml" "$race_legacy/.env.production"
race_source_sha=4444444444444444444444444444444444444444
race_late_sha=5555555555555555555555555555555555555555
race_backup="$tmp/install-legacy-sha.backup"
printf 'verified-install-cutover-backup\n' >"$race_backup"
race_backup_sha=$(sha256sum "$race_backup" | awk '{print $1}')
race_gate="$tmp/install-legacy-sha.ready"
{
    printf '%s\n' direction=legacy-to-go project=iceslab-go-legacy-sha source-sha="$race_source_sha" target-sha="$install_sha"
    printf 'backup-path=%s\n' "$race_backup"
    printf 'backup-sha256=%s\n' "$race_backup_sha"
    printf '%s\n' schema-verified backup-verified writers-stopped go-writers-authorized
} >"$race_gate"
export MOCK_INSTALL_SCENARIO=legacy-sha-race MOCK_LEGACY_ROOT="$race_legacy" MOCK_LEGACY_SHA_COUNT="$tmp/install-legacy-sha.count" MOCK_SOURCE_SHA="$race_source_sha" MOCK_LATE_LEGACY_SHA="$race_late_sha"
export GO_PROJECT=iceslab-go-legacy-sha GO_INSTALL_ROOT="$race_root" ICESLAB_DIR="$race_legacy" ICESLAB_LEGACY_DIR="$race_legacy" GO_LEGACY_CUTOVER_GUARD="$race_gate"
: >"$MOCK_INSTALL_LOG"
rm -f "$MOCK_WRITERS_STARTED"
set +e
bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-legacy-sha.out" 2>&1
install_race_status=$?
set -e
[[ $install_race_status == 1 && "$(<"$tmp/install-legacy-sha.out")" == *'final legacy/target SHA'* ]]
[[ -f "$race_gate" && ! -e "$MOCK_WRITERS_STARTED" && "$(<"$MOCK_INSTALL_LOG")" != *$'up\n'* ]]
# Exercise the final queue check with the same installer downloaded on its own.
export MOCK_INSTALL_SCENARIO=legacy-queue
MOCK_QUEUE_PREFLIGHT_STATUS=1 GO_PREPARE_ONLY=1 bash "$tmp/install-go-standalone.sh" >"$tmp/install-legacy-queue-prepare.out" 2>&1
[[ -f "$race_gate" && ! -e "$MOCK_WRITERS_STARTED" && "$(grep -c '^queue-preflight$' "$MOCK_INSTALL_LOG" || true)" == 0 ]]
for status in 1 2; do
    set +e
    MOCK_QUEUE_PREFLIGHT_STATUS="$status" bash "$tmp/install-go-standalone.sh" >"$tmp/install-legacy-queue-$status.out" 2>&1
    install_queue_status=$?
    set -e
    [[ $install_queue_status == 1 && "$(<"$tmp/install-legacy-queue-$status.out")" == *'gate could not be consumed'* ]]
    [[ -f "$race_gate" && ! -e "$MOCK_WRITERS_STARTED" ]]
done
MOCK_QUEUE_PREFLIGHT_STATUS=0 bash "$tmp/install-go-standalone.sh" >"$tmp/install-legacy-queue-pass.out" 2>&1
[[ ! -e "$race_gate" && -f "$race_root/installed" && -e "$MOCK_WRITERS_STARTED" ]]
[[ "$(grep -c '^queue-preflight$' "$MOCK_INSTALL_LOG")" == 3 ]]
[[ $(last_matching_line 'queue-preflight' "$MOCK_INSTALL_LOG") -lt $(first_matching_line '^up$' "$MOCK_INSTALL_LOG") ]]
printf 'PASS standalone install legacy queue preflight before consume and before writers\n'
unset MOCK_INSTALL_SCENARIO MOCK_LEGACY_ROOT MOCK_LEGACY_SHA_COUNT MOCK_SOURCE_SHA MOCK_LATE_LEGACY_SHA GO_LEGACY_CUTOVER_GUARD ICESLAB_DIR ICESLAB_LEGACY_DIR

# A fresh blackhole install defaults to GHCR. Explicit build remains covered
# by the existing scenario through GO_IMAGE_SOURCE=build.
ghcr_root="$tmp/install-ghcr"
ghcr_log="$tmp/install-ghcr.log"
ghcr_build_count="$tmp/install-ghcr-build.count"
ghcr_writers="$ghcr_root/.mock-writers.started"
: >"$ghcr_log"
: >"$ghcr_build_count"
rm -f "$ghcr_writers"
set +e
env -u GO_IMAGE_SOURCE GO_PREPARE_ONLY=1 GO_PROJECT=iceslab-go-ghcr GO_INSTALL_ROOT="$ghcr_root" \
    PANEL_DOMAIN=ghcr.example GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3188 ICESLAB_RELEASE=blackhole \
    MOCK_GO_GHCR=1 MOCK_INSTALL_LOG="$ghcr_log" MOCK_BUILD_COUNT="$ghcr_build_count" \
    MOCK_WRITERS_STARTED="$ghcr_writers" bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-ghcr-prepare.out" 2>&1
ghcr_prepare_status=$?
set -e
if [[ $ghcr_prepare_status != 0 ]]; then
    cat "$tmp/install-ghcr-prepare.out" >&2
    exit 1
fi
[[ -f "$ghcr_root/prepared" && -f "$ghcr_root/prepared.meta" && ! -e "$ghcr_writers" ]]
ghcr_backend="ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000001"
ghcr_frontend="ghcr.io/icecompany-tech/iceslab-frontend@sha256:0000000000000000000000000000000000000000000000000000000000000002"
ghcr_sub="ghcr.io/icecompany-tech/iceslab-sub@sha256:0000000000000000000000000000000000000000000000000000000000000003"
mapfile -t ghcr_image_lines < <(grep -E '^GO_(PANEL|WEB|SUB)_IMAGE=|^GO_IMAGE_SHA=' "$ghcr_root/go.env")
[[ ${#ghcr_image_lines[@]} == 4 ]]
[[ ${ghcr_image_lines[0]} == "GO_PANEL_IMAGE=$ghcr_backend" ]]
[[ ${ghcr_image_lines[1]} == "GO_WEB_IMAGE=$ghcr_frontend" ]]
[[ ${ghcr_image_lines[2]} == "GO_SUB_IMAGE=$ghcr_sub" ]]
[[ ${ghcr_image_lines[3]} == "GO_IMAGE_SHA=$install_sha" ]]
ghcr_image_start=$(grep -n '^GO_PANEL_IMAGE=' "$ghcr_root/go.env" | cut -d: -f1)
mapfile -t ghcr_image_block < <(sed -n "${ghcr_image_start},$((ghcr_image_start + 3))p" "$ghcr_root/go.env")
[[ ${#ghcr_image_block[@]} == 4 && "${ghcr_image_block[*]}" == "${ghcr_image_lines[*]}" ]]
grep -Fxq 'GO_IMAGE_SOURCE=ghcr' "$ghcr_root/go.env"
! grep -q '^GO_NODE_IMAGE=' "$ghcr_root/go.env"
[[ $(grep -c '^ghcr-pull:' "$ghcr_log") == 3 ]]
! grep -Eq '^build:' "$ghcr_log"
grep -Fxq "ghcr-pull:ghcr.io/icecompany-tech/iceslab-backend:sha-${install_sha:0:7}" "$ghcr_log"
grep -Fxq "ghcr-pull:ghcr.io/icecompany-tech/iceslab-frontend:sha-${install_sha:0:7}" "$ghcr_log"
grep -Fxq "ghcr-pull:ghcr.io/icecompany-tech/iceslab-sub:sha-${install_sha:0:7}" "$ghcr_log"

ghcr_env_saved="$tmp/install-ghcr.env.saved"
cp "$ghcr_root/go.env" "$ghcr_env_saved"
for ghcr_bad in wrong-sha missing-sub; do
    bad_log="$tmp/install-ghcr-$ghcr_bad.log"
    bad_writers="$tmp/install-ghcr-$ghcr_bad-writers.started"
    : >"$bad_log"
    rm -f "$bad_writers"
    if [[ $ghcr_bad == wrong-sha ]]; then
        sed -i 's/^GO_IMAGE_SHA=.*/GO_IMAGE_SHA=4444444444444444444444444444444444444444/' "$ghcr_root/go.env"
    else
        sed -i '/^GO_SUB_IMAGE=/d' "$ghcr_root/go.env"
    fi
    set +e
    env -u GO_IMAGE_SOURCE GO_PROJECT=iceslab-go-ghcr GO_INSTALL_ROOT="$ghcr_root" \
        PANEL_DOMAIN=ghcr.example GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3188 ICESLAB_RELEASE=blackhole \
        MOCK_GO_GHCR=1 MOCK_INSTALL_LOG="$bad_log" MOCK_BUILD_COUNT="$ghcr_build_count" \
        MOCK_WRITERS_STARTED="$bad_writers" \
        bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-ghcr-$ghcr_bad.out" 2>&1
    bad_status=$?
    set -e
    [[ $bad_status != 0 && ! -e "$bad_writers" && ! -s "$bad_log" ]]
    cp "$ghcr_env_saved" "$ghcr_root/go.env"
done

private_root="$tmp/install-ghcr-private"
private_log="$tmp/install-ghcr-private.log"
private_build_count="$tmp/install-ghcr-private-build.count"
private_writers="$private_root/.mock-writers.started"
: >"$private_log"
: >"$private_build_count"
rm -f "$private_writers"
set +e
env -u GO_IMAGE_SOURCE GO_PREPARE_ONLY=1 GO_PROJECT=iceslab-go-ghcr-private GO_INSTALL_ROOT="$private_root" \
    PANEL_DOMAIN=ghcr-private.example GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3189 ICESLAB_RELEASE=blackhole \
    MOCK_GO_GHCR=1 MOCK_GO_GHCR_PULL_FAIL=1 MOCK_INSTALL_LOG="$private_log" \
    MOCK_BUILD_COUNT="$private_build_count" MOCK_WRITERS_STARTED="$private_writers" \
    bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-ghcr-private-fail.out" 2>&1
private_fail_status=$?
set -e
[[ $private_fail_status != 0 && ! -e "$private_root/prepared" && ! -e "$private_writers" ]]
grep -q '^ghcr-private-pull-failed:' "$private_log"
set +e
env -u GO_IMAGE_SOURCE GO_PREPARE_ONLY=1 GO_PROJECT=iceslab-go-ghcr-private GO_INSTALL_ROOT="$private_root" \
    PANEL_DOMAIN=ghcr-private.example GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3189 ICESLAB_RELEASE=blackhole \
    MOCK_GO_GHCR=1 MOCK_INSTALL_LOG="$private_log" MOCK_BUILD_COUNT="$private_build_count" \
    MOCK_WRITERS_STARTED="$private_writers" \
    bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-ghcr-private-retry.out" 2>&1
private_retry_status=$?
set -e
if [[ $private_retry_status != 0 ]]; then
    cat "$tmp/install-ghcr-private-retry.out" >&2
    exit 1
fi
[[ -f "$private_root/prepared" && ! -e "$private_writers" ]]
[[ $(grep -c '^ghcr-pull:' "$private_log") == 3 ]]
! grep -Eq '^build:' "$private_log"

for existing in pgdata redisdata edge_data; do
    if env -u GO_IMAGE_SOURCE GO_PROJECT=iceslab-go-ghcr GO_INSTALL_ROOT="$ghcr_root" \
        PANEL_DOMAIN=ghcr.example GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3188 ICESLAB_RELEASE=blackhole \
        MOCK_UNLABELED_VOLUME="iceslab-go-ghcr_$existing" MOCK_GO_GHCR=1 MOCK_INSTALL_LOG="$ghcr_log" \
        MOCK_BUILD_COUNT="$ghcr_build_count" MOCK_WRITERS_STARTED="$ghcr_writers" \
        bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/existing.out" 2>&1; then exit 1; fi
    grep -Fq 'GHCR project volumes already exist' "$tmp/existing.out"
    [[ ! -e "$ghcr_writers" && ! -e "$ghcr_root/installed" ]]
done
ghcr_pull_count=$(grep -c '^ghcr-pull:' "$ghcr_log")
set +e
env -u GO_IMAGE_SOURCE GO_PROJECT=iceslab-go-ghcr GO_INSTALL_ROOT="$ghcr_root" \
    PANEL_DOMAIN=ghcr.example GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3188 ICESLAB_RELEASE=blackhole \
    MOCK_GO_GHCR=1 MOCK_INSTALL_LOG="$ghcr_log" \
    MOCK_BUILD_COUNT="$ghcr_build_count" MOCK_WRITERS_STARTED="$ghcr_writers" \
    bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-ghcr-resume.out" 2>&1
ghcr_resume_status=$?
set -e
if [[ $ghcr_resume_status != 0 ]]; then
    cat "$tmp/install-ghcr-resume.out" >&2
    exit 1
fi
[[ -f "$ghcr_root/installed" && -e "$ghcr_writers" ]]
[[ $(grep -c '^ghcr-pull:' "$ghcr_log") == "$ghcr_pull_count" ]]
! grep -Eq '^build:' "$ghcr_log"
for service in migrate api sub frontend memberships scheduler geo notifications; do
    grep -Fxq "inspected:$service" "$ghcr_log"
done
printf 'PASS default GHCR install, digest env, and no-pull resume\n'

run_bad_install() {
    local root=$1 output=$2
    set +e
    GO_INSTALL_ROOT="$root" bash "$SCRIPT_DIR/../install-go.sh" >"$output" 2>&1
    local status=$?
    set -e
    printf '%s\n' "$status"
}

# GO_INSTALL_ROOT=/ must be rejected before the cutover/install locks or any
# files below the requested root are created.
root_output="$tmp/install-root-boundary.out"
root_lock="$tmp/root-boundary.lock"
set +e
ICESLAB_CUTOVER_LOCK="$root_lock" GO_INSTALL_ROOT=/ \
    bash "$SCRIPT_DIR/../install-go.sh" >"$root_output" 2>&1
root_status=$?
set -e
[[ $root_status == 1 && "$(<"$root_output")" == *'GO_INSTALL_ROOT must not be the filesystem root'* ]]
[[ ! -e "$root_lock" ]]

# Repeated trailing slashes must resolve to one canonical path and the same
# path must be written to prepared.meta before the prepared state is resumed.
slash_parent="$tmp/slash-parent"
slash_input="$slash_parent///iceslab-go-test///"
slash_expected="$slash_parent/iceslab-go-test"
mkdir -p "$slash_parent"
export GO_PROJECT=iceslab-go-slash GO_INSTALL_ROOT="$slash_input" PANEL_DOMAIN=slash.example \
    GO_PANEL_PUBLIC_IP=127.0.0.1 GO_HTTP_PORT=3188 ICESLAB_RELEASE=blackhole GO_BOOT_RECOVERY=0
set +e
GO_PREPARE_ONLY=1 bash "$SCRIPT_DIR/../install-go.sh" >"$tmp/install-slash.out" 2>&1
slash_status=$?
set -e
if [[ $slash_status != 0 ]]; then cat "$tmp/install-slash.out" >&2; exit 1; fi
[[ -f "$slash_expected/prepared.meta" ]]
grep -Fxq "path=$slash_expected" "$slash_expected/prepared.meta"
[[ "$(grep -c '^path=' "$slash_expected/prepared.meta")" == 1 ]]

# Symlinks must be rejected after string normalization, including both a
# single trailing slash and repeated trailing slashes, before pwd -P resolves
# the target directory.
symlink_target="$tmp/symlink-target"
symlink_path="$tmp/symlink-install"
mkdir -p "$symlink_target"
ln -s "$symlink_target" "$symlink_path"
for suffix in / ///; do
    symlink_output="$tmp/symlink-${#suffix}.out"
    symlink_status=$(run_bad_install "$symlink_path$suffix" "$symlink_output")
    [[ $symlink_status == 1 && "$(<"$symlink_output")" == *'GO_INSTALL_ROOT must not be a symlink'* ]]
done

prepare_bad_root="$tmp/prepare-bad"
mkdir -p "$prepare_bad_root/src"
printf '%s\n' "$install_sha" >"$prepare_bad_root/prepared"
: >"$MOCK_INSTALL_LOG"
bad_status=$(run_bad_install "$prepare_bad_root" "$tmp/install-bad.out")
[[ $bad_status == 1 && "$(<"$tmp/install-bad.out")" == *'prepared state is damaged'* ]]
[[ "$(<"$MOCK_INSTALL_LOG")" != *build* && "$(<"$MOCK_INSTALL_LOG")" != *up* ]]

foreign_root="$tmp/prepare-foreign"
mkdir -p "$foreign_root/src"
printf '%s\n' "$install_sha" >"$foreign_root/prepared"
{
    printf 'format=1\n'
    printf 'project=iceslab-go-foreign\n'
    printf 'sha=%s\n' "$install_sha"
    printf 'domain=resume.example\nport=3187\n'
} >"$foreign_root/prepared.meta"
foreign_status=$(run_bad_install "$foreign_root" "$tmp/install-foreign.out")
[[ $foreign_status == 1 && "$(<"$tmp/install-foreign.out")" == *'prepared state is damaged'* ]]

pending_root=$tmp/pending-go
mkdir -p "$pending_root/rollback/recovery"
touch "$pending_root/rollback/recovery/rollback-required"
go_recovery_pending "$pending_root"
! go_writers_stopped "$go_root" iceslab-go-route-legacy

rm -f "$go_root/installed"
[[ $(go_route_state "$go_root" "$legacy_root") == go-incomplete ]]

printf 'PASS Go/legacy command routing\n'
