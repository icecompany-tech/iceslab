#!/usr/bin/env bash
# Fresh Go install. A prepared release can be started later with the same command.
set -Eeuo pipefail
umask 077
die() { printf 'iceslab: %s\n' "$*" >&2; exit 1; }
[[ $EUID == 0 ]] || die 'run as root'
for tool in docker git curl openssl getent flock python3 sha256sum; do
    command -v "$tool" >/dev/null || die "missing $tool"
done
docker compose version >/dev/null
docker info >/dev/null
release=${ICESLAB_RELEASE-blackhole}
[[ $release == blackhole || $release =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || die 'invalid ICESLAB_RELEASE'
repo=https://github.com/icecompany-tech/iceslab.git
domain=${PANEL_DOMAIN:?set PANEL_DOMAIN}
[[ $domain =~ ^[a-zA-Z0-9][a-zA-Z0-9.-]*\.[a-zA-Z]{2,}$ ]] || die 'invalid panel domain'
project=${GO_PROJECT:-iceslab-go}
[[ $project =~ ^iceslab-go(-[a-z0-9]+)*$ ]] || die 'invalid project name'
base_input=${GO_INSTALL_ROOT:-/opt/$project}
[[ "$base_input" = /* ]] || die 'GO_INSTALL_ROOT must be an absolute path'
normalize_install_path() {
    local path=$1
    while [[ "$path" != / && "$path" == */ ]]; do path=${path%/}; done
    [[ -n "$path" ]] || path=/
    printf '%s\n' "$path"
}
base_input=$(normalize_install_path "$base_input") || die 'cannot normalize GO_INSTALL_ROOT'
[[ "$base_input" != / ]] || die 'GO_INSTALL_ROOT must not be the filesystem root'
[[ ! -L "$base_input" ]] || die 'GO_INSTALL_ROOT must not be a symlink'
canonical_install_path() {
    local path=$1 parent leaf
    path=$(normalize_install_path "$path") || return 1
    if [[ -e "$path" ]]; then
        (cd -- "$path" && pwd -P)
    else
        parent=$(cd -- "$(dirname -- "$path")" && pwd -P) || return 1
        leaf=$(basename -- "$path")
        [[ -n "$leaf" && "$leaf" != . && "$leaf" != .. ]] || return 1
        if [[ "$parent" == / ]]; then
            printf '/%s\n' "$leaf"
        else
            printf '%s/%s\n' "$parent" "$leaf"
        fi
    fi
}
base=$(canonical_install_path "$base_input") || die 'cannot resolve canonical GO_INSTALL_ROOT'
[[ "$base" != / ]] || die 'GO_INSTALL_ROOT must not be the filesystem root'
# The legacy gate covers schema, backups, stopped writers and the operator's
# review of one-off effects and slot ownership (legacy-queue-effects-verified).
# The final preflight separately checks retained BullMQ state under the lock.
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
if [[ -r "$script_dir/ops/go-route.sh" ]]; then
    source "$script_dir/ops/go-route.sh"
else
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
    go_route_lock_path() { printf '%s\n' "${ICESLAB_CUTOVER_LOCK:-/opt/iceslab-cutover.lock}"; }
    go_route_git_sha() {
        local root=${1:?checkout root} sha
        sha=$(git -C "$root" rev-parse --verify HEAD 2>/dev/null) || return 1
        [[ "$sha" =~ ^[0-9a-f]{40}$ ]] || return 1
        printf '%s\n' "$sha"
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
    go_route_field() {
        local gate=${1:?gate} key=${2:?field} count value
        count=$(awk -F= -v key="$key" '$1 == key { count++ } END { print count + 0 }' "$gate") || return 1
        [[ "$count" == 1 ]] || return 1
        value=$(awk -F= -v key="$key" '$1 == key { print substr($0, index($0, "=") + 1); exit }' "$gate") || return 1
        [[ -n "$value" ]] || return 1
        printf '%s\n' "$value"
    }
    go_install_present() {
        local root=${1:?go install root}
        [[ -d "$root/src" && -f "$root/installed" && -f "$root/go.env" ]]
    }
    go_install_partial() {
        local root=${1:?go install root}
        [[ -e "$root/src" || -e "$root/installed" || -e "$root/go.env" ]] && ! go_install_present "$root"
    }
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
    go_route_field() {
        local gate=${1:?gate} key=${2:?field} count value
        count=$(awk -F= -v key="$key" '$1 == key { count++ } END { print count + 0 }' "$gate") || return 1
        [[ "$count" == 1 ]] || return 1
        value=$(awk -F= -v key="$key" '$1 == key { print substr($0, index($0, "=") + 1); exit }' "$gate") || return 1
        [[ -n "$value" ]] || return 1
        printf '%s\n' "$value"
    }
    go_route_backup_valid() {
        local gate=${1:?gate} path expected actual
        path=$(go_route_field "$gate" backup-path) || return 1
        expected=$(go_route_field "$gate" backup-sha256) || return 1
        [[ "$path" = /* && "$expected" =~ ^[[:xdigit:]]{64}$ && -f "$path" ]] || return 1
        actual=$(sha256sum -- "$path" | awk '{print $1}')
        [[ "$actual" == "$expected" ]]
    }
    go_cutover_gate_valid() {
        local gate=${1:-} project=${2:-} source_sha=${3:-} target_sha=${4:-} marker
        [[ $source_sha =~ ^[0-9a-f]{40}$ && $target_sha =~ ^[0-9a-f]{40}$ ]] || return 1
        [[ -n "$gate" && -f "$gate" ]] || return 1
        [[ "$(go_route_field "$gate" direction)" == legacy-to-go ]] || return 1
        [[ "$(go_route_field "$gate" project)" == "$project" ]] || return 1
        [[ "$(go_route_field "$gate" source-sha)" == "$source_sha" ]] || return 1
        [[ "$(go_route_field "$gate" target-sha)" == "$target_sha" ]] || return 1
        grep -Fxq 'go-writers-authorized' "$gate" || return 1
        for marker in schema-verified backup-verified writers-stopped; do
            grep -Fxq "$marker" "$gate" || return 1
        done
        go_route_backup_valid "$gate"
    }
    legacy_rollback_gate_valid() {
        # The fields still bind the legacy checkout first and the installed Go checkout second.
        local gate=${1:-} project=${2:-} source_sha=${3:-} target_sha=${4:-} marker
        [[ $source_sha =~ ^[0-9a-f]{40}$ && $target_sha =~ ^[0-9a-f]{40}$ ]] || return 1
        [[ -n "$gate" && -f "$gate" ]] || return 1
        [[ "$(go_route_field "$gate" direction)" == go-to-legacy ]] || return 1
        [[ "$(go_route_field "$gate" project)" == "$project" ]] || return 1
        [[ "$(go_route_field "$gate" source-sha)" == "$source_sha" ]] || return 1
        [[ "$(go_route_field "$gate" target-sha)" == "$target_sha" ]] || return 1
        grep -Fxq 'legacy-writers-authorized' "$gate" || return 1
        grep -Fxq 'go-writers-stopped' "$gate" || return 1
        for marker in schema-verified backup-verified writers-stopped; do
            grep -Fxq "$marker" "$gate" || return 1
        done
        go_route_backup_valid "$gate"
    }
    go_route_consume_gate() {
        local gate=${1:-} validator=${2:-}
        [[ -n "$gate" && -n "$validator" ]] || return 1
        "$validator" "$gate" "${@:3}" && rm -f -- "$gate"
    }
fi
legacy_root=$(go_route_inventory_root) || die 'ICESLAB_DIR and ICESLAB_LEGACY_DIR must name the same legacy root'
cutover_lock=$(go_route_lock_path)
exec 8>"$cutover_lock"
flock -n 8 || die 'another Iceslab cutover is running'
go_recovery_pending "$base" && die "unfinished Go recovery is pending at $base; complete the explicit recovery path before retrying"
route_state=$(go_route_state "$base" "$legacy_root")
if [[ "$route_state" == go-incomplete ]]; then
    [[ -e "$base/prepared" || -e "$base/prepared.meta" ]] || die "incomplete Go installation at $base; inspect it before retrying"
fi
cutover_gate=''
legacy_source_sha=''
if [[ "$route_state" == legacy ]]; then
    legacy_compose_root "$legacy_root" || die "legacy inventory at $legacy_root has no complete compose root"
    legacy_writers_stopped "$legacy_root" || die 'legacy writers are still running or cannot be inventoried'
    cutover_gate=${GO_LEGACY_CUTOVER_GUARD:-}
    [[ -n "$cutover_gate" && -f "$cutover_gate" ]] || die "legacy installation detected at $legacy_root; no automatic Go cutover (set GO_LEGACY_CUTOVER_GUARD after the acceptance checks)"
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || die 'legacy inventory has no verifiable source SHA'
fi
port=${GO_HTTP_PORT:-8080}
[[ $port =~ ^[1-9][0-9]{0,4}$ && $port -gt 1023 && $port -le 65535 ]] || die 'invalid local port'
ip=${GO_PANEL_PUBLIC_IP:-$(getent ahostsv4 "$domain" | awk 'NR==1{print $1}')}
python3 -c 'import ipaddress,sys; ipaddress.ip_address(sys.argv[1])' "$ip" || die 'check domain DNS'
[[ ! -L $base ]] || die 'unexpected symlink'
install -d -m 700 "$base"
cd "$base"
exec 9>install.lock
flock -n 9 || die 'another installation is running'
fresh_checkout=0
if [[ ! -e src ]]; then
    # Docker COPY preserves checkout modes. Migration SQL and nginx includes
    # must be readable by the non-root image users. Keep secrets under 077.
    (umask 022; git clone --quiet --depth=1 --single-branch --branch "$release" "$repo" src)
    fresh_checkout=1
fi
sha=$(git -C src rev-parse HEAD)
[[ $(git -C src remote get-url origin) == "$repo" && -z $(git -C src status --porcelain) ]] || die 'expected a clean IceSLab checkout'
branch=$(git -C src branch --show-current)
if [[ $release == blackhole ]]; then
    [[ $branch == blackhole ]] || die 'expected blackhole branch'
else
    [[ -z $branch && $(git -C src rev-parse --verify "refs/tags/$release^{commit}") == "$sha" ]] || die 'checkout differs from release tag'
fi
[[ -z ${ICESLAB_REF_SHA:-} || $sha == "$ICESLAB_REF_SHA" ]] || die 'unexpected commit'
if [[ -n "$cutover_gate" ]]; then
    go_cutover_gate_valid "$cutover_gate" "$project" "$legacy_source_sha" "$sha" || die 'Go cutover gate is not bound to this project, source/target SHA or verified backup'
fi
[[ ! -e installed ]] || die 'already installed; use the upgrade procedure'

prepared_field() {
    local key=$1 count value
    count=$(awk -F= -v key="$key" '$1 == key { count++ } END { print count + 0 }' prepared.meta) || return 1
    [[ "$count" == 1 ]] || return 1
    value=$(awk -F= -v key="$key" '$1 == key { print substr($0, index($0, "=") + 1); exit }' prepared.meta) || return 1
    [[ -n "$value" ]] || return 1
    printf '%s\n' "$value"
}

prepared_state_valid() {
    local format
    [[ -f prepared && ! -L prepared && -f prepared.meta && ! -L prepared.meta &&
        ! -e prepared.tmp && ! -e prepared.meta.tmp ]] || return 1
    [[ "$(<prepared)" == "$sha" ]] || return 1
    format=$(prepared_field format) || return 1
    [[ $format == 1 || $format == 2 ]] || return 1
    [[ "$(prepared_field project)" == "$project" ]] || return 1
    [[ "$(prepared_field path)" == "$base" ]] || return 1
    [[ "$(prepared_field sha)" == "$sha" ]] || return 1
    [[ "$(prepared_field domain)" == "$domain" ]] || return 1
    [[ "$(prepared_field port)" == "$port" ]] || return 1
}

prepared_format=''
if [[ -e prepared || -e prepared.meta || -e prepared.tmp || -e prepared.meta.tmp ]]; then
    prepared_state_valid || die 'prepared state is damaged or belongs to another project, domain, port or checkout'
    prepared_format=$(prepared_field format) || die 'cannot read prepared state format'
    [[ -f go.env && ! -L go.env ]] || die 'prepared state is missing its environment file'
elif (( fresh_checkout == 0 )) || [[ -e go.env || -e tls || -e edge.yml || -e Caddyfile ]]; then
    die 'unrecognized partial Go installation; inspect and preserve its data before retrying'
fi

containers=$(docker ps -aq --filter "label=com.docker.compose.project=$project")
volumes=$(docker volume ls -q --filter "label=com.docker.compose.project=$project")
[[ -z $containers && -z $volumes ]] || die 'project or volumes already exist; inspect before retry'
# The local installer owns its build tags; GHCR deployments use their own env.
unset GO_PANEL_IMAGE GO_WEB_IMAGE GO_SUB_IMAGE
local_api_image="iceslab-backend:$sha"
local_web_image="iceslab-frontend:$sha"
local_sub_image="iceslab-sub:$sha"
if [[ ! -f go.env ]]; then
    pg=$(openssl rand -hex 32)
    jwt=$(openssl rand -hex 32)
    cat >go.env.tmp <<EOF
GO_PG_PASSWORD=$pg
GO_JWT_SECRET=$jwt
GO_HTTP_PORT=$port
GO_PUBLIC_URL=https://$domain
GO_PANEL_PUBLIC_IP=$ip
GO_TLS_DIR=$base/tls
GO_PROXY_HOPS=2
GO_PANEL_IMAGE=$local_api_image
GO_WEB_IMAGE=$local_web_image
GO_SUB_IMAGE=$local_sub_image
EOF
    mv go.env.tmp go.env
fi
chmod 600 go.env
grep -Fxq "GO_PUBLIC_URL=https://$domain" go.env && grep -Fxq "GO_HTTP_PORT=$port" go.env || die 'saved domain or port differs'
if [[ ! -d tls ]]; then
    work=$(mktemp -d "$base/certs.XXXXXXXX")
    (
        cd "$work"
        openssl req -x509 -newkey ed25519 -nodes -days 3650 -subj /CN=iceslab-internal \
            -addext basicConstraints=critical,CA:TRUE,pathlen:0 -addext keyUsage=critical,keyCertSign,cRLSign \
            -keyout ca.key -out ca.crt
        for role in api sub; do
            mkdir "$role"
            cp ca.crt "$role/"
            if [[ $role == api ]]; then name=server; else name=client; fi
            printf 'basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\nextendedKeyUsage=%sAuth\n' "$name" >extensions
            if [[ $role == api ]]; then echo 'subjectAltName=IP:127.0.0.1' >>extensions; fi
            openssl req -new -newkey ed25519 -nodes -subj "/CN=$name" -keyout "$role/$name.key" -out request.csr
            openssl x509 -req -in request.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 825 -extfile extensions -out "$role/$name.crt"
            openssl verify -x509_strict -CAfile ca.crt "$role/$name.crt"
            # Only the leaf directory is mounted. Its host parents are root-only.
            chmod 755 "$role"
            chmod 644 "$role"/*
        done
    )
    mv "$work" tls
fi
files=(-f "$base/src/docker-compose.go.yml")
if [[ -f storage.yml ]]; then files+=(-f "$base/storage.yml"); fi
if [[ -f edge.yml && ${GO_EXISTING_PROXY:-0} == 1 ]]; then die 'proxy mode changed'; fi
if [[ ${GO_EXISTING_PROXY:-0} != 1 && ( ! -f Caddyfile || ! -f edge.yml ) ]]; then
    if [[ ! -f Caddyfile ]]; then
        printf '%s {\n reverse_proxy 127.0.0.1:%s\n}\n' "$domain" "$port" >Caddyfile
    fi
    if [[ ! -f edge.yml ]]; then
        cat >edge.yml <<EOF
services:
  edge:
    image: caddy:2-alpine
    restart: unless-stopped
    network_mode: host
    volumes:
      - $base/Caddyfile:/etc/caddy/Caddyfile:ro
      - edge_data:/data
volumes:
  edge_data:
EOF
    fi
    files+=(-f "$base/edge.yml")
elif [[ ${GO_EXISTING_PROXY:-0} != 1 ]]; then
    files+=(-f "$base/edge.yml")
fi
dc() { docker compose -p "$project" --env-file "$base/go.env" "${files[@]}" "$@"; }
# Format 2 binds the inspected image IDs to the checkout SHA in prepared.meta.
# Old format 1 has no IDs to trust: rebuild from the verified checkout first.
read_image_layout() {
    dc config --format json | python3 -c '
import json, sys
services = json.load(sys.stdin)["services"]
api, sub = services["api"]["image"], services["sub"]
build = sub.get("build")
backend_roles = ("migrate", "memberships", "scheduler", "geo", "notifications")
if sub["command"] != ["sub"] or any(services[role]["image"] != api for role in backend_roles):
    sys.exit("invalid backend or subscription service")
if build is None and sub["image"] == api:
    layout = "shared"
elif isinstance(build, dict) and build.get("target") == "sub" and sub["image"] != api:
    layout = "split"
else:
    sys.exit("invalid subscription image layout")
print(layout, api, services["frontend"]["image"], sub["image"])
'
}
saved_sub_image=$(awk '/^[[:space:]]*(export[[:space:]]+)?GO_SUB_IMAGE[[:space:]]*=/ { print }' go.env)
[[ -z "$saved_sub_image" || "$saved_sub_image" == "GO_SUB_IMAGE=$local_sub_image" ]] ||
    die 'saved GO_SUB_IMAGE differs from this checkout'
if [[ -z "$saved_sub_image" && "$prepared_format" == 1 ]]; then
    image_layout=$(GO_SUB_IMAGE="$local_sub_image" read_image_layout) || die 'cannot determine the Go image layout'
else
    image_layout=$(read_image_layout) || die 'cannot determine the Go image layout'
fi
read -r layout api_image web_image sub_image <<<"$image_layout"
if [[ "$api_image" != "$local_api_image" || "$web_image" != "$local_web_image" ]]; then
    [[ -n "$prepared_format" && "$api_image" == "iceslab-go-panel:$sha" && "$web_image" == "iceslab-go-web:$sha" ]] ||
        die 'saved backend or frontend image differs from this checkout'
fi
missing_sub_image=0
if [[ $layout == split ]]; then
    [[ "$sub_image" == "$local_sub_image" ]] || die 'resolved subscription image differs from this checkout'
    if [[ -z "$saved_sub_image" && "$prepared_format" == 1 ]]; then
        missing_sub_image=1
    elif [[ -z "$saved_sub_image" ]]; then
        die 'saved GO_SUB_IMAGE differs from this checkout'
    fi
fi

local_image_id() {
    local service
    case $1 in
        "$api_image") service=migrate ;;
        "$web_image") service=frontend ;;
        "$sub_image") service=sub ;;
        *) return 1 ;;
    esac
    go_local_image_id "$1" "$service" "$sha"
}
prepared_images_match() {
    [[ $api_id =~ ^sha256:[0-9a-f]{64}$ && $web_id =~ ^sha256:[0-9a-f]{64}$ &&
        $sub_id =~ ^sha256:[0-9a-f]{64}$ && $api_id != "$web_id" && $web_id != "$sub_id" &&
        ( $layout == shared || $api_id != "$sub_id" ) ]] || return 1
    [[ "$(local_image_id "$api_image")" == "$api_id" &&
        "$(local_image_id "$web_image")" == "$web_id" &&
        "$(local_image_id "$sub_image")" == "$sub_id" ]]
}
if [[ "$prepared_format" == 2 ]]; then
    [[ "$(prepared_field image-layout)" == "$layout" ]] || die 'prepared image layout changed'
    api_id=$(prepared_field backend-image-id) || die 'missing prepared backend image ID'
    web_id=$(prepared_field frontend-image-id) || die 'missing prepared frontend image ID'
    sub_id=$(prepared_field sub-image-id) || die 'missing prepared subscription image ID'
else
    version=$release
    if [[ $version == blackhole ]]; then version=${sha:0:7}; fi
    printf 'Building %s at %s\n' "$release" "$sha"
    go_build_overlay migrate "$sha" | dc -f - build --build-arg "PANEL_VERSION=$version" migrate
    go_build_overlay frontend "$sha" | dc -f - build frontend
    if [[ $layout == split ]]; then
        go_build_overlay sub "$sha" | GO_SUB_IMAGE="$sub_image" dc -f - build --build-arg "PANEL_VERSION=$version" sub
    fi
    api_id=$(local_image_id "$api_image") || die 'cannot verify built backend image ID'
    web_id=$(local_image_id "$web_image") || die 'cannot verify built frontend image ID'
    sub_id=$(local_image_id "$sub_image") || die 'cannot verify built subscription image ID'
    prepared_images_match || die 'prepared image ID mismatch during build verification'
    if (( missing_sub_image )); then
        { cat go.env; printf '\nGO_SUB_IMAGE=%s\n' "$sub_image"; } >go.env.tmp
        mv -T go.env.tmp go.env
    fi
    printf '%s\n' "$sha" >prepared.tmp
    {
        printf 'format=2\n'
        printf 'project=%s\n' "$project"
        printf 'path=%s\n' "$base"
        printf 'sha=%s\n' "$sha"
        printf 'domain=%s\n' "$domain"
        printf 'port=%s\n' "$port"
        printf 'image-layout=%s\n' "$layout"
        printf 'backend-image-id=%s\n' "$api_id"
        printf 'frontend-image-id=%s\n' "$web_id"
        printf 'sub-image-id=%s\n' "$sub_id"
    } >prepared.meta.tmp
    mv -T prepared.tmp prepared
    mv -T prepared.meta.tmp prepared.meta
fi
prepared_images_match || die 'prepared image ID mismatch; refusing to start containers'
# Each leaf key belongs to the non-root user of the image that reads it.
runtime_uid() {
    local uid
    uid=$(docker run --rm --pull never --network none --entrypoint id "$1" -u) || return 1
    [[ $uid =~ ^[1-9][0-9]*$ ]] || return 1
    printf '%s\n' "$uid"
}
api_uid=$(runtime_uid "$api_id") || die 'expected a local non-root backend image'
sub_uid=$api_uid
if [[ "$sub_image" != "$api_image" ]]; then
    sub_uid=$(runtime_uid "$sub_id") || die 'expected a local non-root subscription image'
fi
chown "$api_uid" tls/api/server.key
chown "$sub_uid" tls/sub/client.key
chmod 600 tls/api/server.key tls/sub/client.key
dc pull --policy missing postgres redis
if [[ ${GO_PREPARE_ONLY:-0} == 1 ]]; then exit 0; fi
actual_sha=$(git -C src rev-parse --verify HEAD) || die 'cannot read final checkout SHA before writer start'
[[ "$actual_sha" == "$sha" ]] || die 'checkout SHA changed before writer start'
prepared_images_match || die 'prepared image ID mismatch before writer start'
if [[ -n "$cutover_gate" ]]; then
    legacy_root=$(go_route_inventory_root) || die 'ICESLAB_DIR and ICESLAB_LEGACY_DIR disagree before Go writer start'
    legacy_compose_root "$legacy_root" || die 'canonical legacy compose root changed before Go writer start'
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || die 'legacy source SHA changed or is not verifiable before Go writer start'
    legacy_writers_stopped "$legacy_root" || die 'legacy writers or migrate became active before Go writer start'
    go_cutover_gate_valid "$cutover_gate" "$project" "$legacy_source_sha" "$actual_sha" || die 'Go cutover gate no longer matches the final legacy/target SHA'
    cutover_ready() {
        go_cutover_gate_valid "$@" &&
            python3 -I "$base/src/scripts/ops/go-queue-preflight.py" "$legacy_root" "$1"
    }
    go_route_consume_gate "$cutover_gate" cutover_ready "$project" "$legacy_source_sha" "$actual_sha" || die 'Go cutover gate could not be consumed; no Go writers started'
fi
dc up -d --no-build --wait --wait-timeout 180 api
status=$(dc exec -T api wget -qO- http://127.0.0.1:3181/api/auth/status)
registration=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["registration"]["enabled"])' <<<"$status")
[[ $registration == True || $registration == False ]] || die 'invalid registration status'
if [[ $registration == True ]]; then
    [[ ! -e first-admin ]] || die 'inspect pending first-admin before retry'
    openssl rand -hex 24 >first-admin
    dc exec -T api iceslab api first-admin admin <first-admin
    printf 'Admin login: admin. Password file: %s/first-admin\n' "$base"
fi
source src/scripts/ops/go-workers.sh
mark_worker_launch || die 'cannot read worker launch time'
dc up -d --no-build --wait --wait-timeout 180
workers_ready || die 'Go workers failed to register their queues'
curl --noproxy '*' -fsS --max-time 10 "http://127.0.0.1:$port/health" >/dev/null
printf '%s\n' "$sha" >installed
if [[ ${GO_BOOT_RECOVERY:-1} == 1 && -d /run/systemd/system ]] && systemctl is-active --quiet docker.service; then
    # The panel is already installed. A host policy may prevent adding a unit.
    bash src/scripts/ops/enable-go-recovery.sh ||
        echo 'Panel installed, but automatic Docker startup recovery is disabled. See scripts/ops/go-compose.md.' >&2
fi
printf 'Go panel ready locally on 127.0.0.1:%s. Verify https://%s/health after TLS issuance.\n' "$port" "$domain"
