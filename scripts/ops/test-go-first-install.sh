#!/bin/bash
# Offline Linux rehearsal. A new network namespace and pg_virtualenv own all listeners.
set -euo pipefail
umask 077
[[ $EUID != 0 ]]
case "$#:${1-}" in
    0:) mode=synthetic ;;
    1:--xray) mode=xray ;;
    1:--xray-sockopt) mode=sockopt ;;
    1:--xray-unconfirmed) mode=unconfirmed ;;
    1:--xray-overlap) mode=overlap ;;
    1:--xray-migration) mode=migration ;;
    1:--xray-migration-usage) mode=usage ;;
    1:--xray-acl) mode=acl ;;
    1:--xray-addon) mode=addon ;;
    1:--xray-ten) mode=ten ;;
    *) echo "usage: $0 [--xray|--xray-sockopt|--xray-unconfirmed|--xray-overlap|--xray-migration|--xray-migration-usage|--xray-acl|--xray-addon|--xray-ten]" >&2; exit 2 ;;
esac
cd "$(dirname "$0")/../.."
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOENV=off GOFLAGS='' GOVCS='*:off'
export GOWORK="$PWD/go.work" GONOPROXY=none GOPRIVATE=none
tmp=$(mktemp -d /tmp/iceslab-first-install.XXXXXXXX)
trap 'rm -f -- "$tmp/mini.go" "$tmp/mini" "$tmp/overlap.test" "$tmp/usage.test" "$tmp/agent" "$tmp/iceslab" "$tmp/xray" "$tmp/hosts"; rmdir -- "$tmp"' EXIT
version=i1-local
migrations="$PWD/apps/panel/db/migrations"
go build -buildvcs=false -mod=readonly -ldflags "-X main.version=$version" -o "$tmp/iceslab" ./apps/panel/cmd/iceslab
cat >"$tmp/mini.go" <<'GO'
package main
import (
    "crypto/tls"
    "net/http"
    "os"

    "github.com/alicebob/miniredis/v2"
)
func main() {
    if len(os.Args) == 2 && os.Args[1] == "origin" {
        s := &http.Server{Addr: "192.0.2.10:24444", Handler: http.NotFoundHandler(),
            TLSConfig: &tls.Config{MinVersion: tls.VersionTLS13}}
        panic(s.ListenAndServeTLS("origin.crt", "origin.key"))
    }
    server := miniredis.NewMiniRedis()
    if err := server.StartAddr("127.0.0.1:6379"); err != nil { panic(err) }
    select{}
}
GO
go build -buildvcs=false -mod=readonly -o "$tmp/mini" "$tmp/mini.go"
target=./cmd/synth-agent
if [[ $mode != synthetic ]]; then
    target=.
    python3 -I -B - "${LOCAL_XRAY_ZIP:?local Xray 26.3.27 archive required}" "$tmp/xray" <<'PY'
from hashlib import sha256
from io import BytesIO
from pathlib import Path
from sys import argv
from zipfile import ZipFile

data = Path(argv[1]).read_bytes()
if sha256(data).hexdigest() != '23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae':
    raise SystemExit('unexpected Xray archive')
with ZipFile(BytesIO(data)) as archive:
    core = archive.read('xray')
if sha256(core).hexdigest() != '8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed':
    raise SystemExit('unexpected Xray binary')
Path(argv[2]).write_bytes(core)
PY
    chmod 700 "$tmp/xray"
fi
if [[ $mode == xray || $mode == sockopt || $mode == migration || $mode == usage || $mode == acl || $mode == addon || $mode == ten ]]; then
    GOWORK=off go -C apps/node test -c -buildvcs=false -mod=readonly -o "$tmp/agent" ./cmd/synth-agent
else
    GOWORK=off go -C apps/node build -buildvcs=false -mod=readonly -o "$tmp/agent" "$target"
fi
if [[ $mode == overlap ]]; then
    go test -c -buildvcs=false -mod=readonly -o "$tmp/overlap.test" ./apps/panel/internal/provisioning/membership
fi
if [[ $mode == usage ]]; then
    go test -c -buildvcs=false -mod=readonly -o "$tmp/usage.test" ./apps/panel/internal/metering/contract
fi
for key in ${!PG@}; do unset "$key"; done
export initial_net=$(readlink /proc/self/ns/net)
export initial_mnt=$(readlink /proc/self/ns/mnt)
export tmp migrations version mode
unshare --net --map-current-user --keep-caps --mount --propagation private --pid --fork --kill-child --mount-proc -- bash -euo pipefail <<'ISOLATE'
[[ $(readlink /proc/self/ns/net) != "$initial_net" && $(/usr/sbin/ip -o link show | wc -l) == 1 ]]
/usr/sbin/ip link set lo up
if [[ $mode != synthetic ]]; then
    # TEST-NET-1 is local to this disposable namespace. REALITY's TLS origin
    # listens here and the clients use the actual panel-issued loopback URI.
    /usr/sbin/ip addr add 192.0.2.10/32 dev lo
    # Serve the node's health-check name only inside this private mount namespace.
    [[ $(readlink /proc/self/ns/mnt) != "$initial_mnt" ]]
    printf '%s\n' '127.0.0.1 localhost' '::1 localhost' '192.0.2.10 one.one.one.one' >"$tmp/hosts"
    mount -n --bind "$tmp/hosts" /etc/hosts
    mount -n -o remount,bind,ro /etc/hosts
fi
[[ -z $(/usr/sbin/ip route show table all default) && -z $(/usr/sbin/ip -6 route show table all default) ]]
setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all pg_virtualenv -t -v 16 -o listen_addresses=localhost -o "unix_socket_directories=$tmp" bash -euo pipefail <<'RUN' 2>&1 | sed -unE '/^(PASS I1|FAIL I1|INFO I1|Creating new PostgreSQL cluster|Dropping cluster)/p'
export PGHOST=127.0.0.1
python3 -I -B -u scripts/ops/test-go-first-install.py "$tmp" "$migrations" "$version" "$mode"
RUN
ISOLATE
