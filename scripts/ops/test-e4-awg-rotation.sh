#!/usr/bin/env bash
# Synthetic panel -> real WGConf -> userspace AmneziaWG in disposable namespaces.
set -euo pipefail
umask 077
agent=0
partial=0
if [[ $# == 1 && $1 == --partial ]]; then
  agent=1
  partial=1
elif [[ $# == 1 && $1 == --agent ]]; then
  agent=1
elif [[ $# != 0 ]]; then
  exit 2
fi
children=()
engine=${ICESLAB_AWG_TUNNEL_BINARY-}
[[ $EUID != 0 && $engine == /* && -f $engine && ! -L $engine && -c /dev/net/tun ]] || exit 77
unshare -Urn true || exit 77
cd "$(dirname "$0")/../.."
for key in ${!PG@} ${!ICESLAB_@}; do unset "$key"; done
unset GOFLAGS
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOVCS='*:off' GOWORK="$PWD/go.work"
work=$(mktemp -d /tmp/iceslab-rotation.XXXXXXXX)
cleanup(){
  local result=$?
  if (( ${#children[@]} )); then
    : > "$work/failed"
    for pid in "${children[@]}"; do wait "$pid" || result=1; done
  fi
  rm -f -- "$work"/{samples.json,geometry.json,geometry.tmp,parity.test,engine,node.test,cli,failed,awg0.sock,awg3.sock} \
    "$work"/records{2,3,4,5,6,rotated,revoked,pending}{,.tmp,.awg0,.awg3} || result=1
  rmdir -- "$work" || result=1
  exit "$result"
}
trap cleanup EXIT
install -m 700 -- "$engine" "$work/engine"
[[ $(sha256sum "$work/engine" | cut -d' ' -f1) == 6dcb26ff075ca21ef6b1c5f2d0e075b327dc2c1630b6b92d6c3508120588f687 ]]
go test -tags iceslab_rotation_lab -race -mod=readonly -buildvcs=false -c -o "$work/parity.test" ./apps/panel/parity
export ICESLAB_ROTATION_LAB="$work"
ICESLAB_ROTATION_PARENT=$(readlink /proc/self/ns/net)
parent_user=$(readlink /proc/self/ns/user)
parent_mnt=$(readlink /proc/self/ns/mnt)
export ICESLAB_ROTATION_PARENT parent_user parent_mnt
panel() {
unshare --net --map-current-user --keep-caps -- bash -euo pipefail <<'PANEL'
[[ $(readlink /proc/self/ns/net) != "$ICESLAB_ROTATION_PARENT" && $(/usr/sbin/ip -o link show | wc -l) == 1 ]]
/usr/sbin/ip link set lo up
[[ -z $(/usr/sbin/ip route show table all default) && -z $(/usr/sbin/ip -6 route show table all default) ]]
setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all pg_virtualenv -t -v 16 \
  -o listen_addresses=localhost -o "unix_socket_directories=$ICESLAB_ROTATION_LAB" bash -euo pipefail <<'DB' 2>&1 | sed -unE '/^(PASS rotation source$|FAIL rotation source|U3 timing |Creating new PostgreSQL cluster|Dropping cluster)/p'
export PGHOST=127.0.0.1
createdb iceslab_product_access_test
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://127.0.0.1:$PGPORT/iceslab_product_access_test"
cd apps/panel/parity
"$ICESLAB_ROTATION_LAB/parity.test" -test.v -test.run '^TestE4RotationTunnelSource$' -test.timeout=120s 2>&1 | python3 -I -c '
import re,sys
rows=sys.stdin.read().splitlines()
name="TestE4RotationTunnelSource"
if not rows or rows[-1]!="PASS" or [s for s in rows if s.startswith("=== RUN")]!=["=== RUN   "+name] or sum(s.startswith("--- PASS: "+name+" ") for s in rows)!=1 or any(s.startswith(("--- SKIP","--- FAIL","WARNING: DATA RACE")) for s in rows):
    print("FAIL rotation source", *[m[1] for s in rows if (m:=re.search(r"(?:node location |^\s*)([a-z0-9_]+_test\.go:\d+)",s))])
    sys.exit(1)
times=[m[1] for s in rows if (m:=re.fullmatch(r"\s*e4_credential_rotation_test.go:\d+: (U3 timing (?:reissue|disable|restore) page_ms=\d+ ack_ms=\d+)",s))]
if [s.split()[2] for s in times] != ["reissue","reissue","disable","restore"]:
    print("FAIL rotation source timing")
    sys.exit(1)
for row in times: print(row)
print("PASS rotation source")
'
DB
PANEL
}
tunnel() {
  local gen=$1
  ICESLAB_E4_AWG3_TUNNEL="$gen" ICESLAB_AWG_ORDERED_LAB=1 \
    unshare -Urnm --pid --fork --kill-child=KILL --mount-proc -- bash -euo pipefail <<'LAB'
[[ $(readlink /proc/self/ns/net) != "$ICESLAB_ROTATION_PARENT" && $(readlink /proc/self/ns/mnt) != "$parent_mnt" && $(readlink /proc/self/ns/user) != "$parent_user" ]]
[[ $(/usr/sbin/ip -o link show | wc -l) == 1 && $(readlink -f /var/run) == /run ]]
mount --make-rprivate /
mount -t tmpfs -o size=4m,nosuid,nodev,noexec,mode=0700 tmpfs /run
/usr/sbin/ip link set lo up
python3 -I scripts/ops/test-e4-awg-rotation.py
LAB
}
if ((agent)); then
  export ICESLAB_ROTATION_AGENT=1 ICESLAB_ROTATION_PARTIAL="$partial"
  install -m 700 -- scripts/ops/test-e4-awg-rotation-cli.py "$work/cli"
  go test -tags iceslab_rotation_lab -race -mod=readonly -buildvcs=false -c -o "$work/node.test" ./apps/node/internal/server
  for gen in 0 1; do
    tunnel "$gen" &
    children+=("$!")
  done
  panel
  for pid in "${children[@]}"; do wait "$pid"; done
  children=()
  if (( partial )); then echo 'PASS rotation partial: 503, pending, same job, fresh revision and receipt'; fi
  echo 'PASS rotation adapter mTLS, dual TUN, stale revisions refused, disable and restore A, link-only changes preserve A and B'
else
  panel
  for gen in 0 1; do tunnel "$gen"; done
fi
