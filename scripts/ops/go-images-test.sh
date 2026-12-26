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
        if [[ ${MOCK_MODE:-} == mismatch && $image == iceslab-backend ]]; then
            printf '0000000000000000000000000000000000000000\n'
        else
            printf '%s\n' "$MOCK_SHA"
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
printf 'go-images-test=PASS\n'
