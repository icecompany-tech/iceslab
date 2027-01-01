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
  go-images.sh pull-panel FULL_COMMIT_SHA OUTPUT_ENV_FILE
  go-images.sh verify-panel FULL_COMMIT_SHA ENV_FILE
  go-images.sh config PROJECT ENV_FILE

The first two commands use the four image names published by CI. `pull`
writes only verified digest references for backend, frontend, sub and node.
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
        panel) printf 'iceslab-backend\n' ;;
        web) printf 'iceslab-frontend\n' ;;
        sub) printf 'iceslab-sub\n' ;;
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
    [[ $digest =~ ^$registry/$owner/iceslab-(backend|frontend|sub|node)@sha256:[0-9a-f]{64}$ ]] ||
        die "${role} image has no verified GHCR digest"
    revision=$(docker image inspect "$digest" --format '{{index .Config.Labels "org.opencontainers.image.revision"}}') ||
        die "${role} digest cannot be inspected"
    [[ $revision == "$image_sha" ]] || die "${role} digest revision does not match the requested commit"
    printf '%s\n' "$digest"
}

verify_images() {
    local role
    declare -gA verified_digests=()
    for role in panel web sub node; do
        verified_digests[$role]=$(verified_digest "$role")
    done
}

write_env() {
    local output=$1 panel web sub node parent tmp
    [[ $output = /* && $output != / ]] || die 'OUTPUT_ENV_FILE must be an absolute non-root path'
    parent=${output%/*}
    [[ -n $parent && -d $parent && ! -L $parent ]] || die 'OUTPUT_ENV_FILE parent must be a real directory'
    [[ $(readlink -f -- "$parent") == "$parent" ]] || die 'OUTPUT_ENV_FILE parent must not traverse a symlink'
    [[ ! -L $output && (! -e $output || -f $output) ]] || die 'OUTPUT_ENV_FILE must be a regular non-symlink file'
    umask 077
    panel=${verified_digests[panel]}
    web=${verified_digests[web]}
    sub=${verified_digests[sub]}
    node=${verified_digests[node]}
    tmp=$(mktemp "$parent/.go-images.XXXXXXXX") || die 'cannot create private output file'
    if ! {
        printf 'GO_PANEL_IMAGE=%s\n' "$panel"
        printf 'GO_WEB_IMAGE=%s\n' "$web"
        printf 'GO_SUB_IMAGE=%s\n' "$sub"
        printf 'GO_NODE_IMAGE=%s\n' "$node"
        printf 'GO_IMAGE_SHA=%s\n' "$image_sha"
    } >"$tmp"; then
        rm -f -- "$tmp"
        die 'cannot write verified image env'
    fi
    mv -f -- "$tmp" "$output"
}

write_panel_env() {
    local output=$1 panel web sub parent tmp
    [[ $output = /* && $output != / ]] || die 'OUTPUT_ENV_FILE must be an absolute non-root path'
    parent=${output%/*}
    [[ -n $parent && -d $parent && ! -L $parent ]] || die 'OUTPUT_ENV_FILE parent must be a real directory'
    [[ $(readlink -f -- "$parent") == "$parent" ]] || die 'OUTPUT_ENV_FILE parent must not traverse a symlink'
    [[ ! -e $output && ! -L $output ]] || die 'OUTPUT_ENV_FILE must not already exist'
    umask 077
    panel=${verified_digests[panel]}
    web=${verified_digests[web]}
    sub=${verified_digests[sub]}
    tmp=$(mktemp "$parent/.go-images-panel.XXXXXXXX") || die 'cannot create private output file'
    if ! {
        printf 'GO_PANEL_IMAGE=%s\n' "$panel"
        printf 'GO_WEB_IMAGE=%s\n' "$web"
        printf 'GO_SUB_IMAGE=%s\n' "$sub"
        printf 'GO_IMAGE_SHA=%s\n' "$image_sha"
    } >"$tmp"; then
        rm -f -- "$tmp"
        die 'cannot write verified panel image env'
    fi
    if ! ln -T -- "$tmp" "$output"; then
        rm -f -- "$tmp"
        die 'OUTPUT_ENV_FILE appeared or cannot be installed atomically'
    fi
    rm -f -- "$tmp" || die 'cannot remove private output file'
}

validate_config_json() {
    local config_file panel_image web_image sub_image node_image image_sha rc
    panel_image=$1
    web_image=$2
    sub_image=$3
    node_image=$4
    image_sha=$5
    config_file=$(mktemp) || die 'cannot create private Compose JSON file'
    cat >"$config_file"
    set +e
    python3 - "$config_file" "$panel_image" "$web_image" "$sub_image" "$node_image" "$image_sha" <<'PY'
import json
import sys

config = json.load(open(sys.argv[1], encoding="utf-8"))
expected_panel, expected_web, expected_sub, expected_node, expected_sha = sys.argv[2:]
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

for name in ("migrate", "api", "memberships", "scheduler", "geo", "notifications"):
    image = services[name].get("image", "")
    if image != expected_panel:
        raise SystemExit("a Go service is not pinned to the verified panel digest")
if services["sub"].get("image", "") != expected_sub:
    raise SystemExit("sub is not pinned to the verified sub digest")
if services["frontend"].get("image", "") != expected_web:
    raise SystemExit("frontend is not pinned to the verified web digest")
for value, suffix in ((expected_panel, "iceslab-backend"),
                      (expected_web, "iceslab-frontend"),
                      (expected_sub, "iceslab-sub"),
                      (expected_node, "iceslab-node")):
    if not value.startswith("ghcr.io/icecompany-tech/" + suffix + "@sha256:"):
        raise SystemExit("an image digest has the wrong GHCR repository")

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
    local env_file=$1 key=$2
    # Reject Compose aliases as well as duplicate canonical assignments.
    awk -v key="$key" '
        $0 ~ ("^[[:space:]]*(export[[:space:]]+)?" key "([[:space:]:=]|$)") {
            if (++seen > 1 || index($0, key "=") != 1) exit 1
            value = substr($0, length(key) + 2)
            sub(/\r$/, "", value)
        }
        END {
            if (seen != 1 || !length(value)) exit 1
            print value
        }
    ' "$env_file" || die "missing, malformed or duplicate $key"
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

pull_panel_images() {
    local role ref
    for role in panel web sub; do
        ref=$(image_ref "$role")
        if ! docker pull "$ref" >/dev/null 2>&1; then
            die "cannot pull $role image; GHCR may be private or the revision is missing"
        fi
    done
    declare -gA verified_digests=()
    for role in panel web sub; do
        verified_digests[$role]=$(verified_digest "$role")
    done
}

image_id_for_digest() {
    local role=$1 digest=$2 image_id
    image_id=$(docker image inspect "$digest" --format '{{.Id}}') ||
        die "protected $role digest is not available locally"
    [[ $image_id =~ ^sha256:[0-9a-f]{64}$ ]] || die "protected $role image ID is invalid"
    printf '%s\n' "$image_id"
}

verify_protected_runtime() {
    local role=$1 digest=$2 expected_cmd expected_entrypoint actual_cmd actual_entrypoint
    case $role in
        panel)
            expected_cmd='["api"]'
            expected_entrypoint='["iceslab"]'
            ;;
        web)
            expected_cmd='["nginx","-g","daemon off;"]'
            expected_entrypoint='["/docker-entrypoint.sh"]'
            ;;
        sub)
            expected_cmd='["sub"]'
            expected_entrypoint='["iceslab"]'
            ;;
        *) die 'unknown protected panel runtime role' ;;
    esac
    actual_cmd=$(docker image inspect "$digest" --format '{{json .Config.Cmd}}') ||
        die "protected $role Cmd cannot be inspected"
    [[ $actual_cmd == "$expected_cmd" ]] || die "protected $role Cmd changed"
    actual_entrypoint=$(docker image inspect "$digest" --format '{{json .Config.Entrypoint}}') ||
        die "protected $role Entrypoint cannot be inspected"
    [[ $actual_entrypoint == "$expected_entrypoint" ]] || die "protected $role Entrypoint changed"
}

verify_panel_env() {
    local env_file=$1 panel_image web_image sub_image panel_id web_id sub_id expected_sha
    expected_sha=$image_sha
    image_sha=$(read_env_field "$env_file" GO_IMAGE_SHA)
    [[ $image_sha =~ ^[0-9a-f]{40}$ && $image_sha == "$expected_sha" ]] ||
        die 'protected GO_IMAGE_SHA does not match the requested commit'
    panel_image=$(read_env_field "$env_file" GO_PANEL_IMAGE)
    web_image=$(read_env_field "$env_file" GO_WEB_IMAGE)
    sub_image=$(read_env_field "$env_file" GO_SUB_IMAGE)
    [[ $panel_image =~ ^ghcr\.io/icecompany-tech/iceslab-backend@sha256:[0-9a-f]{64}$ ]] || die 'protected backend digest is invalid'
    [[ $web_image =~ ^ghcr\.io/icecompany-tech/iceslab-frontend@sha256:[0-9a-f]{64}$ ]] || die 'protected frontend digest is invalid'
    [[ $sub_image =~ ^ghcr\.io/icecompany-tech/iceslab-sub@sha256:[0-9a-f]{64}$ ]] || die 'protected sub digest is invalid'
    [[ $panel_image != "$web_image" && $panel_image != "$sub_image" && $web_image != "$sub_image" ]] ||
        die 'protected panel image digests must be distinct'
    verify_protected_digest panel "$panel_image"
    verify_protected_digest web "$web_image"
    verify_protected_digest sub "$sub_image"
    verify_protected_runtime panel "$panel_image"
    verify_protected_runtime web "$web_image"
    verify_protected_runtime sub "$sub_image"
    panel_id=$(image_id_for_digest panel "$panel_image")
    web_id=$(image_id_for_digest web "$web_image")
    sub_id=$(image_id_for_digest sub "$sub_image")
    [[ $panel_id != "$web_id" && $panel_id != "$sub_id" && $web_id != "$sub_id" ]] ||
        die 'protected panel image IDs must be distinct'
    printf '%s %s %s\n' "$panel_id" "$web_id" "$sub_id"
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
        for role in panel web sub node; do docker pull "$(image_ref "$role")" >/dev/null; done
        verify_images
        write_env "$output"
        printf 'go-ghcr-images=PASS\n'
        ;;
    pull-panel)
        [[ $# -eq 2 ]] || usage
        require_sha "$1"
        output=$2
        command -v docker >/dev/null 2>&1 || die 'docker is unavailable'
        pull_panel_images
        write_panel_env "$output"
        printf 'go-ghcr-panel-images=PASS\n'
        ;;
    verify-panel)
        [[ $# -eq 2 ]] || usage
        require_sha "$1"
        env_file=$2
        secure_env_file "$env_file"
        command -v docker >/dev/null 2>&1 || die 'docker is unavailable'
        verify_panel_env "$env_file"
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
        sub_image=$(read_env_field "$env_file" GO_SUB_IMAGE)
        node_image=$(read_env_field "$env_file" GO_NODE_IMAGE)
        [[ $panel_image =~ ^ghcr\.io/icecompany-tech/iceslab-backend@sha256:[0-9a-f]{64}$ ]] || die 'protected backend digest is invalid'
        [[ $web_image =~ ^ghcr\.io/icecompany-tech/iceslab-frontend@sha256:[0-9a-f]{64}$ ]] || die 'protected frontend digest is invalid'
        [[ $sub_image =~ ^ghcr\.io/icecompany-tech/iceslab-sub@sha256:[0-9a-f]{64}$ ]] || die 'protected sub digest is invalid'
        [[ $node_image =~ ^ghcr\.io/icecompany-tech/iceslab-node@sha256:[0-9a-f]{64}$ ]] || die 'protected node digest is invalid'
        command -v docker >/dev/null 2>&1 || die 'docker is unavailable'
        verify_protected_digest panel "$panel_image"
        verify_protected_digest web "$web_image"
        verify_protected_digest sub "$sub_image"
        verify_protected_digest node "$node_image"
        compose=(docker compose -p "$project" --env-file "$env_file"
            -f docker-compose.go.yml -f docker-compose.go-ghcr.yml)
        clean_env=(env -i "PATH=$PATH" "HOME=${HOME:-}" "DOCKER_CONFIG=${DOCKER_CONFIG:-}")
        for docker_env in DOCKER_HOST DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH; do
            [[ -n ${!docker_env:-} ]] && clean_env+=("$docker_env=${!docker_env}")
        done
        "${clean_env[@]}" "${compose[@]}" config --quiet
        "${clean_env[@]}" "${compose[@]}" config --format json |
            validate_config_json "$panel_image" "$web_image" "$sub_image" "$node_image" "$image_sha"
        ;;
    *) usage ;;
esac
