#!/usr/bin/env bash
# Real kernel reads in a disposable, unprivileged user + network namespace.
set -euo pipefail
umask 077
blocked() { echo "BLOCKED: $1" >&2; exit 77; }
[[ $(id -u) != 0 ]] || blocked "run as a non-root user"
for tool in unshare ip go readlink stat python3; do
  command -v "$tool" >/dev/null || blocked "$tool is required"
done
[[ ! -L /usr/sbin/nft && -x /usr/sbin/nft && -f /usr/sbin/nft && $(stat -c %u /usr/sbin/nft) == 0 ]] || blocked "untrusted nft"
(( (8#$(stat -c %a /usr/sbin/nft) & 0022) == 0 )) || blocked "writable nft"
root=$(cd "$(dirname "$0")/../.." && pwd)
tmp=$(mktemp -d)
trap 'rm -f -- "$tmp/agent.test" "$tmp/collector.test" "$tmp/out"; rmdir -- "$tmp"' EXIT
cd "$root/apps/node"
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off
go test -buildvcs=false -mod=readonly -c -o "$tmp/collector.test" ./internal/nativegre
go test -buildvcs=false -mod=readonly -c -o "$tmp/agent.test" ./internal/server
parent_net=$(readlink /proc/self/ns/net)
parent_user=$(readlink /proc/self/ns/user)
export parent_net parent_user tmp
unshare -Urn true || blocked "isolated network namespace unavailable"
unshare -Urn bash -euo pipefail <<'SH'
[[ -n $parent_net && -n $parent_user ]]
net=$(readlink /proc/self/ns/net)
user=$(readlink /proc/self/ns/user)
[[ -n $net && -n $user && $net != "$parent_net" && $user != "$parent_user" ]]
[[ $(ip -o link show | cut -d: -f2) == ' lo' ]]
ip link set lo up
ip link add inv0 type dummy || { echo "BLOCKED: dummy link unavailable"; exit 77; }
ip link set inv0 up
ip addr add 10.77.0.11/24 dev inv0
ip addr add 10.77.0.12/32 dev inv0
ip addr add 10.80.0.0/31 dev inv0 noprefixroute
ip route add blackhole 198.18.10.0/24 table 61001
ip rule add priority 61002 lookup 61001
ip rule add priority 61003 to 198.18.11.0/24 prohibit
for family in -4 -6; do
  routes=$(ip "$family" route show table all default)
  [[ -z $routes ]]
done
export ICESLAB_GRE_INVENTORY_LAB=1
check() {
  local testname=$2
  "$tmp/$1.test" -test.v -test.run "^$testname$" -test.timeout 15s >"$tmp/out" 2>&1 || {
    echo "FAIL: $testname"
    exit 1
  }
  python3 -I - "$testname" "$tmp/out" <<'PY'
from pathlib import Path
import sys
name = sys.argv[1]
lines = Path(sys.argv[2]).read_text().splitlines()
events = [s for s in lines if s.startswith("=== RUN") or s.lstrip().startswith("--- ")]
if (len(events) != 2 or events[0] != "=== RUN   " + name or
        not events[1].startswith("--- PASS: " + name + " (") or lines[-1] != "PASS"):
    sys.exit("FAIL: missing, skipped or unexpected test " + name)
print("PASS", name)
PY
}
check collector TestLinuxInventoryIsolated
check agent TestNativeGRELinuxInventoryIsolatedMTLS
# All writes below are namespace-local. No packets leave this isolated veth pair.
[[ $(readlink /proc/self/ns/net) == "$net" && $net != "$parent_net" ]]
ip link add invPath type veth peer name invPeer || { echo "BLOCKED: veth unavailable"; exit 77; }
ip link set invPeer up
ip link set invPath up
ip addr add 10.78.0.11/24 dev invPath
ip link add invStrict type dummy
ip link set invStrict up
ip route add 10.78.0.21/32 dev invPath src 10.78.0.11 mtu 1440
printf '1\n' >/proc/sys/net/ipv4/ip_forward
for item in all default invPath; do
  printf '0\n' >"/proc/sys/net/ipv4/conf/$item/rp_filter"
done
printf '1\n' >/proc/sys/net/ipv4/conf/invStrict/rp_filter
check collector TestLinuxKernelPathIsolated
ip rule add priority 1004 ipproto 47 to 10.78.0.22/32 prohibit
ip -4 route get 10.78.0.22 from 10.78.0.11 ipproto tcp >/dev/null
check collector TestLinuxKernelPathProhibitedIsolated
ip rule del priority 1004
ip -4 route get fibmatch 10.78.0.23 from 10.78.0.11 oif invPath >/dev/null
ip rule add priority 1005 oif invPath to 10.78.0.23/32 prohibit
if ip -4 route get fibmatch 10.78.0.23 from 10.78.0.11 oif invPath >/dev/null 2>&1; then
  echo "FAIL: bound route was not prohibited"
  exit 1
fi
ip -4 route get 10.78.0.23 from 10.78.0.11 >/dev/null
printf '1\n' >/proc/sys/net/ipv4/conf/default/rp_filter
printf '0\n' >/proc/sys/net/ipv4/conf/invPeer/forwarding
check collector TestLinuxKernelBoundPathIsolated
SH
