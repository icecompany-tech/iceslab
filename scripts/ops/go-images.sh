#!/usr/bin/env bash
set -Eeuo pipefail

die() {
    printf 'go-images: %s\n' "$*" >&2
    exit 1
}

usage() {
    cat >&2 <<'EOF'
usage:
  go-images.sh verify FULL_COMMIT_SHA
  go-images.sh pull FULL_COMMIT_SHA OUTPUT_ENV_FILE
  go-images.sh config PROJECT ENV_FILE

The first two commands use the three image names published by CI. `pull`
writes only verified digest references for the panel and web Compose services.
EOF
    exit 2
}

[[ $# -ge 1 ]] || usage
command=$1
shift

registry=${GO_IMAGE_REGISTRY:-ghcr.io}
owner=${GO_IMAGE_OWNER:-icecompany-tech}
[[ $registry == ghcr.io && $owner == icecompany-tech ]] || die 'GHCR owner and registry are fixed to the CI publisher'

require_sha() {
    [[ $# -eq 1 && $1 =~ ^[0-9a-f]{40}$ ]] || die 'expected a lowercase 40-character commit SHA'
    image_sha=$1
    image_tag="sha-${image_sha:0:7}"
}

image_name() {
    case $1 in
        panel) printf 'iceslab-panel\n' ;;
        web) printf 'iceslab-panel-web\n' ;;
        node) printf 'iceslab-node\n' ;;
        *) die 'unknown Go image role' ;;
    esac
}

image_ref() {
    printf '%s/%s/%s:%s\n' "$registry" "$owner" "$(image_name "$1")" "$image_tag"
}

verified_digest() {
    local role=$1 ref revision digest image
    ref=$(image_ref "$role")
    image=$(image_name "$role")
    if ! digest=$(docker image inspect "$ref" --format '{{range .RepoDigests}}{{println .}}{{end}}' |
        awk -v prefix="$registry/$owner/$image@sha256:" 'index($0, prefix) == 1 { print; exit }'); then
        die "missing local image for $role"
    fi
    [[ $digest =~ ^$registry/$owner/iceslab-(panel|panel-web|node)@sha256:[0-9a-f]{64}$ ]] ||
        die "${role} image has no verified GHCR digest"
    revision=$(docker image inspect "$digest" --format '{{index .Config.Labels "org.opencontainers.image.revision"}}') ||
        die "${role} digest cannot be inspected"
    [[ $revision == "$image_sha" ]] || die "${role} digest revision does not match the requested commit"
    printf '%s\n' "$digest"
}

verify_images() {
    local role
    declare -gA verified_digests=()
    for role in panel web node; do
        verified_digests[$role]=$(verified_digest "$role")
    done
}

write_env() {
    local output=$1 panel web node parent tmp
    [[ $output = /* && $output != / ]] || die 'OUTPUT_ENV_FILE must be an absolute non-root path'
    parent=${output%/*}
    [[ -n $parent && -d $parent && ! -L $parent ]] || die 'OUTPUT_ENV_FILE parent must be a real directory'
    [[ $(readlink -f -- "$parent") == "$parent" ]] || die 'OUTPUT_ENV_FILE parent must not traverse a symlink'
    [[ ! -L $output && (! -e $output || -f $output) ]] || die 'OUTPUT_ENV_FILE must be a regular non-symlink file'
    umask 077
    panel=${verified_digests[panel]}
    web=${verified_digests[web]}
    node=${verified_digests[node]}
    tmp=$(mktemp "$parent/.go-images.XXXXXXXX") || die 'cannot create private output file'
    if ! {
        printf 'GO_PANEL_IMAGE=%s\n' "$panel"
        printf 'GO_WEB_IMAGE=%s\n' "$web"
        printf 'GO_NODE_IMAGE=%s\n' "$node"
        printf 'GO_IMAGE_SHA=%s\n' "$image_sha"
    } >"$tmp"; then
        rm -f -- "$tmp"
        die 'cannot write verified image env'
    fi
    mv -f -- "$tmp" "$output"
}

validate_config_json() {
    local config_file panel_image web_image image_sha rc
    panel_image=$1
    web_image=$2
    image_sha=$3
    config_file=$(mktemp) || die 'cannot create private Compose JSON file'
    cat >"$config_file"
    set +e
    python3 - "$config_file" "$panel_image" "$web_image" "$image_sha" <<'PY'
import json
import sys

config = json.load(open(sys.argv[1], encoding="utf-8"))
expected_panel, expected_web, expected_sha = sys.argv[2:]
services = config.get("services")
expected = {"postgres", "redis", "migrate", "api", "sub", "frontend",
            "memberships", "scheduler", "geo", "notifications"}
if not isinstance(services, dict) or set(services) != expected:
    raise SystemExit("Go GHCR Compose has an unexpected service inventory")
if any("build" in service for service in services.values()):
    raise SystemExit("Go GHCR Compose still contains a build key")
if any(service.get("pull_policy") != "never" for service in services.values()):
    raise SystemExit("Go GHCR Compose permits an implicit pull")
if any(name in services for name in ("backend", "legacy", "panel-backend")):
    raise SystemExit("legacy service is present in Go GHCR Compose")

for name in ("migrate", "api", "sub", "memberships", "scheduler", "geo", "notifications"):
    image = services[name].get("image", "")
    if image != expected_panel:
        raise SystemExit("a Go service is not pinned to the verified panel digest")
for name in ("frontend",):
    image = services[name].get("image", "")
    if image != expected_web:
        raise SystemExit("frontend is not pinned to the verified web digest")

ports = services["api"].get("ports", [])
if len(ports) != 1 or ports[0].get("host_ip") != "127.0.0.1":
    raise SystemExit("Go API is not loopback-only")
for name in ("postgres", "redis", "api", "sub", "frontend"):
    if "healthcheck" not in services[name]:
        raise SystemExit("required healthcheck is missing")
volumes = config.get("volumes", {})
if not isinstance(volumes, dict) or set(volumes) != {"pgdata", "redisdata"}:
    raise SystemExit("unexpected Compose volume inventory")
if any(value.get("external", False) for value in volumes.values()):
    raise SystemExit("external or foreign Compose volume is enabled")
if not (len(expected_sha) == 40 and all(char in "0123456789abcdef" for char in expected_sha)):
    raise SystemExit("protected image SHA is invalid")
print("go-ghcr-compose-config=PASS")
PY
    rc=$?
    set -e
    rm -f -- "$config_file"
    return "$rc"
}

read_env_field() {
    local env_file=$1 key=$2 count value
    count=$(awk -F= -v key="$key" '$1 == key { count++ } END { print count + 0 }' "$env_file")
    [[ $count == 1 ]] || die "protected env is missing or duplicates $key"
    value=$(awk -F= -v key="$key" '$1 == key { value = substr($0, index($0, "=") + 1); sub(/\r$/, "", value); print value; exit }' "$env_file")
    [[ -n $value ]] || die "protected env has an empty $key"
    printf '%s\n' "$value"
}

secure_env_file() {
    local path=$1 parent
    [[ $path = /* && -f $path && ! -L $path ]] || die 'ENV_FILE must be an absolute regular non-symlink file'
    parent=${path%/*}
    [[ -d $parent && ! -L $parent && $(readlink -f -- "$parent") == "$parent" ]] ||
        die 'ENV_FILE parent must not traverse a symlink'
}

verify_protected_digest() {
    local role=$1 digest=$2 revision
    revision=$(docker image inspect "$digest" --format '{{index .Config.Labels "org.opencontainers.image.revision"}}') ||
        die "protected $role digest is not available locally"
    [[ $revision == "$image_sha" ]] || die "protected $role digest revision changed"
}

case $command in
    verify)
        [[ $# -eq 1 ]] || usage
        require_sha "$1"
        command -v docker >/dev/null 2>&1 || die 'docker is unavailable'
        verify_images
        printf 'go-ghcr-images=PASS\n'
        ;;
    pull)
        [[ $# -eq 2 ]] || usage
        require_sha "$1"
        output=$2
        command -v docker >/dev/null 2>&1 || die 'docker is unavailable'
        for role in panel web node; do docker pull "$(image_ref "$role")" >/dev/null; done
        verify_images
        write_env "$output"
        printf 'go-ghcr-images=PASS\n'
        ;;
    config)
        [[ $# -eq 2 ]] || usage
        project=$1
        env_file=$2
        [[ $project =~ ^[a-z0-9][a-z0-9_-]*$ ]] || die 'invalid Compose project'
        secure_env_file "$env_file"
        image_sha=$(read_env_field "$env_file" GO_IMAGE_SHA)
        [[ $image_sha =~ ^[0-9a-f]{40}$ ]] || die 'protected GO_IMAGE_SHA is invalid'
        panel_image=$(read_env_field "$env_file" GO_PANEL_IMAGE)
        web_image=$(read_env_field "$env_file" GO_WEB_IMAGE)
        node_image=$(read_env_field "$env_file" GO_NODE_IMAGE)
        [[ $panel_image =~ ^ghcr\.io/icecompany-tech/iceslab-panel@sha256:[0-9a-f]{64}$ ]] || die 'protected panel digest is invalid'
        [[ $web_image =~ ^ghcr\.io/icecompany-tech/iceslab-panel-web@sha256:[0-9a-f]{64}$ ]] || die 'protected web digest is invalid'
        [[ $node_image =~ ^ghcr\.io/icecompany-tech/iceslab-node@sha256:[0-9a-f]{64}$ ]] || die 'protected node digest is invalid'
        command -v docker >/dev/null 2>&1 || die 'docker is unavailable'
        verify_protected_digest panel "$panel_image"
        verify_protected_digest web "$web_image"
        verify_protected_digest node "$node_image"
        compose=(docker compose -p "$project" --env-file "$env_file"
            -f docker-compose.go.yml -f docker-compose.go-ghcr.yml)
        clean_env=(env -i "PATH=$PATH" "HOME=${HOME:-}" "DOCKER_CONFIG=${DOCKER_CONFIG:-}")
        for docker_env in DOCKER_HOST DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH; do
            [[ -n ${!docker_env:-} ]] && clean_env+=("$docker_env=${!docker_env}")
        done
        "${clean_env[@]}" "${compose[@]}" config --quiet
        "${clean_env[@]}" "${compose[@]}" config --format json |
            validate_config_json "$panel_image" "$web_image" "$image_sha"
        ;;
    *) usage ;;
esac
