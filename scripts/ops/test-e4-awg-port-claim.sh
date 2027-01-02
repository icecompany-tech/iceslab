#!/usr/bin/env bash
# Local bind and uplink checks only. No kernel GRE or packet forwarding.
set -euo pipefail
umask 077
[[ $EUID != 0 ]] || exit 77
for tool in unshare ip go readlink mktemp grep; do command -v "$tool" >/dev/null || exit 77; done
unshare -Urn true || exit 77
cd "$(dirname "$0")/../../apps/node"
export GOWORK=off GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOVCS='*:off'
tmp=$(mktemp -d /tmp/iceslab-claim.XXXXXXXX)
trap 'rm -f -- "$tmp/claim.test" "$tmp/result"; rmdir -- "$tmp"' EXIT
go test -mod=readonly -buildvcs=false -c -o "$tmp/claim.test" ./internal/nativegre
parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
export parent_net parent_user tmp
unshare -Urn bash -euo pipefail <<'SH'
[[ -n $parent_net && -n $parent_user && $(readlink /proc/self/ns/net) != "$parent_net" &&
   $(readlink /proc/self/ns/user) != "$parent_user" && $(ip -o link show | cut -d: -f2) == ' lo' ]]
ip link set lo up
ip link add portwan type veth peer name portpeer || exit 77
ip link set portwan up
ip link set portpeer up
ip addr add 198.51.100.9/32 dev portwan
for family in -4 -6; do
  routes=$(ip "$family" route show table all default)
  [[ -z $routes ]]
done
testname=TestAWGPortSocketNamespace
if ! ICESLAB_GRE_PORT_CLAIM=1 "$tmp/claim.test" -test.v -test.run "^$testname$" -test.timeout=15s >"$tmp/result" 2>&1 ||
   grep -Eq -- '--- (FAIL|SKIP):' "$tmp/result" ||
   [[ $(grep -c '^=== RUN' "$tmp/result") != 1 || $(grep -Fxc "=== RUN   $testname" "$tmp/result") != 1 ||
      $(grep -c '^--- PASS:' "$tmp/result") != 1 || $(grep -Fc -- "--- PASS: $testname (" "$tmp/result") != 1 ]] ||
   ! grep -Fxq PASS "$tmp/result"; then
  grep -Eo '[[:alnum:]_]+\.go:[0-9]+|native GRE (resource conflict|path not confirmed)|invalid native GRE plan|operation not permitted|address already in use|permission denied' "$tmp/result" >&2 || true
  exit 1
fi
echo "PASS $testname: isolated TCP/UDP binds and local uplink, simulated GRE"
SH
