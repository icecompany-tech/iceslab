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
requested_source=${GO_IMAGE_SOURCE-}
if [[ -v GO_IMAGE_SOURCE && $requested_source != ghcr && $requested_source != build ]]; then
    die 'GO_IMAGE_SOURCE must be ghcr or build'
fi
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
# A missing saved mode is the original local-build installation contract.
saved_env_field() {
    local file=$1 key=$2
    awk -v key="$key" '
        $0 ~ "^[[:space:]]*(export[[:space:]]+)?" key "([[:space:]]*=|[[:space:]]*$)" {
            if (++seen > 1 || index($0, key "=") != 1) exit 1
            print substr($0, length(key) + 2)
            nonempty = length($0) > length(key) + 1
        }
        END { if (seen && !nonempty) exit 1 }
    ' "$file"
}

[[ ! -e installed && ! -L installed ]] || die 'already installed; use the upgrade procedure'
image_source=$requested_source
if [[ -e go.env || -L go.env ]]; then
    [[ -f go.env && ! -L go.env ]] || die 'unexpected go.env file type'
    saved_source=$(saved_env_field go.env GO_IMAGE_SOURCE) || die 'invalid saved image source'
    saved_source=${saved_source:-build}
    [[ $saved_source == ghcr || $saved_source == build ]] || die 'invalid saved image source'
    [[ -z $requested_source || $requested_source == "$saved_source" ]] || die 'saved image source differs'
    image_source=$saved_source
elif [[ -z $image_source ]]; then
    image_source=build
    if [[ $release == blackhole ]]; then image_source=ghcr; fi
fi

if [[ $image_source == ghcr && ( -e storage.yml || -L storage.yml ) ]]; then
    die 'GHCR install requires fresh project storage; storage.yml is not supported'
fi

fresh_checkout=0
install_stage=''
published=()
cleanup_stage() {
    local status=$? name index
    # Roll back only entries moved out of this invocation's private stage.
    for ((index=${#published[@]} - 1; index >= 0; index--)); do
        name=${published[index]}
        if [[ -e "$base/$name" && ! -e "$install_stage/$name" ]]; then
            mv -T -- "$base/$name" "$install_stage/$name" || return 1
        fi
    done
    rm -rf -- "$install_stage"
    return "$status"
}
if [[ ! -e src && ! -L src ]]; then
    if [[ $image_source == ghcr ]]; then
        for name in go.env go.env.tmp tls edge.yml Caddyfile prepared prepared.meta prepared.tmp prepared.meta.tmp; do
            [[ ! -e $name && ! -L $name ]] || die 'unrecognized partial Go installation; inspect and preserve its data before retrying'
        done
        install_stage=$(mktemp -d "$base/.install.XXXXXXXX")
        trap cleanup_stage EXIT
        trap 'exit 130' INT
        trap 'exit 143' TERM
        cd -- "$install_stage"
        # A normal fetch can advance the shallow tip; keep the deployment
        # files and the Dockerfile used by the legacy-route guard.
        (umask 022
         git clone --quiet --depth=1 --filter=blob:none --no-checkout --single-branch --branch "$release" "$repo" src
         printf '%s\n' /docker-compose.go.yml /docker-compose.go-ghcr.yml /scripts/ /apps/panel/Dockerfile |
             git -C src sparse-checkout set --no-cone --stdin
         git -C src checkout --quiet)
    else
        # Docker COPY preserves checkout modes for builds. Keep secrets under 077.
        (umask 022; git clone --quiet --depth=1 --single-branch --branch "$release" "$repo" src)
    fi
    fresh_checkout=1
fi
[[ -d src && ! -L src ]] || die 'unexpected checkout directory'
checkout=$(cd src && pwd -P)
verify_checkout() {
    local head origin changes branch
    head=$(git -C src rev-parse --verify HEAD) || return 1
    [[ $head =~ ^[0-9a-f]{40}$ && ( -z ${sha:-} || $head == "$sha" ) ]] || return 1
    origin=$(git -C src remote get-url origin) || return 1
    changes=$(git -C src status --porcelain) || return 1
    [[ $origin == "$repo" && -z $changes ]] || return 1
    branch=$(git -C src branch --show-current) || return 1
    if [[ $release == blackhole ]]; then
        [[ $branch == blackhole ]] || return 1
    else
        [[ -z $branch && $(git -C src rev-parse --verify "refs/tags/$release^{commit}") == "$head" ]] || return 1
    fi
    [[ -z ${ICESLAB_REF_SHA:-} || $head == "$ICESLAB_REF_SHA" ]] || return 1
    printf '%s\n' "$head"
}

sha=''
sha=$(verify_checkout) || die 'expected a clean IceSLab checkout at the requested release and commit'
if [[ $image_source == ghcr ]]; then
    legacy_entries=$(git -C src ls-tree --name-only "$sha" -- apps/panel-backend apps/panel-frontend .env.production) ||
        die 'cannot verify the Go-only release tree'
    [[ -z $legacy_entries && ! -e src/.env.production && ! -L src/.env.production ]] ||
        die 'unexpected legacy inventory in the GHCR checkout'
    for name in docker-compose.go.yml docker-compose.go-ghcr.yml scripts/ops/go-images.sh; do
        [[ -f $checkout/$name && ! -L $checkout/$name ]] || die 'release lacks the panel GHCR install contract'
    done
fi
if [[ -n "$cutover_gate" ]]; then
    go_cutover_gate_valid "$cutover_gate" "$project" "$legacy_source_sha" "$sha" || die 'Go cutover gate is not bound to this project, source/target SHA or verified backup'
fi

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
        ! -e prepared.tmp && ! -L prepared.tmp && ! -e prepared.meta.tmp && ! -L prepared.meta.tmp ]] || return 1
    [[ "$(<prepared)" == "$sha" ]] || return 1
    format=$(prepared_field format) || return 1
    case $image_source:$format in
        build:1|build:2) ;;
        ghcr:3)
            [[ "$(prepared_field proxy-mode)" == "$proxy_mode" ]] || return 1
            ;;
        *) return 1 ;;
    esac
    [[ "$(prepared_field project)" == "$project" ]] || return 1
    [[ "$(prepared_field path)" == "$base" ]] || return 1
    [[ "$(prepared_field sha)" == "$sha" ]] || return 1
    [[ "$(prepared_field domain)" == "$domain" ]] || return 1
    [[ "$(prepared_field port)" == "$port" ]] || return 1
}

proxy_mode=managed
if [[ ${GO_EXISTING_PROXY:-0} == 1 ]]; then proxy_mode=existing; fi
prepared_format=''
if [[ -e prepared || -L prepared || -e prepared.meta || -L prepared.meta ||
      -e prepared.tmp || -L prepared.tmp || -e prepared.meta.tmp || -L prepared.meta.tmp ]]; then
    prepared_state_valid || die 'prepared state is damaged or belongs to another project, domain, port or checkout'
    prepared_format=$(prepared_field format) || die 'cannot read prepared state format'
    [[ -f go.env && ! -L go.env ]] || die 'prepared state is missing its environment file'
elif (( fresh_checkout == 0 )) || [[ -e go.env || -e tls || -e edge.yml || -e Caddyfile ]]; then
    die 'unrecognized partial Go installation; inspect and preserve its data before retrying'
fi

containers=$(docker ps -aq --filter "label=com.docker.compose.project=$project")
volumes=$(docker volume ls -q --filter "label=com.docker.compose.project=$project")
[[ -z $containers && -z $volumes ]] || die 'project or volumes already exist; inspect before retry'
ghcr_project_volumes_absent() {
    local names name
    names=$(docker volume ls --format '{{.Name}}') || return 1
    while IFS= read -r name; do
        case $name in
            "${project}_pgdata"|"${project}_redisdata"|"${project}_edge_data") return 1 ;;
        esac
    done <<<"$names"
}
if [[ $image_source == ghcr ]]; then
    ghcr_project_volumes_absent || die 'GHCR project volumes already exist or cannot be inventoried'
fi
unset GO_PANEL_IMAGE GO_WEB_IMAGE GO_SUB_IMAGE GO_NODE_IMAGE GO_IMAGE_SHA
local_api_image="iceslab-backend:$sha"
local_web_image="iceslab-frontend:$sha"
local_sub_image="iceslab-sub:$sha"

read_ghcr_refs() {
    local file=$1
    api_image=$(saved_env_field "$file" GO_PANEL_IMAGE) && web_image=$(saved_env_field "$file" GO_WEB_IMAGE) &&
        sub_image=$(saved_env_field "$file" GO_SUB_IMAGE) || return 1
    [[ $(saved_env_field "$file" GO_IMAGE_SHA) == "$sha" &&
        $api_image =~ ^ghcr\.io/icecompany-tech/iceslab-backend@sha256:[0-9a-f]{64}$ &&
        $web_image =~ ^ghcr\.io/icecompany-tech/iceslab-frontend@sha256:[0-9a-f]{64}$ &&
        $sub_image =~ ^ghcr\.io/icecompany-tech/iceslab-sub@sha256:[0-9a-f]{64}$ ]]
}

verify_ghcr_ids() {
    local ids image_id='sha256:[0-9a-f]{64}'
    # Preserve the line ending in command substitution and reject extra output.
    ids=$(bash "$checkout/scripts/ops/go-images.sh" verify-panel "$sha" "$1" && printf '\036') || return 1
    [[ $ids == *$'\n\036' ]] || return 1
    ids=${ids%$'\n\036'}
    [[ $ids =~ ^$image_id\ $image_id\ $image_id$ ]] || return 1
    printf '%s\n' "$ids"
}

if [[ $image_source == ghcr ]]; then
    unset GO_IMAGE_REGISTRY GO_IMAGE_OWNER
    if [[ $prepared_format == 3 ]]; then
        read_ghcr_refs "$base/go.env" || die 'invalid saved GHCR digests or checkout SHA'
        [[ $api_image == "$(prepared_field backend-image-ref)" &&
            $web_image == "$(prepared_field frontend-image-ref)" &&
            $sub_image == "$(prepared_field sub-image-ref)" ]] || die 'saved GHCR digests differ from prepared state'
        api_id=$(prepared_field backend-image-id) || die 'missing prepared backend image ID'
        web_id=$(prepared_field frontend-image-id) || die 'missing prepared frontend image ID'
        sub_id=$(prepared_field sub-image-id) || die 'missing prepared subscription image ID'
        ghcr_env="$base/go.env"
    else
        ghcr_env="$install_stage/images.env"
        bash "$checkout/scripts/ops/go-images.sh" pull-panel "$sha" "$ghcr_env" ||
            die 'unable to pull the three GHCR panel images for this checkout'
        [[ -f $ghcr_env && ! -L $ghcr_env ]] || die 'missing verified panel image references'
        read_ghcr_refs "$ghcr_env" || die 'invalid GHCR digests or checkout SHA'
        mapfile -t pulled <"$ghcr_env"
        [[ ${#pulled[@]} == 4 && ${pulled[0]} == "GO_PANEL_IMAGE=$api_image" &&
            ${pulled[1]} == "GO_WEB_IMAGE=$web_image" && ${pulled[2]} == "GO_SUB_IMAGE=$sub_image" &&
            ${pulled[3]} == "GO_IMAGE_SHA=$sha" ]] || die 'unexpected panel image reference list'
    fi
    ghcr_ids=$(verify_ghcr_ids "$ghcr_env") || die 'could not verify local GHCR panel image IDs'
    if [[ $prepared_format == 3 ]]; then
        [[ $ghcr_ids == "$api_id $web_id $sub_id" ]] || die 'prepared GHCR image IDs differ'
    else
        read -r api_id web_id sub_id <<<"$ghcr_ids"
    fi
    [[ $api_id != "$web_id" && $api_id != "$sub_id" && $web_id != "$sub_id" ]] ||
        die 'GHCR image roles have duplicate IDs'
fi
if [[ ! -f go.env ]]; then
    pg=$(openssl rand -hex 32)
    jwt=$(openssl rand -hex 32)
    [[ ! -e go.env.tmp && ! -L go.env.tmp ]] || die 'unexpected go.env temporary file'
    cat >go.env.tmp <<EOF
GO_PG_PASSWORD=$pg
GO_JWT_SECRET=$jwt
GO_HTTP_PORT=$port
GO_PUBLIC_URL=https://$domain
GO_PANEL_PUBLIC_IP=$ip
GO_TLS_DIR=$base/tls
GO_PROXY_HOPS=2
GO_IMAGE_SOURCE=$image_source
EOF
    if [[ $image_source == ghcr ]]; then
        cat -- "$ghcr_env" >>go.env.tmp
    else
        printf '%s\n' "GO_PANEL_IMAGE=$local_api_image" "GO_WEB_IMAGE=$local_web_image" "GO_SUB_IMAGE=$local_sub_image" >>go.env.tmp
    fi
    mv -T go.env.tmp go.env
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
files=(-f "$checkout/docker-compose.go.yml")
if [[ $image_source == ghcr ]]; then files+=(-f "$checkout/docker-compose.go-ghcr.yml"); fi
if [[ $image_source == build && -f "$base/storage.yml" ]]; then files+=(-f "$base/storage.yml"); fi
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
    files+=(-f "$PWD/edge.yml")
elif [[ ${GO_EXISTING_PROXY:-0} != 1 ]]; then
    files+=(-f "$PWD/edge.yml")
fi
dc() {
    if [[ $image_source == ghcr ]]; then
        # Keep Docker connectivity, but isolate Compose interpolation from the
        # caller environment. The secure env file owns the application refs.
        local key
        local -a docker_env=(env -i "PATH=$PATH" "HOME=${HOME:-}" "DOCKER_CONFIG=${DOCKER_CONFIG:-}")
        for key in DOCKER_HOST DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH; do
            if [[ -v $key ]]; then docker_env+=("$key=${!key}"); fi
        done
        "${docker_env[@]}" docker compose -p "$project" --env-file "$PWD/go.env" "${files[@]}" "$@"
    else
        docker compose -p "$project" --env-file "$base/go.env" "${files[@]}" "$@"
    fi
}

check_ghcr_layout() {
    local edge=0
    if [[ ${GO_EXISTING_PROXY:-0} != 1 ]]; then edge=1; fi
    dc config --format json | python3 -c '
import json, sys
panel, web, sub, edge, port, project, tls_dir, caddyfile = sys.argv[1:]
config = json.load(sys.stdin)
services = config["services"]
apps = dict.fromkeys(("api", "migrate", "memberships", "scheduler", "geo", "notifications"), panel)
apps.update(frontend=web, sub=sub)
infra = {"postgres": "postgres:16-alpine", "redis": "redis:7-alpine"}
if edge == "1":
    infra["edge"] = "caddy:2-alpine"
if set(services) != set(apps) | set(infra):
    sys.exit("unexpected GHCR Compose services")
for name, image in (apps | infra).items():
    service = services[name]
    if service.get("image") != image or service.get("build") is not None:
        sys.exit("unexpected GHCR Compose image or build")
    if name in apps and (service.get("pull_policy") != "never" or service.get("provider") is not None):
        sys.exit("GHCR application must use local verified images")
if services["sub"].get("command") != ["sub"]:
    sys.exit("invalid GHCR subscription service")
for name in ("sub", "frontend"):
    if (services[name].get("network_mode") != "service:api"
            or services[name].get("ports")):
        sys.exit("invalid GHCR application network")
mounts = {
    "postgres": [("volume", "pgdata", "/var/lib/postgresql/data", False)],
    "redis": [("volume", "redisdata", "/data", False)],
    "api": [("bind", tls_dir + "/api", "/tls", True)],
    "sub": [("bind", tls_dir + "/sub", "/tls", True)],
}
volume_names = {"pgdata", "redisdata"}
if edge == "1":
    volume_names.add("edge_data")
    if services["edge"].get("network_mode") != "host":
        sys.exit("invalid GHCR edge network")
    mounts["edge"] = [
        ("bind", caddyfile, "/etc/caddy/Caddyfile", True),
        ("volume", "edge_data", "/data", False),
    ]
volumes = config.get("volumes", {})
if set(volumes) != volume_names:
    sys.exit("unexpected GHCR Compose volumes")
for name, volume in volumes.items():
    if (volume.get("name") != project + "_" + name or volume.get("external")
            or volume.get("driver", "local") != "local" or volume.get("driver_opts")):
        sys.exit("GHCR Compose volumes must be local project volumes")
for name, service in services.items():
    actual = [(mount.get("type"), mount.get("source"), mount.get("target"), mount.get("read_only", False))
              for mount in service.get("volumes", [])]
    if sorted(actual) != sorted(mounts.get(name, [])) or service.get("volumes_from"):
        sys.exit("unexpected GHCR Compose storage mounts")
ports = services["api"].get("ports", [])
if (len(ports) != 1 or ports[0].get("host_ip") != "127.0.0.1"
        or str(ports[0].get("published")) != port or ports[0].get("target") != 80):
    sys.exit("invalid GHCR API publication")
' "$api_image" "$web_image" "$sub_image" "$edge" "$port" "$project" "$base/tls" "$base/Caddyfile"
}

verify_saved_ghcr_refs() (
    expected_api=$api_image expected_web=$web_image expected_sub=$sub_image
    read_ghcr_refs "$PWD/go.env" &&
        [[ $api_image == "$expected_api" && $web_image == "$expected_web" && $sub_image == "$expected_sub" &&
            $(saved_env_field "$PWD/go.env" GO_IMAGE_SOURCE) == ghcr &&
            $(saved_env_field "$PWD/go.env" GO_TLS_DIR) == "$base/tls" &&
            $(saved_env_field "$PWD/go.env" GO_PUBLIC_URL) == "https://$domain" &&
            $(saved_env_field "$PWD/go.env" GO_HTTP_PORT) == "$port" ]]
)

record_prepared() {
    local format=$1
    printf '%s\n' "$sha" >prepared.tmp
    {
        printf 'format=%s\n' "$format"
        printf 'project=%s\n' "$project"
        printf 'path=%s\n' "$base"
        printf 'sha=%s\n' "$sha"
        printf 'domain=%s\n' "$domain"
        printf 'port=%s\n' "$port"
        printf 'image-layout=%s\n' "$layout"
        printf 'backend-image-id=%s\n' "$api_id"
        printf 'frontend-image-id=%s\n' "$web_id"
        printf 'sub-image-id=%s\n' "$sub_id"
        if [[ $format == 3 ]]; then
            printf 'proxy-mode=%s\n' "$proxy_mode"
            printf 'backend-image-ref=%s\n' "$api_image"
            printf 'frontend-image-ref=%s\n' "$web_image"
            printf 'sub-image-ref=%s\n' "$sub_image"
        fi
    } >prepared.meta.tmp
    mv -T prepared.tmp prepared
    mv -T prepared.meta.tmp prepared.meta
}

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
    if [[ $image_source == ghcr ]]; then
        verify_saved_ghcr_refs &&
            [[ "$(prepared_field image-layout)" == split &&
                "$(prepared_field backend-image-id)" == "$api_id" &&
                "$(prepared_field frontend-image-id)" == "$web_id" &&
                "$(prepared_field sub-image-id)" == "$sub_id" &&
                "$(prepared_field backend-image-ref)" == "$api_image" &&
                "$(prepared_field frontend-image-ref)" == "$web_image" &&
                "$(prepared_field sub-image-ref)" == "$sub_image" &&
                "$(verify_ghcr_ids "$PWD/go.env")" == "$api_id $web_id $sub_id" ]]
    else
        [[ "$(local_image_id "$api_image")" == "$api_id" &&
            "$(local_image_id "$web_image")" == "$web_id" &&
            "$(local_image_id "$sub_image")" == "$sub_id" ]]
    fi
}
if [[ $image_source == ghcr ]]; then
    layout=split
    check_ghcr_layout || die 'GHCR Compose layout does not match the verified panel images'
    if [[ -z $prepared_format ]]; then record_prepared 3; fi
else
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
        record_prepared 2
    fi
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
verify_running_ghcr_images() {
    local role expected cid actual
    for role; do
        case $role in
            api|migrate|memberships|scheduler|geo|notifications) expected=$api_id ;;
            frontend) expected=$web_id ;;
            sub) expected=$sub_id ;;
            *) return 1 ;;
        esac
        cid=$(dc ps --all -q "$role") || return 1
        [[ $cid =~ ^[0-9a-f]{12,64}$ ]] || return 1
        actual=$(docker inspect --format '{{.Image}}' "$cid") || return 1
        [[ $actual == "$expected" ]] || return 1
    done
}

verify_ghcr_install_state() {
    [[ ! -e "$base/storage.yml" && ! -L "$base/storage.yml" ]] &&
        check_ghcr_layout && verify_checkout >/dev/null && prepared_state_valid && prepared_images_match
}

up_pull=()
if [[ $image_source == ghcr ]]; then
    infra_images=(postgres:16-alpine redis:7-alpine)
    if [[ ${GO_EXISTING_PROXY:-0} != 1 ]]; then infra_images+=(caddy:2-alpine); fi
    for image in "${infra_images[@]}"; do
        if ! docker image inspect "$image" >/dev/null 2>&1; then
            docker pull "$image" >/dev/null || die 'could not pull a required infrastructure image'
        fi
        docker image inspect "$image" >/dev/null || die 'required infrastructure image is unavailable locally'
    done
    verify_ghcr_install_state || die 'GHCR checkout, prepared state or Compose layout changed during preparation'
    if [[ -n $install_stage ]]; then
        # The stage contains everything needed for a retry before any writer
        # starts. The existing root and a provided storage overlay stay in place.
        publish=(src go.env tls)
        if [[ ${GO_EXISTING_PROXY:-0} != 1 ]]; then publish+=(Caddyfile edge.yml); fi
        for name in "${publish[@]}" prepared.meta prepared; do
            [[ ! -e "$base/$name" && ! -L "$base/$name" ]] || die 'installation state appeared during preparation'
            published+=("$name")
            mv -T -- "$name" "$base/$name"
        done
        cd -- "$base"
        trap - EXIT INT TERM
        rm -rf -- "$install_stage"
        checkout="$base/src"
        files[1]="$checkout/docker-compose.go.yml"
        files[3]="$checkout/docker-compose.go-ghcr.yml"
        if [[ ${GO_EXISTING_PROXY:-0} != 1 ]]; then files[-1]="$base/edge.yml"; fi
    fi
    up_pull=(--pull never)
else
    dc pull --policy missing postgres redis
fi
if [[ ${GO_PREPARE_ONLY:-0} == 1 ]]; then
    if [[ $image_source == ghcr ]]; then
        verify_ghcr_install_state || die 'GHCR state changed before prepare-only completed'
    fi
    exit 0
fi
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
            python3 -I "$base/src/scripts/ops/go-queue-preflight.py" "$legacy_root" "$1" || return 1
        if [[ $image_source == ghcr ]]; then
            verify_ghcr_install_state && ghcr_project_volumes_absent
        fi
    }
    go_route_consume_gate "$cutover_gate" cutover_ready "$project" "$legacy_source_sha" "$actual_sha" || die 'Go cutover gate could not be consumed; no Go writers started'
fi
if [[ $image_source == ghcr && -z $cutover_gate ]]; then
    verify_ghcr_install_state || die 'GHCR checkout, prepared state or Compose layout changed before writer start'
    ghcr_project_volumes_absent || die 'GHCR project volumes already exist or cannot be inventoried'
fi
dc up -d --no-build "${up_pull[@]}" --wait --wait-timeout 180 api
if [[ $image_source == ghcr ]]; then
    verify_running_ghcr_images migrate api || die 'started GHCR backend image IDs differ'
fi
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
if [[ $image_source == ghcr ]]; then
    verify_ghcr_install_state || die 'GHCR checkout, prepared state or Compose layout changed before worker start'
fi
dc up -d --no-build "${up_pull[@]}" --wait --wait-timeout 180
if [[ $image_source == ghcr ]]; then
    verify_running_ghcr_images migrate api frontend sub memberships scheduler geo notifications ||
        die 'started GHCR application image IDs differ'
fi
workers_ready || die 'Go workers failed to register their queues'
curl --noproxy '*' -fsS --max-time 10 "http://127.0.0.1:$port/health" >/dev/null
printf '%s\n' "$sha" >installed
if [[ ${GO_BOOT_RECOVERY:-1} == 1 && -d /run/systemd/system ]] && systemctl is-active --quiet docker.service; then
    # The panel is already installed. A host policy may prevent adding a unit.
    bash src/scripts/ops/enable-go-recovery.sh ||
        echo 'Panel installed, but automatic Docker startup recovery is disabled. See scripts/ops/go-compose.md.' >&2
fi
printf 'Go panel ready locally on 127.0.0.1:%s. Verify https://%s/health after TLS issuance.\n' "$port" "$domain"
