#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
mock_dir="$tmp/mock"
mkdir -p "$mock_dir"

cat >"$mock_dir/docker" <<'MOCK'
#!/usr/bin/env bash
set -Eeuo pipefail
if [[ ${1:-} == image && ${2:-} == inspect ]]; then
    ref=$3
    case $ref in
        *frontend*) image=iceslab-frontend ;;
        *sub*) image=iceslab-sub ;;
        *node*) image=iceslab-node ;;
        *) image=iceslab-backend ;;
    esac
    if [[ ${MOCK_MODE:-} == missing && $image == iceslab-sub && $ref != *@sha256:* ]]; then
        exit 1
    fi
    if [[ ${5:-} == '{{index .Config.Labels "org.opencontainers.image.revision"}}' ]]; then
        if [[ ${MOCK_MODE:-} == mixed-ui && $image == iceslab-frontend && $ref == *@sha256:* ]]; then
            printf '%s8\n' "${MOCK_SHA:0:39}"
        elif [[ ${MOCK_MODE:-} == mismatch && $image == iceslab-backend ]]; then
            printf '0000000000000000000000000000000000000000\n'
        else
            printf '%s\n' "$MOCK_SHA"
        fi
    elif [[ ${5:-} == '{{.Id}}' ]]; then
        if [[ ${MOCK_MODE:-} == bad-id && $image == iceslab-sub ]]; then
            printf 'not-an-image-id\n'
        elif [[ ${MOCK_MODE:-} == duplicate-id ]]; then
            printf 'sha256:%064d\n' 0
        else
            case $image in
                iceslab-backend) printf 'sha256:%064d\n' 0 ;;
                iceslab-frontend) printf 'sha256:%063d1\n' 0 ;;
                iceslab-sub) printf 'sha256:%063d2\n' 0 ;;
                iceslab-node) printf 'sha256:%063d3\n' 0 ;;
            esac
        fi
    elif [[ ${5:-} == '{{json .Config.Cmd}}' ]]; then
        if [[ ${MOCK_MODE:-} == bad-command && $image == ${MOCK_BAD_COMMAND_IMAGE:-} ]]; then
            printf '["wrong"]\n'
        else
            case $image in
                iceslab-backend) printf '["api"]\n' ;;
                iceslab-frontend) printf '["nginx","-g","daemon off;"]\n' ;;
                iceslab-sub) printf '["sub"]\n' ;;
                iceslab-node) printf 'null\n' ;;
            esac
        fi
    elif [[ ${5:-} == '{{json .Config.Entrypoint}}' ]]; then
        if [[ ${MOCK_MODE:-} == bad-entrypoint && $image == ${MOCK_BAD_COMMAND_IMAGE:-} ]]; then
            printf '["wrong-entrypoint"]\n'
        else
            case $image in
                iceslab-backend|iceslab-sub) printf '["iceslab"]\n' ;;
                iceslab-frontend) printf '["/docker-entrypoint.sh"]\n' ;;
                iceslab-node) printf '["/usr/local/bin/iceslab-node"]\n' ;;
            esac
        fi
    else
        case $image in
            iceslab-backend) printf 'ghcr.io/icecompany-tech/iceslab-backend@sha256:%064d\n' 0 ;;
            iceslab-frontend) printf 'ghcr.io/icecompany-tech/iceslab-frontend@sha256:%064d\n' 1 ;;
            iceslab-sub) printf 'ghcr.io/icecompany-tech/iceslab-sub@sha256:%064d\n' 2 ;;
            iceslab-node) printf 'ghcr.io/icecompany-tech/iceslab-node@sha256:%064d\n' 3 ;;
        esac
    fi
    exit 0
fi
if [[ ${1:-} == pull ]]; then
    [[ -z ${MOCK_PULL_LOG:-} ]] || printf '%s\n' "${2:-}" >>"$MOCK_PULL_LOG"
    [[ ${MOCK_MODE:-} != private ]] || exit 1
    exit 0
fi
if [[ ${1:-} == compose ]]; then
    case " $* " in
        *' config --quiet '*) exit 0 ;;
        *' config --format json '*) cat "$(dirname -- "$0")/config.json" ; exit 0 ;;
    esac
fi
exit 2
MOCK
chmod 700 "$mock_dir/docker"

sha=0123456789abcdef0123456789abcdef01234567
export MOCK_SHA=$sha
export PATH="$mock_dir:$PATH"
run_expect_fail() {
    if "$@" >/dev/null 2>&1; then
        printf 'unexpected PASS: %s\n' "$*" >&2
        exit 1
    fi
}

bash "$root/scripts/ops/go-images.sh" verify "$sha"
MOCK_MODE=mismatch run_expect_fail bash "$root/scripts/ops/go-images.sh" verify "$sha"
MOCK_MODE=missing run_expect_fail bash "$root/scripts/ops/go-images.sh" verify "$sha"

images_env="$tmp/images.env"
bash "$root/scripts/ops/go-images.sh" pull "$sha" "$images_env"
grep -Fx "GO_IMAGE_SHA=$sha" "$images_env" >/dev/null
grep -Fx 'GO_PANEL_IMAGE=ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000' "$images_env" >/dev/null
grep -Fx 'GO_SUB_IMAGE=ghcr.io/icecompany-tech/iceslab-sub@sha256:0000000000000000000000000000000000000000000000000000000000000002' "$images_env" >/dev/null

panel_env="$tmp/panel.env"
panel_pull_log="$tmp/panel-pulls.log"
: >"$panel_pull_log"
MOCK_PULL_LOG="$panel_pull_log" bash "$root/scripts/ops/go-images.sh" pull-panel "$sha" "$panel_env"
[[ $(wc -l <"$panel_pull_log" | tr -d ' ') == 3 ]]
! grep -F 'iceslab-node' "$panel_pull_log" >/dev/null
[[ $(wc -l <"$panel_env" | tr -d ' ') == 4 ]]
grep -Fx "GO_PANEL_IMAGE=ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000" "$panel_env" >/dev/null
grep -Fx "GO_WEB_IMAGE=ghcr.io/icecompany-tech/iceslab-frontend@sha256:0000000000000000000000000000000000000000000000000000000000000001" "$panel_env" >/dev/null
grep -Fx "GO_SUB_IMAGE=ghcr.io/icecompany-tech/iceslab-sub@sha256:0000000000000000000000000000000000000000000000000000000000000002" "$panel_env" >/dev/null
grep -Fx "GO_IMAGE_SHA=$sha" "$panel_env" >/dev/null
panel_ids=$(bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$panel_env")
[[ $panel_ids =~ ^sha256:[0-9a-f]{64}\ sha256:[0-9a-f]{64}\ sha256:[0-9a-f]{64}$ ]]
[[ $(wc -w <<<"$panel_ids" | tr -d ' ') == 3 ]]
[[ $(tr ' ' '\n' <<<"$panel_ids" | sort -u | wc -l | tr -d ' ') == 3 ]]
if panel_error=$(MOCK_MODE=missing bash "$root/scripts/ops/go-images.sh" pull-panel "$sha" "$tmp/missing-panel.env" 2>&1); then
    printf 'missing panel unexpectedly accepted\n' >&2
    exit 1
fi
[[ $panel_error == *'missing local image for sub'* ]]
if panel_error=$(MOCK_MODE=private bash "$root/scripts/ops/go-images.sh" pull-panel "$sha" "$tmp/private-panel.env" 2>&1); then
    printf 'private panel unexpectedly accepted\n' >&2
    exit 1
fi
[[ $panel_error == *'cannot pull panel image'* ]]
MOCK_MODE=mismatch run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$panel_env"
MOCK_MODE=bad-id run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$panel_env"
MOCK_MODE=duplicate-id run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$panel_env"
for bad_image in iceslab-backend iceslab-frontend iceslab-sub; do
    run_expect_fail env MOCK_MODE=bad-command MOCK_BAD_COMMAND_IMAGE="$bad_image" \
        bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$panel_env"
    run_expect_fail env MOCK_MODE=bad-entrypoint MOCK_BAD_COMMAND_IMAGE="$bad_image" \
        bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$panel_env"
done
sha_b=abcdef0123456789abcdef0123456789abcdef01
sed "s/GO_IMAGE_SHA=$sha/GO_IMAGE_SHA=$sha_b/" "$panel_env" >"$tmp/wrong-sha.env"
run_expect_fail env MOCK_SHA="$sha_b" bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$tmp/wrong-sha.env"
{ cat "$panel_env"; printf '%s\n' "GO_PANEL_IMAGE=$(awk -F= '$1 == \"GO_PANEL_IMAGE\" { print substr($0, index($0, \"=\") + 1); exit }' "$panel_env")"; } >"$tmp/duplicate.env"
run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$tmp/duplicate.env"
sed 's#GO_PANEL_IMAGE=ghcr.io/icecompany-tech/iceslab-backend@#GO_PANEL_IMAGE=ghcr.io/icecompany-tech/iceslab-frontend@#' \
    "$panel_env" >"$tmp/wrong-name.env"
run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$tmp/wrong-name.env"
for key in GO_PANEL_IMAGE GO_WEB_IMAGE GO_SUB_IMAGE; do
    sed "s#^$key=.*#$key=docker.io/foreign/iceslab-${key#GO_}@sha256:0000000000000000000000000000000000000000000000000000000000000000#" \
        "$panel_env" >"$tmp/foreign-${key}.env"
    run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$tmp/foreign-${key}.env"
done
run_expect_fail bash "$root/scripts/ops/go-images.sh" pull-panel "$sha" "$panel_env"
sed 's/^GO_WEB_IMAGE=/export GO_WEB_IMAGE=/' "$panel_env" >"$tmp/export-web.env"
run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$tmp/export-web.env"
{ cat "$panel_env"; echo 'export GO_WEB_IMAGE=wrong'; } >"$tmp/export-alias.env"
run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$tmp/export-alias.env"
alias_id=0
for alias in 'GO_WEB_IMAGE =wrong' 'GO_WEB_IMAGE:wrong' ' GO_WEB_IMAGE=wrong' '  export GO_WEB_IMAGE=wrong'; do
    alias_id=$((alias_id + 1))
    alias_file="$tmp/alias-$alias_id.env"
    { cat "$panel_env"; echo "$alias"; } >"$alias_file"
    run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$alias_file"
done
for bad_value in 'invalid value' 'invalid:value'; do
    for key in GO_PANEL_IMAGE GO_WEB_IMAGE GO_SUB_IMAGE GO_IMAGE_SHA; do
        sed "s#^$key=.*#$key=$bad_value#" "$panel_env" >"$tmp/invalid-${key}-${bad_value//[^a-z]/}.env"
        run_expect_fail bash "$root/scripts/ops/go-images.sh" verify-panel "$sha" "$tmp/invalid-${key}-${bad_value//[^a-z]/}.env"
    done
done

cat >"$mock_dir/config.json" <<'JSON'
{
  "services": {
    "postgres": {"pull_policy": "never", "healthcheck": {}},
    "redis": {"pull_policy": "never", "healthcheck": {}},
    "migrate": {"image": "ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000", "pull_policy": "never"},
    "api": {"image": "ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000", "pull_policy": "never", "ports": [{"host_ip": "127.0.0.1"}], "healthcheck": {}},
    "sub": {"image": "ghcr.io/icecompany-tech/iceslab-sub@sha256:0000000000000000000000000000000000000000000000000000000000000002", "pull_policy": "never", "healthcheck": {}},
    "frontend": {"image": "ghcr.io/icecompany-tech/iceslab-frontend@sha256:0000000000000000000000000000000000000000000000000000000000000001", "pull_policy": "never", "healthcheck": {}},
    "memberships": {"image": "ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000", "pull_policy": "never"},
    "scheduler": {"image": "ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000", "pull_policy": "never"},
    "geo": {"image": "ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000", "pull_policy": "never"},
    "notifications": {"image": "ghcr.io/icecompany-tech/iceslab-backend@sha256:0000000000000000000000000000000000000000000000000000000000000000", "pull_policy": "never"}
  },
  "volumes": {"pgdata": {}, "redisdata": {}}
}
JSON
compose_env="$tmp/compose.env"
{
    printf '%s\n' \
        'GO_PG_USER=postgres' \
        'GO_PG_PASSWORD=synthetic' \
        'GO_PG_DATABASE=iceslab' \
        'GO_JWT_SECRET=synthetic' \
        'GO_PUBLIC_URL=https://panel.invalid' \
        'GO_PANEL_PUBLIC_IP=127.0.0.1' \
        'GO_TLS_DIR=/tmp/iceslab-tls' \
        'GO_HTTP_PORT=28080'
    cat "$images_env"
} >"$compose_env"
bash "$root/scripts/ops/go-images.sh" config arch-go07 "$compose_env"
GO_PANEL_IMAGE=bad GO_WEB_IMAGE=bad GO_SUB_IMAGE=bad GO_NODE_IMAGE=bad \
    bash "$root/scripts/ops/go-images.sh" config arch-go07 "$compose_env"
sed 's#GO_WEB_IMAGE=.*#GO_WEB_IMAGE=ghcr.io/icecompany-tech/iceslab-frontend@sha256:ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff#' \
    "$compose_env" >"$tmp/bad-compose.env"
run_expect_fail bash "$root/scripts/ops/go-images.sh" config arch-go07 "$tmp/bad-compose.env"
# The short tag is identical. Only the final digit of the frontend's
# full revision differs, and the last verified environment must survive.
printf 'keep\n' >"$tmp/last-good.env"
for mode in verify pull config; do
    case $mode in
        verify) args=(verify "$sha") ;;
        pull) args=(pull "$sha" "$tmp/last-good.env") ;;
        config) args=(config arch-go07 "$compose_env") ;;
    esac
    if output=$(MOCK_MODE=mixed-ui bash "$root/scripts/ops/go-images.sh" "${args[@]}" 2>&1); then
        printf 'mixed UI unexpectedly accepted by %s\n' "$mode" >&2
        exit 1
    fi
    [[ $output == *'web digest revision'* && $output != *'PASS'* && $(<"$tmp/last-good.env") == keep ]]
done
printf 'PASS I3 GHCR mixed UI blocked by verify, pull and config\n'
printf 'go-images-test=PASS\n'
