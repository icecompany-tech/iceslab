#!/usr/bin/env bash
# Use assigned addresses, never IP_FREEBIND. No listener or packet forwarding.
set -euo pipefail
umask 077
[[ $# == 0 ]] || exit 2
[[ $EUID != 0 ]] || exit 77
unshare -Urn true || exit 77
cd "$(dirname "$0")/../../apps/node"
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
work=$(mktemp -d /tmp/iceslab-claim.XXXXXXXX)
trap 'rm -f -- "$work/claim.test" "$work/result"; rmdir -- "$work"' EXIT
go test -buildvcs=false -mod=readonly -c -o "$work/claim.test" ./internal/awgports
export ICESLAB_AWGPORTS_PARENT_NET ICESLAB_AWGPORTS_PARENT_USER
ICESLAB_AWGPORTS_PARENT_NET=$(stat -Lc %i /proc/self/ns/net)
ICESLAB_AWGPORTS_PARENT_USER=$(stat -Lc %i /proc/self/ns/user)
if ! unshare -Urn -- bash -euo pipefail -s -- "$work/claim.test" >"$work/result" 2>&1 <<'NS'
[[ $EUID == 0 && $(stat -Lc %i /proc/self/ns/net) != "$ICESLAB_AWGPORTS_PARENT_NET" &&
   $(stat -Lc %i /proc/self/ns/user) != "$ICESLAB_AWGPORTS_PARENT_USER" ]]
[[ $(ip -o link show | wc -l) == 1 && -z $(ip route show default) && -z $(ip -6 route show default) ]]
ip link set lo up
ip addr add 192.0.2.10/32 dev lo
ip addr add 192.0.2.11/32 dev lo
export ICESLAB_AWGPORTS_CLAIM_SMOKE=1
exec "$1" -test.v -test.run '^TestAWGPortClaimIsolated$' -test.count=1 -test.timeout=15s
NS
then
  grep -Eo '[[:alnum:]_]+\.go:[0-9]+' "$work/result" | head -8 >&2 || true
  exit 1
fi
[[ $(grep -Fxc -- '=== RUN   TestAWGPortClaimIsolated' "$work/result") == 1 &&
   $(grep -Ec '^--- PASS: TestAWGPortClaimIsolated \([0-9.]+s\)$' "$work/result") == 1 &&
   $(wc -l <"$work/result") == 3 && $(tail -1 "$work/result") == PASS ]]
echo 'PASS T15 exclusive port claims, TCP and UDP, rollback, cancellation and expiry'
