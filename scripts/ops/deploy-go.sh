#!/usr/bin/env bash
# Update the Go application only. Database migrations must be backwards compatible.
set -Eeuo pipefail
umask 077
die() { printf 'iceslab: %s\n' "$*" >&2; exit 1; }
case "${1:-}" in
    --help|-h) echo 'usage: [ICESLAB_RELEASE=vX.Y.Z] GO_PROJECT=iceslab-go bash scripts/iceslab.sh deploy-go [--cache|--no-cache]'; exit 0 ;;
    --no-cache) build=(--no-cache); shift ;;
    --cache) build=(); shift ;;
    '') build=() ;;
    *) die 'expected --cache or --no-cache' ;;
esac
[[ $# == 0 && $EUID == 0 ]] || die 'run as root with no extra arguments'
project=${GO_PROJECT:-iceslab-go}
[[ $project =~ ^iceslab-go(-[a-z0-9]+)*$ ]] || die 'invalid project'
for key in ${!GO_@} ${!COMPOSE_@}; do unset "$key"; done
ops=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
base=/opt/$project
[[ ! -L $base && ! -L $base/src && -f $base/installed && -f $base/go.env ]] || die 'no completed Go installation'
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
dc() { docker compose -p "$project" --env-file go.env -f src/docker-compose.go.yml "${extra[@]}" "$@"; }
health() {
    [[ $(curl --noproxy '*' -sS --max-time 10 -o /dev/null -w '%{http_code}' "http://127.0.0.1:$port/health") == 200 ]]
}
source "$ops/go-workers.sh"
dc config --quiet
health || die 'current API unhealthy'
for service in api sub frontend postgres redis memberships scheduler geo notifications; do
    id=$(dc ps -q --status running "$service")
    [[ -n $id && $(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' "$id") == "$base/src" ]] || die "unexpected service: $service"
    case "$service" in
        memberships|scheduler|geo|notifications) old_worker_ids[$service]=$id ;;
    esac
done
git -C src fetch --no-tags origin "$ref"
target=$(git -C src rev-parse --verify 'FETCH_HEAD^{commit}')
[[ -z ${ICESLAB_REF_SHA:-} || $target == "$ICESLAB_REF_SHA" ]] || die 'unexpected target SHA'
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
(umask 022; git clone --quiet --depth=1 --single-branch --branch "$release" "$repo" "$saved/next")
[[ $(git -C "$saved/next" rev-parse HEAD) == "$target" ]] || die 'branch moved during build preparation'
sed -E '/^GO_(PANEL|WEB)_IMAGE=/d' go.env >"$saved/next.env"
printf '\nGO_PANEL_IMAGE=iceslab-go-panel:%s\nGO_WEB_IMAGE=iceslab-go-web:%s\n' "$tag" "$tag" >>"$saved/next.env"
stage() { docker compose -p "$project" --env-file "$saved/next.env" -f "$saved/next/docker-compose.go.yml" "${extra[@]}" "$@"; }
stage config --quiet
version=$release
if [[ $release == blackhole ]]; then
    version=${target:0:7}
else
    [[ -z $(git -C "$saved/next" branch --show-current) && $(git -C "$saved/next" rev-parse --verify "$ref^{commit}") == "$target" ]] || die 'release checkout mismatch'
fi
stage build "${build[@]}" --build-arg "PANEL_VERSION=$version" migrate
stage build "${build[@]}" frontend

rollback() {
    local rc=$?
    trap - EXIT INT TERM
    echo "Restoring previous application. Backup directory: $saved" >&2
    if [[ -d "$saved/src" ]]; then
        if [[ -d src ]]; then
            dc down --timeout 30
            mv -T src "$saved/failed"
        fi
        mv -T "$saved/src" src
        cp "$saved/go.env" go.env
        cp "$saved/installed" installed
    fi
    # A failed backup can leave the original containers stopped but reusable.
    # Require fresh queue registration even if Compose reuses their IDs.
    dc up -d --no-build --pull never --wait --wait-timeout 120 postgres redis
    dc stop memberships scheduler geo notifications
    old_worker_ids=()
    mark_worker_launch || die 'cannot read rollback worker launch time'
    dc up -d --no-build --pull never --wait --wait-timeout 180
    health || die 'previous API failed health check'
    workers_ready || die 'previous Go workers failed to register after rollback'
    exit "$rc"
}
resume_frontend() {
    local rc=$?
    trap - EXIT INT TERM
    dc start frontend
    exit "$rc"
}
trap resume_frontend EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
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
print(pending, dropped)')
    read -r pending dropped <<<"$counters"
    [[ $dropped == 0 ]] || die 'subscription journal has lost events, investigate before updating'
    if [[ $pending == 0 ]]; then break; fi
    (( SECONDS < deadline )) || die 'subscription journal did not drain'
    sleep 1
done
echo 'Subscription journal drained'
trap rollback EXIT
dc stop sub scheduler geo memberships notifications api
dc exec -T postgres sh -ec 'pg_dump -U "$POSTGRES_USER" -d "$POSTGRES_DB" -Fc --no-owner --no-acl' >"$saved/postgres.dump"
dc exec -T postgres pg_restore -l <"$saved/postgres.dump" >/dev/null
dc exec -T redis sh -ec 'p=$(mktemp); trap "rm -f -- $p" EXIT; redis-cli --rdb "$p" >/dev/null; redis-check-rdb "$p" >/dev/null; cat "$p"' >"$saved/redis.rdb"
[[ -s "$saved/postgres.dump" && -s "$saved/redis.rdb" ]] || die 'empty database backup'
dc down --timeout 30
mv -T src "$saved/src"
mv -T "$saved/next" src
mv -T "$saved/next.env" go.env
dc up -d --no-build --pull never --wait --wait-timeout 120 postgres redis
mark_worker_launch || die 'cannot read worker launch time'
dc up -d --no-build --pull never --wait --wait-timeout 180
health || die 'new API failed health check'
workers_ready || die 'new Go workers did not pass process and River freshness checks'
printf '%s\n' "$target" >"$saved/next.sha"
mv -T "$saved/next.sha" installed
trap - EXIT INT TERM
echo "Healthy: $target. Previous checkout and private backups: $saved"
