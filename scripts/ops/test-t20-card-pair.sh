#!/usr/bin/env bash
# Invoked only via the paired Node runner. FD 3/4 carry the synthetic fixture
# in private pipes. The operator token never goes into the test event log.
set -euo pipefail
umask 077
[[ $# == 1 && $1 == --pipe && ! -t 0 && ! -t 1 ]] || exit 2
exec 3> >(cat)
exec 4<&0
exec 5< <(cat <&4 3>&-)
exec 4<&5
exec 1>&2
export ICESLAB_E4_T20_CARD=1
[[ $EUID != 0 ]]
cd -- "$(dirname -- "$0")/../.."
cache="${GOMODCACHE:-$HOME/go/pkg/mod}"
toolchain="$cache/golang.org/toolchain@v0.0.1-go1.27.3.linux-amd64/bin"
if [[ -x "$toolchain/go" ]]; then export PATH="$toolchain:$PATH"; fi
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
go version
export GOENV=off GOVCS='*:off' GOWORK="$PWD/go.work"
for key in ${!PG@}; do unset "$key"; done
unset GOFLAGS ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL
export GONOPROXY=none GOPRIVATE=none
tmp=$(mktemp -d /tmp/iceslab-card.XXXXXXXX)
trap 'rm -f -- "$tmp/app.test" "$tmp/caddy"; rmdir -- "$tmp"' EXIT
go test -race -mod=readonly -buildvcs=false -c -o "$tmp/app.test" ./apps/panel/parity
(
 cd "$cache/github.com/caddyserver/caddy/v2@v2.11.7"
 GOWORK=off go build -buildvcs=false -mod=readonly -o "$tmp/caddy" ./cmd/caddy
)
export ICESLAB_E4_HAPP_EDGE=1 ICESLAB_E4_CADDY_BIN="$tmp/caddy"
ICESLAB_E4_CADDY_SHA256=$(sha256sum "$tmp/caddy" | cut -d' ' -f1)
export ICESLAB_E4_CADDY_SHA256
export tmp
export initial_net=$(readlink /proc/self/ns/net)
unshare --net --map-current-user --keep-caps -- bash -euo pipefail <<'ISOLATE'
[[ $(readlink /proc/self/ns/net) != "$initial_net" && $(/usr/sbin/ip -o link show | wc -l) == 1 ]]
/usr/sbin/ip link set lo up
[[ -z $(/usr/sbin/ip route show table all default) && -z $(/usr/sbin/ip -6 route show table all default) ]]
setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all pg_virtualenv -t -v 16 -o listen_addresses=localhost -o "unix_socket_directories=$tmp" bash -euo pipefail <<'RUN'
export PGHOST=127.0.0.1
cd apps/panel/parity
createdb iceslab_product_access_test
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_product_access_test"
"$tmp/app.test" -test.v -test.timeout=130s -test.run '^TestTemplatePreviewIsIsolated$' | python3 -I -c '
import re,sys
lines=sys.stdin.read().splitlines()
for l in lines:
    if re.fullmatch(r" +template_isolation_test.go:[0-9]+: [a-zA-Z0-9 =_-]+",l):print(l)
if not (len(lines)==5 and lines[0]=="=== RUN   TestTemplatePreviewIsIsolated" and
        re.fullmatch(r" +template_isolation_test\.go:[0-9]+: S2 Caddy migration active revoked rotated neighbor verified",lines[1]) and
        re.fullmatch(r" +template_isolation_test\.go:[0-9]+: T20 offline edge card verified",lines[2]) and
        re.fullmatch(r"--- PASS: TestTemplatePreviewIsIsolated \([0-9.]+s\)",lines[3]) and lines[-1]=="PASS"):
    raise SystemExit("T20 unexpected test events")
print(lines[3])'
RUN
ISOLATE
