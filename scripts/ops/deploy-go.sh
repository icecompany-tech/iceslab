#!/usr/bin/env bash
# Update the Go application only. Database migrations must be backwards compatible.
set -Eeuo pipefail
umask 077
die() { printf 'iceslab: %s\n' "$*" >&2; exit 1; }
case "${1:-}" in
    --help|-h) echo 'usage: [GO_IMAGE_SOURCE=ghcr|build] [ICESLAB_RELEASE=vX.Y.Z] GO_PROJECT=iceslab-go bash scripts/iceslab.sh deploy-go [--cache|--no-cache]'; exit 0 ;;
    --no-cache) build=(--no-cache); shift ;;
    --cache) build=(); shift ;;
    '') build=() ;;
    *) die 'expected --cache or --no-cache' ;;
esac
[[ $# == 0 && $EUID == 0 ]] || die 'run as root with no extra arguments'
project=${GO_PROJECT:-iceslab-go}
[[ $project =~ ^iceslab-go(-[a-z0-9]+)*$ ]] || die 'invalid project'
go_cutover_guard=${GO_LEGACY_CUTOVER_GUARD:-}
install_root=${GO_INSTALL_ROOT:-}
requested_image_source=${GO_IMAGE_SOURCE-}
[[ ! -v GO_IMAGE_SOURCE || $requested_image_source == ghcr || $requested_image_source == build ]] || die 'invalid GO_IMAGE_SOURCE'
for key in ${!GO_@} ${!COMPOSE_@}; do unset "$key"; done
ops=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
base=${install_root:-/opt/$project}
[[ "$base" = /* && "$base" != / && "$base" != *$'\n'* ]] || die 'invalid Go installation root'
[[ ! -L $base && ! -L $base/src && -f $base/installed && -f $base/go.env && ! -L $base/go.env ]] || die 'no completed Go installation'
source "$ops/go-route.sh"
legacy_root=$(go_route_inventory_root) || die 'ICESLAB_DIR and ICESLAB_LEGACY_DIR must name the same legacy root'
cutover_lock=$(go_route_lock_path)
exec 8>"$cutover_lock"
flock -n 8 || die 'another Iceslab cutover is running'
go_recovery_pending "$base" && die 'unfinished Go recovery is pending; complete the explicit recovery path before retrying'
cutover_gate=''
legacy_source_sha=''
route_state=$(go_route_state "$base" "$legacy_root") || die 'cannot determine the Go/legacy installation route'
if [[ "$route_state" == legacy ]]; then
    legacy_compose_root "$legacy_root" || die 'legacy inventory has no complete compose root'
    legacy_writers_stopped "$legacy_root" || die 'legacy writers are still running or cannot be inventoried'
    cutover_gate=$go_cutover_guard
    [[ -n "$cutover_gate" && -f "$cutover_gate" ]] || die 'legacy installation detected; no automatic Go cutover gate'
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || die 'legacy inventory has no verifiable source SHA'
fi
cd "$base"
exec 9>install.lock
flock -n 9 || die 'another installation is running'
repo=https://github.com/icecompany-tech/iceslab.git
[[ $(git -C src remote get-url origin) == "$repo" ]] || die 'unexpected origin'
branch=$(git -C src branch --show-current)
release=${ICESLAB_RELEASE-blackhole}
if [[ $release == blackhole ]]; then
    [[ $branch == blackhole ]] || die 'set ICESLAB_RELEASE to the next release tag'
    ref=refs/heads/blackhole
else
    [[ $release =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?$ ]] || die 'invalid ICESLAB_RELEASE'
    [[ -z $branch || $branch == blackhole ]] || die 'unexpected installed branch'
    ref=refs/tags/$release
fi
old=$(git -C src rev-parse HEAD)
[[ $old == "$(cat installed)" && -z $(git -C src status --porcelain) ]] || die 'checkout changed since installation'
port=$(awk -F= '$1=="GO_HTTP_PORT" {print $2}' go.env)
[[ $port =~ ^[1-9][0-9]{3,4}$ && $port -gt 1023 && $port -le 65535 ]] || die 'invalid port'
extra=()
for f in storage.yml edge.yml; do
    if [[ -f $f ]]; then extra+=(-f "$base/$f"); fi
done
edge_expected=0
if [[ -f edge.yml ]]; then edge_expected=1; fi
postgres_data_dir=/var/lib/postgresql/data
# Read only deploy-owned settings. Dotenv aliases must not hide or duplicate pins.
image_env() {
    awk -v operation="$2" '
    {
        key = $0
        sub(/^[[:space:]]*(export[[:space:]]+)?/, "", key)
        sub(/[[:space:]=:].*$/, "", key)
        owned = key ~ /^GO_(IMAGE_(SOURCE|SHA)|(PANEL|WEB|SUB)_IMAGE)$/
        if (operation == "keep") {
            if (!owned) print
            next
        }
        if (!owned || (operation == "mode" && key != "GO_IMAGE_SOURCE") ||
            (operation == "refs" && key == "GO_IMAGE_SOURCE")) next
        if (seen[key]++ || index($0, key "=") != 1) invalid = 1
        value[key] = substr($0, length(key) + 2)
        sub(/\r$/, "", value[key])
    }
    END {
        if (invalid) exit 1
        if (operation == "mode") {
            mode = ("GO_IMAGE_SOURCE" in value) ? value["GO_IMAGE_SOURCE"] : "build"
            if (mode != "build" && mode != "ghcr") exit 1
            print mode
        }
        if (operation == "refs") {
            print value["GO_IMAGE_SHA"], value["GO_PANEL_IMAGE"], value["GO_WEB_IMAGE"], value["GO_SUB_IMAGE"]
        }
    }' "$1"
}

panel_refs() {
    local fields sha panel web sub
    fields=$(image_env "$1" refs) || return 1
    read -r sha panel web sub <<<"$fields"
    [[ $fields == "$sha $panel $web $sub" && $sha == "$2" && $sha =~ ^[0-9a-f]{40}$ &&
        $panel =~ ^ghcr\.io/icecompany-tech/iceslab-backend@sha256:[0-9a-f]{64}$ &&
        $web =~ ^ghcr\.io/icecompany-tech/iceslab-frontend@sha256:[0-9a-f]{64}$ &&
        $sub =~ ^ghcr\.io/icecompany-tech/iceslab-sub@sha256:[0-9a-f]{64}$ ]] || return 1
    printf '%s %s %s\n' "$panel" "$web" "$sub"
}

installed_image_source=$(image_env go.env mode) || die 'invalid saved GO_IMAGE_SOURCE'
image_source=${requested_image_source:-$installed_image_source}
active_image_source=$installed_image_source
ghcr_exec() {
    local key
    local -a clean_env=("PATH=$PATH" "HOME=${HOME:-}")
    for key in DOCKER_CONFIG DOCKER_HOST DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_CERT_PATH; do
        if [[ -n ${!key:-} ]]; then clean_env+=("$key=${!key}"); fi
    done
    env -i "${clean_env[@]}" "$@"
}
compose_for() {
    local source=$1 checkout=$2 env_file=$3
    shift 3
    local -a command=(docker compose -p "$project" --env-file "$env_file" -f "$checkout/docker-compose.go.yml")
    if [[ $source == ghcr ]]; then
        ghcr_exec "${command[@]}" -f "$checkout/docker-compose.go-ghcr.yml" "${extra[@]}" "$@"
    else
        "${command[@]}" "${extra[@]}" "$@"
    fi
}
dc() { compose_for "$active_image_source" src go.env "$@"; }
write_installed_value() {
    local value=$1 tmp
    tmp=$(mktemp "$base/.installed.XXXXXXXX") || return 1
    if ! printf '%s\n' "$value" >"$tmp" || ! chmod 600 "$tmp" || ! mv -T -- "$tmp" "$base/installed"; then
        rm -f -- "$tmp"
        return 1
    fi
}
go_migrate_stopped() {
    local running
    if ! running=$(dc ps -q --status running migrate); then
        die 'cannot inventory the Go migrate service before backup'
    fi
    [[ -z "$running" ]] || die 'Go migrate is active; refusing update and backup'
}
recovery_migrate_stopped() {
    local running
    if ! running=$(dc ps -q --status running migrate 2>/dev/null); then
        recovery_migrate_reason=inventory-error
        return 1
    fi
    if [[ -n "$running" ]]; then
        recovery_migrate_reason=active
        return 1
    fi
    recovery_migrate_reason=stopped
}
health() {
    [[ $(curl --noproxy '*' -sS --max-time 10 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/health") == 200 ]]
}
recovery_ready_timeout=${ICESLAB_RECOVERY_READY_TIMEOUT:-90}
[[ $recovery_ready_timeout =~ ^[1-9][0-9]*$ ]] || die 'invalid recovery readiness timeout'
source "$ops/go-workers.sh"
dc config --quiet
health || die 'current API unhealthy'
old_running_services=(api sub frontend postgres redis memberships scheduler geo notifications)
declare -A old_running_ids=()
old_running_containers=()
for service in "${old_running_services[@]}"; do
    id=$(dc ps -q --status running "$service")
    [[ -n $id && "$id" != *$'\n'* ]] || die "ambiguous or missing running service inventory: $service"
    [[ $(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$id") == "$base/src" ]] || die "unexpected service: $service"
    for previous_id in "${old_running_containers[@]}"; do
        [[ "$previous_id" != "$id" ]] || die "ambiguous duplicate container inventory: $service"
    done
    old_running_ids[$service]=$id
    old_running_containers+=("$id")
    case "$service" in
        memberships|scheduler|geo|notifications) old_worker_ids[$service]=$id ;;
    esac
done
go_migrate_stopped
git -C src fetch --no-tags origin "$ref"
target=$(git -C src rev-parse --verify 'FETCH_HEAD^{commit}')
[[ -z ${ICESLAB_REF_SHA:-} || $target == "$ICESLAB_REF_SHA" ]] || die 'unexpected target SHA'
if [[ -n "$cutover_gate" ]]; then
    go_cutover_gate_valid "$cutover_gate" "$project" "$legacy_source_sha" "$target" || die 'legacy-to-go gate is not bound to this source/target SHA or verified backup'
fi
git -C src merge-base --is-ancestor "$old" "$target" || die 'not a fast-forward'
mkdir -p rollback
saved=$(mktemp -d "$base/rollback/$(date -u +%Y%m%dT%H%M%SZ).XXXXXXXX")
tag="${target:0:12}-${saved##*.}"
echo "Updating $project from $old to $target"
cp go.env installed "$saved/"
for f in storage.yml edge.yml Caddyfile; do
    if [[ -f $f ]]; then cp "$f" "$saved/"; fi
done
# The staging checkout includes its own git metadata. Only public files use 022.
if [[ $image_source == ghcr ]]; then
    (umask 022
     git clone --quiet --filter=blob:none --depth=1 --no-checkout --single-branch --branch "$release" "$repo" "$saved/next"
     # Keep these paths in sync with the sparse checkout in install-go.sh.
     printf '%s\n' /docker-compose.go.yml /docker-compose.go-ghcr.yml /scripts/ /apps/panel/Dockerfile |
         git -C "$saved/next" sparse-checkout set --no-cone --stdin
     git -C "$saved/next" checkout --quiet)
else
    (umask 022; git clone --quiet --depth=1 --single-branch --branch "$release" "$repo" "$saved/next")
fi

verify_ghcr_checkout() {
    local checkout=$1 dirty legacy file
    dirty=$(git -C "$checkout" status --porcelain) || return 1
    legacy=$(git -C "$checkout" ls-tree --name-only "$target" -- apps/panel-backend apps/panel-frontend .env.production) || return 1
    [[ -z $dirty && -z $legacy && ! -L "$checkout/scripts" && ! -L "$checkout/scripts/ops" &&
        ! -L "$checkout/apps" && ! -L "$checkout/apps/panel" &&
        $(git -C "$checkout" rev-parse HEAD) == "$target" ]] || return 1
    for file in docker-compose.go.yml docker-compose.go-ghcr.yml apps/panel/Dockerfile \
        scripts/iceslab.sh scripts/ops/{deploy-go.sh,go-route.sh,go-workers.sh,go-images.sh,go-recover.py,enable-go-recovery.sh}; do
        [[ -f "$checkout/$file" && ! -L "$checkout/$file" ]] || return 1
    done
}

[[ $(git -C "$saved/next" rev-parse HEAD) == "$target" ]] || die 'branch moved during image preparation'
if [[ $image_source == ghcr ]]; then
    verify_ghcr_checkout "$saved/next" || die 'GHCR checkout is dirty, incomplete or contains legacy files'
fi
version=$release
if [[ $release == blackhole ]]; then
    version=${target:0:7}
else
    [[ -z $(git -C "$saved/next" branch --show-current) && $(git -C "$saved/next" rev-parse --verify "$ref^{commit}") == "$target" ]] || die 'release checkout mismatch'
fi

# Both the fetch and the repeat verifier run the helper from the pinned candidate.
candidate_image_tool() {
    local checkout=$1 file=scripts/ops/go-images.sh expected actual
    shift
    [[ ! -L "$checkout/scripts" && ! -L "$checkout/scripts/ops" &&
        -f "$checkout/$file" && ! -L "$checkout/$file" ]] || return 1
    expected=$(git -C "$checkout" rev-parse --verify "$target:$file") || return 1
    actual=$(git -C "$checkout" hash-object --no-filters -- "$file") || return 1
    [[ $actual == "$expected" ]] || return 1
    ghcr_exec bash "$checkout/$file" "$@"
}

checked_panel_ids() {
    local checkout=$1 sha=$2 env_file=$3 ids backend frontend sub
    local digest='sha256:[0-9a-f]{64}'
    ids=$(candidate_image_tool "$checkout" verify-panel "$sha" "$env_file" && printf '.') || return 1
    [[ $ids == *$'\n.' ]] || return 1
    ids=${ids%$'\n.'}
    [[ $ids =~ ^$digest\ $digest\ $digest$ ]] || return 1
    read -r backend frontend sub <<<"$ids"
    [[ $backend != "$frontend" && $backend != "$sub" && $frontend != "$sub" ]] || return 1
    printf '%s\n' "$ids"
}

container_image_matches() {
    local service=$1 id=$2 images=$3 backend frontend sub expected
    read -r backend frontend sub <<<"$images"
    case "$service" in
        api|migrate|scheduler|geo|memberships|notifications) expected=$backend ;;
        frontend) expected=$frontend ;;
        sub) expected=$sub ;;
        *) return 0 ;;
    esac
    [[ $(ghcr_exec docker inspect -f '{{.Image}}' "$id") == "$expected" ]]
}

capture_old_storage() {
    local pg_id redis_id data_dir format='{"mounts":{{json .Mounts}},"configured":{{json .HostConfig.Mounts}}}'
    pg_id=$(dc ps -q --status running postgres) || return 1
    redis_id=$(dc ps -q --status running redis) || return 1
    [[ $pg_id == "${old_running_ids[postgres]}" && $redis_id == "${old_running_ids[redis]}" ]] || return 1
    postgres_mounts=$(ghcr_exec docker inspect -f "$format" "$pg_id") || return 1
    redis_mounts=$(ghcr_exec docker inspect -f "$format" "$redis_id") || return 1
    # A different PGDATA can initialize an empty cluster on the correct volume.
    data_dir=$(dc exec -T postgres sh -ec '
        unset PGHOSTADDR PGSERVICE PGOPTIONS
        exec psql -X -w -v ON_ERROR_STOP=1 -h /var/run/postgresql -p 5432 \
            -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Atqc "SHOW data_directory"
    ') || return 1
    [[ $data_dir == "$postgres_data_dir" ]]
}

panel_layout() {
    local -a parser=(python3)
    if [[ $1 == ghcr ]]; then parser=(ghcr_exec python3 -I); fi
    "${parser[@]}" -c '
import json, sys
mode, panel, web, sub, port, edge, postgres, redis, pgdata = sys.argv[1:]
config = json.load(sys.stdin)
services = config["services"]
expected = dict.fromkeys(("api", "migrate", "scheduler", "geo", "memberships", "notifications"), panel)
expected.update(frontend=web, sub=sub)
if any(services.get(role, {}).get("image") != ref for role, ref in expected.items()):
    sys.exit("invalid backend, frontend or subscription image layout")
if services["sub"].get("command") != ["sub"]:
    sys.exit("invalid subscription command")
if mode == "build":
    if (services["sub"].get("build") or {}).get("target") != "sub":
        sys.exit("invalid subscription build target")
else:
    infra = {"postgres": "postgres:16-alpine", "redis": "redis:7-alpine"}
    if edge == "1":
        infra["edge"] = "caddy:2-alpine"
    if set(services) != set(expected) | set(infra):
        sys.exit("unexpected GHCR Compose service inventory")
    for role, image in (expected | infra).items():
        service = services[role]
        if service.get("image") != image or service.get("build") is not None or service.get("provider") is not None:
            sys.exit("unexpected GHCR Compose image, build or provider")
        if role != "edge" and service.get("pull_policy") != "never":
            sys.exit("unexpected pull policy in GHCR Compose")
    postgres_service = services["postgres"]
    environment = postgres_service.get("environment") or {}
    if (not isinstance(environment, dict) or environment.get("PGDATA", pgdata) != pgdata
            or postgres_service.get("entrypoint") is not None or postgres_service.get("command") is not None):
        sys.exit("GHCR Compose changes the PostgreSQL data directory or startup")
    ports = services["api"].get("ports", [])
    if (len(ports) != 1 or ports[0].get("host_ip") != "127.0.0.1"
            or str(ports[0].get("published")) != port or ports[0].get("target") != 80
            or ports[0].get("protocol", "tcp") != "tcp"):
        sys.exit("invalid GHCR API publication")

    def data_mount(mounts, key, target):
        exact = [mount for mount in mounts if mount.get(key) == target]
        if len(exact) != 1 or any(mount.get(key, "").startswith(target + "/") for mount in mounts):
            return {}
        return exact[0]

    for role, target, inspected in (("postgres", pgdata, postgres), ("redis", "/data", redis)):
        before = json.loads(inspected)
        current = data_mount(before["mounts"], "Destination", target)
        planned = data_mount(services[role].get("volumes", []), "target", target)
        kind = planned.get("type")
        source = planned.get("source", "")
        configured = before.get("configured") or []
        old_subpath = any(m.get("Target") == target and (m.get("VolumeOptions") or {}).get("Subpath")
                         for m in configured)
        if kind == "volume":
            name = config.get("volumes", {}).get(source, {}).get("name")
            matches = bool(name) and current.get("Name") == name
            matches = matches and not (planned.get("volume") or {}).get("subpath") and not old_subpath
        elif kind == "bind":
            matches = source.startswith("/") and current.get("Source") == source
        else:
            matches = False
        if not matches or current.get("Type") != kind or current.get("RW") is not True or planned.get("read_only"):
            sys.exit("GHCR Compose changes the " + role + " data mount")
' "$@" "$port" "$edge_expected" "${postgres_mounts:-}" "${redis_mounts:-}" "$postgres_data_dir"
}

verify_previous_ghcr() {
    local refs ids service mode
    mode=$(image_env "$base/go.env" mode) || return 1
    refs=$(panel_refs "$base/go.env" "$old") || return 1
    ids=$(checked_panel_ids "$saved/next" "$old" "$base/go.env") || return 1
    [[ $mode == ghcr && $refs == "$previous_panel_refs" && $ids == "$previous_panel_ids" ]] || return 1
    for service in "${old_running_services[@]}"; do
        container_image_matches "$service" "${old_running_ids[$service]}" "$ids" || return 1
    done
    dc config --format json | panel_layout ghcr "$old_panel" "$old_web" "$old_sub"
}

previous_panel_refs=''
previous_panel_ids=''
if [[ $image_source == ghcr || $installed_image_source == ghcr ]]; then
    capture_old_storage || die 'cannot verify current database mounts or PostgreSQL data directory'
fi
if [[ $installed_image_source == ghcr ]]; then
    [[ $(image_env "$saved/go.env" mode) == ghcr ]] || die 'saved GHCR mode changed'
    previous_panel_refs=$(panel_refs "$saved/go.env" "$old") || die 'installed GHCR refs do not match the installed revision'
    previous_panel_ids=$(checked_panel_ids "$saved/next" "$old" "$saved/go.env") || die 'installed GHCR images are unavailable or unverified'
    read -r old_panel old_web old_sub <<<"$previous_panel_refs"
    verify_previous_ghcr || die 'installed GHCR refs, images or Compose containers do not match'
fi

panel_ref=iceslab-backend:$tag
web_ref=iceslab-frontend:$tag
sub_ref=iceslab-sub:$tag
if [[ $image_source == ghcr ]]; then
    pins="$saved/panel-images.env"
    candidate_image_tool "$saved/next" pull-panel "$target" "$pins" || die 'cannot pull verified GHCR panel images'
    [[ -f $pins && ! -L $pins ]] || die 'missing verified GHCR image file'
    refs=$(panel_refs "$pins" "$target") || die 'invalid candidate GHCR refs'
    read -r panel_ref web_ref sub_ref <<<"$refs"
    mapfile -t pin_lines <"$pins"
    [[ ${#pin_lines[@]} == 4 && ${pin_lines[0]} == "GO_PANEL_IMAGE=$panel_ref" &&
        ${pin_lines[1]} == "GO_WEB_IMAGE=$web_ref" && ${pin_lines[2]} == "GO_SUB_IMAGE=$sub_ref" &&
        ${pin_lines[3]} == "GO_IMAGE_SHA=$target" ]] || die 'invalid candidate GHCR image file'
fi
image_env "$saved/go.env" keep >"$saved/next.env"
{
    printf '\nGO_PANEL_IMAGE=%s\nGO_WEB_IMAGE=%s\nGO_SUB_IMAGE=%s\n' "$panel_ref" "$web_ref" "$sub_ref"
    if [[ $image_source == ghcr ]]; then printf 'GO_IMAGE_SHA=%s\n' "$target"; fi
    printf 'GO_IMAGE_SOURCE=%s\n' "$image_source"
} >>"$saved/next.env"
stage() { compose_for "$image_source" "$saved/next" "$saved/next.env" "$@"; }
stage config --format json | panel_layout "$image_source" "$panel_ref" "$web_ref" "$sub_ref" || die 'cannot resolve candidate images'
legacy_queue_preflight() {
    local checkout=$1 gate=$2 file expected actual
    [[ ! -L "$checkout/scripts" && ! -L "$checkout/scripts/ops" ]] || return 1
    for file in scripts/ops/go-queue-preflight.{py,lua}; do
        [[ -f "$checkout/$file" && ! -L "$checkout/$file" ]] || return 1
        expected=$(git -C "$checkout" rev-parse --verify "$target:$file") || return 1
        actual=$(git -C "$checkout" hash-object --no-filters -- "$file") || return 1
        [[ "$actual" == "$expected" ]] || return 1
    done
    python3 -I "$checkout/scripts/ops/go-queue-preflight.py" "$legacy_root" "$gate"
}
if [[ -n "$cutover_gate" ]]; then
    legacy_queue_preflight "$saved/next" "$cutover_gate" || die 'legacy queue preflight failed before stopping Go services'
fi
if [[ $image_source == build ]]; then
    go_build_overlay migrate "$target" | stage -f - build "${build[@]}" --build-arg "PANEL_VERSION=$version" migrate
    go_build_overlay sub "$target" | stage -f - build "${build[@]}" --build-arg "PANEL_VERSION=$version" sub
    go_build_overlay frontend "$target" | stage -f - build "${build[@]}" frontend
fi

candidate_images() {
    local checkout=$1 env_file=$2 backend frontend sub refs mode
    if [[ $image_source == ghcr ]]; then
        mode=$(image_env "$env_file" mode) || return 1
        refs=$(panel_refs "$env_file" "$target") || return 1
        [[ $mode == ghcr && $refs == "$panel_ref $web_ref $sub_ref" ]] || return 1
        checked_panel_ids "$checkout" "$target" "$env_file"
        return
    fi
    backend=$(go_local_image_id "iceslab-backend:$tag" migrate "$target") || die 'candidate backend image does not match target revision and role'
    frontend=$(go_local_image_id "iceslab-frontend:$tag" frontend "$target") || die 'candidate frontend image does not match target revision and role'
    sub=$(go_local_image_id "iceslab-sub:$tag" sub "$target") || die 'candidate subscription image does not match target revision and role'
    [[ $backend != "$frontend" && $backend != "$sub" && $frontend != "$sub" ]] || die 'candidate images share an ID'
    printf '%s\n' "$backend" "$frontend" "$sub"
}
candidate_ids=$(candidate_images "$saved/next" "$saved/next.env") || die 'candidate image verification failed'

declare -a recovery_start_ids=()
declare -a recovery_started_ids=()
declare -A recovery_preexisting_ids=()
declare -A recovery_expected_ids=()
declare -A recovery_actual_ids=()
recovery_river_marker=''

recovery_preflight() {
    local service id project_label working_dir compose_service state
    declare -A seen_ids=()
    recovery_start_ids=()
    recovery_started_ids=()
    recovery_preexisting_ids=()
    recovery_expected_ids=()
    recovery_actual_ids=()
    recovery_restarted_worker_roles=()
    recovery_existing_worker_roles=()
    [[ ${#old_running_services[@]} -eq 9 && ${#old_running_ids[@]} -eq 9 ]] || return 1
    for service in "${old_running_services[@]}"; do
        id=${old_running_ids[$service]:-}
        [[ -n $id && -z ${seen_ids[$id]+x} ]] || return 1
        seen_ids[$id]=1
        recovery_expected_ids[$id]=$service
        project_label=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project"}}' "$id" 2>/dev/null) || return 1
        [[ $project_label == "$project" ]] || return 1
        working_dir=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$id" 2>/dev/null) || return 1
        [[ $working_dir == "$base/src" ]] || return 1
        compose_service=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}}' "$id" 2>/dev/null) || return 1
        [[ $compose_service == "$service" ]] || return 1
        if [[ $installed_image_source == ghcr ]]; then
            container_image_matches "$service" "$id" "$previous_panel_ids" || return 1
        fi
        state=$(docker inspect -f '{{.State.Status}}' "$id" 2>/dev/null) || return 1
        case $state in
            running)
                recovery_preexisting_ids[$id]=$service
                case $service in
                    memberships|scheduler|geo|notifications) recovery_existing_worker_roles+=("$service") ;;
                esac
                ;;
            exited)
                recovery_start_ids+=("$id")
                case $service in
                    memberships|scheduler|geo|notifications) recovery_restarted_worker_roles+=("$service") ;;
                esac
                ;;
            *) return 1 ;;
        esac
    done
}

recovery_inventory() {
    local running id
    recovery_actual_ids=()
    running=$(dc ps -q --status running "${old_running_services[@]}" 2>/dev/null) || return 1
    while IFS= read -r id; do
        [[ -n $id ]] || continue
        recovery_actual_ids[$id]=1
    done <<<"$running"
}

recovery_complete_inventory() {
    local id
    recovery_inventory || return 1
    [[ ${#recovery_actual_ids[@]} -eq ${#old_running_services[@]} ]] || return 1
    for id in "${old_running_containers[@]}"; do
        [[ -n ${recovery_actual_ids[$id]+x} ]] || return 1
    done
    for id in "${!recovery_actual_ids[@]}"; do
        [[ -n ${recovery_expected_ids[$id]+x} ]] || return 1
    done
}

recovery_http_ready() {
    local path=$1 status
    status=$(curl --noproxy '*' -sS --max-time 2 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port$path" 2>/dev/null) || return 1
    [[ $status == 200 ]]
}

recovery_services_ready() {
    local deadline=$((SECONDS + recovery_ready_timeout)) service id inspection running health_status ready
    while (( SECONDS < deadline )); do
        ready=1
        for service in api sub frontend memberships scheduler geo notifications; do
            id=$(dc ps -q --status running "$service" 2>/dev/null) || { ready=0; break; }
            [[ "$id" == "${old_running_ids[$service]:-}" ]] || { ready=0; break; }
            inspection=$(docker inspect -f '{{.State.Running}} {{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$id" 2>/dev/null) || { ready=0; break; }
            read -r running health_status <<<"$inspection"
            [[ $running == true ]] || { ready=0; break; }
            case $service in
                api|sub) [[ $health_status == healthy ]] || { ready=0; break; } ;;
            esac
        done
        if (( ready )) && recovery_worker_processes_ready \
            && recovery_http_ready /health && recovery_http_ready / \
            && river_recovery_queues_ready; then
            return 0
        fi
        sleep 2
    done
    return 1
}

recovery_preexisting_inventory() {
    local id
    recovery_inventory || return 1
    [[ ${#recovery_actual_ids[@]} -eq ${#recovery_preexisting_ids[@]} ]] || return 1
    for id in "${!recovery_actual_ids[@]}"; do
        [[ -n ${recovery_preexisting_ids[$id]+x} ]] || return 1
    done
    for id in "${!recovery_preexisting_ids[@]}"; do
        [[ -n ${recovery_actual_ids[$id]+x} ]] || return 1
    done
}

write_recovery_blocked_marker() {
    local reason=$1 inventory=$2 compensation=${3:-not-attempted}
    cat >"$saved/rollback-required" <<EOF
project=$project
from-sha=$target
target-sha=$old
phase=pre-migration-recovery
backup-status=not-verified
recovery=manual-container-inventory
reason=$reason
inventory=$inventory
compensation=$compensation
EOF
    chmod 600 "$saved/rollback-required"
}

stop_recovery_started() {
    local id state failed=0
    for id in "${recovery_started_ids[@]}"; do
        state=$(docker inspect -f '{{.State.Status}}' "$id" 2>/dev/null) || { failed=1; continue; }
        if [[ $state == running ]]; then
            docker stop "$id" >/dev/null 2>&1 || failed=1
        elif [[ $state != exited ]]; then
            failed=1
        fi
    done
    return "$failed"
}

recovery_start_one() {
    local id=$1
    if docker start "$id" >/dev/null 2>&1; then
        recovery_started_ids+=("$id")
        return 0
    fi
    if [[ $(docker inspect -f '{{.State.Status}}' "$id" 2>/dev/null || true) == running ]]; then
        recovery_started_ids+=("$id")
    fi
    return 1
}

recovery_start_nonworkers() {
    local id service
    for id in "${recovery_start_ids[@]}"; do
        service=${recovery_expected_ids[$id]:-}
        case $service in
            memberships|scheduler|geo|notifications) continue ;;
        esac
        recovery_start_one "$id" || return 1
    done
}

recovery_start_workers() {
    local id service
    for id in "${recovery_start_ids[@]}"; do
        service=${recovery_expected_ids[$id]:-}
        case $service in
            memberships|scheduler|geo|notifications) recovery_start_one "$id" || return 1 ;;
        esac
    done
}

rollback() {
    local rc=${1:-$?}
    trap - EXIT INT TERM
    set +e
    echo "Restoring previous application files only. Recovery directory: $saved" >&2
    mkdir -p "$saved"
    # Write the marker before attempting docker down or file moves. A failed
    # compose shutdown must never erase the only recovery instructions.
    cat >"$saved/rollback-required" <<EOF
project=$project
from-sha=$target
target-sha=$old
phase=$migration_phase
recovery=restore-verified-backup-on-separate-volumes
postgres-backup=$saved/postgres.dump
redis-backup=$saved/redis.rdb
EOF
    chmod 600 "$saved/rollback-required"
    if [[ -d "$saved/src" ]]; then
        if [[ -d src ]]; then
            dc down --timeout 30 || echo 'compose down failed; shared volumes remain unrecovered' >&2
            mv -T src "$saved/failed" || echo 'could not preserve failed checkout' >&2
        fi
        mv -T "$saved/src" src || echo 'could not restore previous checkout' >&2
        cp "$saved/go.env" go.env || true
    fi
    # Never start old writers on a schema that may already contain the new
    # ledger. A compatible rollback must restore the checked backup on separate
    # target volumes; this trap leaves current volumes stopped and evidence intact.
    echo "Rollback not started on shared volumes; restore the verified backups on separate volumes." >&2
    exit "$rc"
}
pre_migration_failure() {
    local rc=$? recovery_failed=0 inventory_status compensation_status
    trap - EXIT INT TERM
    set +e
    mkdir -p "$saved"
    for partial in "$saved/postgres.dump" "$saved/redis.rdb"; do
        if [[ -f "$partial" ]]; then mv -f -- "$partial" "$partial.partial" || true; fi
    done
    cat >"$saved/pre-migration-failure" <<EOF
project=$project
source-sha=$old
target-sha=$target
phase=$migration_phase
backup-status=not-verified
EOF
    chmod 600 "$saved/pre-migration-failure"
    # The old checkout and old compose files are still active at this point.
    # Revalidate every saved ID before starting anything. PostgreSQL and Redis
    # may still be running because the backup failure happens before they are
    # stopped; never stop or restart those already-running containers.
    if ! recovery_preflight; then
        write_recovery_blocked_marker 'preflight-failed' 'not-verified'
        echo 'pre-migration recovery blocked: saved container inventory changed or is incomplete' >&2
        exit "$rc"
    fi
    # A migrate container may have appeared after the first stop. Never use
    # die here: recovery must leave its marker and must not start old writers
    # while the schema owner is active or its inventory is unknowable.
    if ! recovery_migrate_stopped; then
        write_recovery_blocked_marker "go-migrate-$recovery_migrate_reason" 'incomplete' 'not-attempted'
        echo "pre-migration recovery blocked: Go migrate is $recovery_migrate_reason" >&2
        exit "$rc"
    fi
    # Start non-workers first.  Once PostgreSQL is available, take the River
    # marker before starting any worker that was previously stopped.  Existing
    # workers are checked separately and must not be made to report inside the
    # 90-second recovery timeout.
    if ! recovery_start_nonworkers; then
        recovery_failed=1
    elif ! wait_for_recovery_database; then
        recovery_failed=1
    elif ! mark_worker_launch; then
        recovery_failed=1
    else
        recovery_river_marker=$river_marker
        recovery_start_workers || recovery_failed=1
    fi
    if (( recovery_failed )); then
        if stop_recovery_started; then
            if recovery_preexisting_inventory; then
                compensation_status=verified-preexisting-only
            else
                compensation_status=inventory-incomplete
            fi
        else
            compensation_status=stop-failed
            echo 'pre-migration recovery blocked: compensation could not stop every container started by this attempt' >&2
        fi
        inventory_status=incomplete
        write_recovery_blocked_marker 'start-failed' "$inventory_status" "$compensation_status"
        echo 'pre-migration recovery blocked: failed to restore the complete saved container inventory' >&2
        exit "$rc"
    fi
    if ! recovery_complete_inventory; then
        if stop_recovery_started; then
            if recovery_preexisting_inventory; then
                compensation_status=verified-preexisting-only
            else
                compensation_status=inventory-incomplete
            fi
        else
            compensation_status=stop-failed
            echo 'pre-migration recovery blocked: compensation could not stop every container started by this attempt' >&2
        fi
        write_recovery_blocked_marker 'post-start-inventory-failed' 'incomplete' "$compensation_status"
        echo 'pre-migration recovery blocked: post-start inventory is incomplete' >&2
    elif ! recovery_services_ready; then
        if stop_recovery_started; then
            if recovery_preexisting_inventory; then
                compensation_status=verified-preexisting-only
            else
                compensation_status=inventory-incomplete
            fi
        else
            compensation_status=stop-failed
            echo 'pre-migration recovery blocked: compensation could not stop services after readiness failure' >&2
        fi
        if recovery_complete_inventory; then
            inventory_status=complete
        else
            inventory_status=incomplete
        fi
        write_recovery_blocked_marker 'readiness-failed' "$inventory_status" "$compensation_status"
        echo 'pre-migration recovery blocked: restored API, subscription, frontend or worker services are not ready' >&2
    elif ! recovery_complete_inventory; then
        if stop_recovery_started; then
            if recovery_preexisting_inventory; then
                compensation_status=verified-preexisting-only
            else
                compensation_status=inventory-incomplete
            fi
        else
            compensation_status=stop-failed
            echo 'pre-migration recovery blocked: compensation could not stop services after late inventory failure' >&2
        fi
        write_recovery_blocked_marker 'late-inventory-failed' 'incomplete' "$compensation_status"
        echo 'pre-migration recovery blocked: final container inventory changed before SHA restore' >&2
    elif ! recovery_migrate_stopped; then
        if stop_recovery_started; then
            if recovery_preexisting_inventory; then
                compensation_status=verified-preexisting-only
            else
                compensation_status=inventory-incomplete
            fi
        else
            compensation_status=stop-failed
            echo 'pre-migration recovery blocked: compensation could not stop every container started by this attempt' >&2
        fi
        if recovery_complete_inventory; then
            inventory_status=complete
        else
            inventory_status=incomplete
        fi
        write_recovery_blocked_marker "go-migrate-$recovery_migrate_reason" "$inventory_status" "$compensation_status"
        echo "pre-migration recovery blocked: Go migrate is $recovery_migrate_reason before SHA restore" >&2
    elif ! write_installed_value "$(<"$saved/installed")"; then
        write_recovery_blocked_marker 'installed-restore-failed' 'complete' 'stamp-restore-failed'
        echo 'pre-migration recovery blocked: could not restore the previous installed SHA' >&2
    fi
    exit "$rc"
}
if [[ $image_source == ghcr || $installed_image_source == ghcr ]]; then
    capture_old_storage || die 'current database mounts or PostgreSQL data directory changed before stop'
fi
if [[ $installed_image_source == ghcr ]]; then
    verify_previous_ghcr || die 'installed GHCR refs, images or containers changed before stop'
fi
if [[ $image_source == ghcr ]]; then
    stage config --format json | panel_layout ghcr "$panel_ref" "$web_ref" "$sub_ref" ||
        die 'candidate GHCR Compose or current storage changed before stop'
fi
[[ $(candidate_images "$saved/next" "$saved/next.env") == "$candidate_ids" ]] || die 'candidate images changed before stopping current services'
installed_pending="iceslab-update-pending:$project:$(date -u +%Y%m%dT%H%M%SZ)"
migration_phase=before-first-stop
trap pre_migration_failure EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
if ! write_installed_value "$installed_pending"; then
    trap - EXIT INT TERM
    die 'cannot atomically mark the installation as updating'
fi
migration_phase=pre-migration
# Stop new downloads first. Keep the publisher and journal receiver reachable.
dc stop frontend
deadline=$((SECONDS + 90))
while :; do
    counters=$(dc exec -T sub wget -T 5 -qO- http://127.0.0.1:3100/-/live | python3 -c '
import json, sys
data = json.load(sys.stdin)
pending, dropped = data["journalPending"], data["journalDropped"]
if any(type(n) is not int or n < 0 for n in (pending, dropped)):
    sys.exit("invalid journal counters")
# Legacy memory-only deployments do not expose any fetch fields.
fields = ("fetchPending", "fetchWriting", "fetchUncertain", "fetchRefused", "fetchWrites", "fetchWriteErrors")
if any(key.startswith("fetch") for key in data):
    if any(type(data.get(key)) is not int or data[key] < 0 for key in fields) or type(data.get("fetchJournalFailed")) is not bool:
        sys.exit("invalid fetch journal counters")
    if data["fetchJournalFailed"] or data["fetchUncertain"]:
        sys.exit("fetch journal requires reconciliation before upgrade")
    pending += data["fetchPending"] + data["fetchWriting"]
print(int(pending != 0), int(dropped != 0))')
    read -r pending dropped <<<"$counters"
    [[ $dropped == 0 ]] || die 'subscription journal has lost events, investigate before updating'
    if [[ $pending == 0 ]]; then break; fi
    (( SECONDS < deadline )) || die 'subscription journal did not drain'
    sleep 1
done
echo 'Subscription journal drained'
dc stop sub scheduler geo memberships notifications api
go_migrate_stopped
dc exec -T postgres sh -ec 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc --no-owner --no-acl' >"$saved/postgres.dump"
dc exec -T postgres pg_restore -l <"$saved/postgres.dump" >/dev/null
dc exec -T redis sh -ec 'p=$(mktemp); trap "rm -f -- $p" EXIT; redis-cli --rdb "$p" >/dev/null; redis-check-rdb "$p" >/dev/null; cat "$p"' >"$saved/redis.rdb"
[[ -s "$saved/postgres.dump" && -s "$saved/redis.rdb" ]] || die 'empty database backup'
[[ $(candidate_images "$saved/next" "$saved/next.env") == "$candidate_ids" ]] || die 'candidate images changed before switching checkout'
migration_phase=attempted
trap rollback EXIT
dc down --timeout 30
mv -T src "$saved/src"
mv -T "$saved/next" src
mv -T "$saved/next.env" go.env
active_image_source=$image_source
[[ $(git -C src rev-parse HEAD) == "$target" ]] || die 'staged checkout SHA changed before writer start'
if [[ -n "$cutover_gate" ]]; then
    legacy_source_sha=$(go_route_git_sha "$legacy_root") || die 'legacy source SHA is not verifiable before Go writer start'
    legacy_writers_stopped "$legacy_root" || die 'legacy writers or migrate became active before Go writer start'
    go_cutover_gate_valid "$cutover_gate" "$project" "$legacy_source_sha" "$target" || die 'legacy-to-Go gate changed before Go writer start'
fi
[[ $(candidate_images "$base/src" "$base/go.env") == "$candidate_ids" ]] || die 'candidate images changed before writer start'
if [[ $image_source == ghcr ]]; then
    verify_ghcr_checkout "$base/src" || die 'GHCR checkout changed before writer start'
    dc config --format json | panel_layout ghcr "$panel_ref" "$web_ref" "$sub_ref" || die 'active GHCR Compose references changed before writer start'
fi
if [[ -n "$cutover_gate" ]]; then
    cutover_ready() {
        go_cutover_gate_valid "$@" &&
            legacy_queue_preflight "$base/src" "$1"
    }
    go_route_consume_gate "$cutover_gate" cutover_ready "$project" "$legacy_source_sha" "$target" || die 'legacy-to-go gate could not be consumed; no new Go writers started'
fi
dc up -d --no-build --pull never --wait --wait-timeout 120 postgres redis
mark_worker_launch || die 'cannot read worker launch time'
if [[ $image_source == ghcr ]]; then
    dc config --format json | panel_layout ghcr "$panel_ref" "$web_ref" "$sub_ref" || die 'active GHCR Compose references changed before activation'
    [[ $(candidate_images "$base/src" "$base/go.env") == "$candidate_ids" ]] || die 'GHCR image IDs changed before activation'
fi
dc up -d --no-build --pull never --wait --wait-timeout 180
if [[ $image_source == ghcr ]]; then
    for service in migrate api sub frontend memberships scheduler geo notifications; do
        id=$(dc ps -a -q "$service") || die "cannot inventory activated GHCR service: $service"
        [[ $id =~ ^[a-f0-9]+$ ]] && container_image_matches "$service" "$id" "$candidate_ids" ||
            die "activated GHCR service has an unexpected image ID: $service"
    done
fi
health || die 'new API failed health check'
workers_ready || die 'new Go workers did not pass process and River freshness checks'

finalize_publish() {
    local rc=$?
    trap - EXIT INT TERM
    if [[ -f installed && $(<installed) == "$target" ]]; then
        # The new checkout has already passed health and worker readiness. A
        # TERM in the tiny publication window must not restore old src over a
        # matching final SHA.
        exit "$rc"
    fi
    rollback "$rc"
}
migration_phase=publishing
trap finalize_publish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
write_installed_value "$target" || die 'could not publish the completed installed SHA'
trap - EXIT INT TERM
echo "Healthy: $target. Previous checkout and private backups: $saved"
