#!/usr/bin/env bash
# Fresh Go install. A prepared release can be started later with the same command.
set -Eeuo pipefail
umask 077
die() { printf 'iceslab: %s\n' "$*" >&2; exit 1; }
[[ $EUID == 0 ]] || die 'run as root'
for tool in docker git curl openssl getent flock python3; do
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
base=/opt/$project
port=${GO_HTTP_PORT:-8080}
[[ $port =~ ^[1-9][0-9]{0,4}$ && $port -gt 1023 && $port -le 65535 ]] || die 'invalid local port'
ip=${GO_PANEL_PUBLIC_IP:-$(getent ahostsv4 "$domain" | awk 'NR==1{print $1}')}
python3 -c 'import ipaddress,sys; ipaddress.ip_address(sys.argv[1])' "$ip" || die 'check domain DNS'
[[ ! -L $base ]] || die 'unexpected symlink'
install -d -m 700 "$base"
cd "$base"
exec 9>install.lock
flock -n 9 || die 'another installation is running'
if [[ ! -e src ]]; then
    # Docker COPY preserves checkout modes. Migration SQL and nginx includes
    # must be readable by the non-root image users. Keep secrets under 077.
    (umask 022; git clone --quiet --depth=1 --single-branch --branch "$release" "$repo" src)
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
[[ ! -e installed ]] || die 'already installed; use the upgrade procedure'
containers=$(docker ps -aq --filter "label=com.docker.compose.project=$project")
volumes=$(docker volume ls -q --filter "label=com.docker.compose.project=$project")
[[ -z $containers && -z $volumes ]] || die 'project or volumes already exist; inspect before retry'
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
GO_PANEL_IMAGE=iceslab-go-panel:$sha
GO_WEB_IMAGE=iceslab-go-web:$sha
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
if [[ ${GO_EXISTING_PROXY:-0} != 1 ]]; then
    printf '%s {\n reverse_proxy 127.0.0.1:%s\n}\n' "$domain" "$port" >Caddyfile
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
    files+=(-f "$base/edge.yml")
fi
dc() { docker compose -p "$project" --env-file "$base/go.env" "${files[@]}" "$@"; }
dc config --quiet
printf 'Building %s at %s\n' "$release" "$sha"
if [[ ! -f prepared || $(cat prepared) != "$sha" ]]; then
    version=$release
    if [[ $version == blackhole ]]; then version=${sha:0:7}; fi
    dc build --build-arg "PANEL_VERSION=$version" migrate
    dc build frontend
    printf '%s\n' "$sha" >prepared
fi
# Let only the non-root image user read its leaf keys inside each mount.
image=$(dc config --format json | python3 -c 'import json,sys; print(json.load(sys.stdin)["services"]["migrate"]["image"])')
uid=$(docker run --rm --network none --entrypoint id "$image" -u)
[[ $uid =~ ^[1-9][0-9]*$ ]] || die 'expected a non-root runtime user'
chown "$uid" tls/api/server.key tls/sub/client.key
chmod 600 tls/api/server.key tls/sub/client.key
dc pull --policy missing postgres redis
if [[ ${GO_PREPARE_ONLY:-0} == 1 ]]; then exit 0; fi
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
