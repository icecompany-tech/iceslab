#!/usr/bin/env bash
# Opt-in renderer smoke. No external routes, downloads, host address changes
# or calls to the panel. Run as an ordinary unprivileged Linux user.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
test "$(id -u)" != 0
: "${LOCAL_XRAY_ZIP:?set LOCAL_XRAY_ZIP to an existing local Xray-linux-64.zip}"
case "$LOCAL_XRAY_ZIP" in
  /*) ;;
  *) printf '%s\n' 'LOCAL_XRAY_ZIP must be an absolute path' >&2; exit 2 ;;
esac
xray_zip=$LOCAL_XRAY_ZIP
test -f "$xray_zip"
test "$(sha256sum "$xray_zip" | awk '{print $1}')" = \
  23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae
tmp=$(mktemp -d /tmp/iceslab-shared-smoke.XXXXXXXX)
trap 'if [[ "$tmp" =~ ^/tmp/iceslab-shared-smoke\.[a-zA-Z0-9]{8}$ ]]; then rm -r -- "$tmp"; fi' EXIT
cd apps/node
zip_binary_sha=$(
  python3 -I - "$xray_zip" "$tmp/xray" <<'PY'
import hashlib
import pathlib
import sys
import zipfile

archive, output = map(pathlib.Path, sys.argv[1:])
with zipfile.ZipFile(archive) as zf:
    info = zf.getinfo("xray")
    if info.is_dir() or info.filename != "xray":
        raise SystemExit("ZIP member xray is not a regular file")
    data = zf.read(info)
output.write_bytes(data)
print(hashlib.sha256(data).hexdigest())
PY
)
chmod 0700 "$tmp/xray"
test -x "$tmp/xray"
test "$(sha256sum "$tmp/xray" | awk '{print $1}')" = "$zip_binary_sha"

GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
  go test -mod=readonly -c -o "$tmp/shared-live.test" ./internal/core/xray

test "$zip_binary_sha" = 8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed
parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
test -n "$parent_user" -a -n "$parent_net"
unshare --user --map-root-user --net --pid --fork --kill-child \
  bash -euo pipefail -s -- "$parent_user" "$parent_net" "$tmp/shared-live.test" \
  "$tmp/xray" "$zip_binary_sha" >"$tmp/report" <<'INNER'
parent_user=$1 parent_net=$2 test_bin=$3 xray_bin=$4 xray_sha=$5
active_user=$(readlink /proc/self/ns/user)
active_net=$(readlink /proc/self/ns/net)
test "$active_user" != "$parent_user" -a "$active_net" != "$parent_net"
test "$(id -u)" = 0
set -- $(cat /proc/self/uid_map)
test "$#" = 3 -a "$1" = 0 -a "$2" != 0 -a "$3" = 1
test "$(ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//' | sort | paste -sd, -)" = lo
test -z "$(ip -4 route show default)"
test -z "$(ip -6 route show default)"
ip link set lo up                 # only after all isolation checks above
ip addr add 10.77.0.11/32 dev lo
ip addr add 10.77.0.12/32 dev lo
export ICESLAB_SHARED_SOURCE_LIVE=1
export ICESLAB_XHTTP_LIVE=1
export ICESLAB_XHTTP_PARENT_USER_NS="$parent_user"
export ICESLAB_XHTTP_PARENT_NET_NS="$parent_net"
export XRAY_BIN="$xray_bin"
export ICESLAB_XHTTP_XRAY_SHA256="$xray_sha"
exec "$test_bin" -test.v \
  -test.run '^TestLiveSharedSourceRenderer$' \
  -test.timeout=45s
INNER

test "$(grep -c '^=== RUN   TestLiveSharedSourceRenderer$' "$tmp/report")" = 1
test "$(grep -c '^--- PASS: TestLiveSharedSourceRenderer ' "$tmp/report")" = 1
if grep -Eq 'SKIP|FAIL' "$tmp/report"; then exit 1; fi
echo 'PASS TestLiveSharedSourceRenderer: 3 credentials, 2 sources, 1 withdrawal'
