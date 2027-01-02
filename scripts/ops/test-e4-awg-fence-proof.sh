#!/usr/bin/env bash
# Only verify the driver's failure paths on a private dummy interface.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../../apps/node"
[[ $EUID != 0 ]] || exit 77
for command in go unshare readlink mktemp /usr/sbin/ip /usr/sbin/nft; do
  command -v "$command" >/dev/null || exit 77
done
nft_bin=/usr/sbin/nft
[[ -f "$nft_bin" && -x "$nft_bin" && ! -L "$nft_bin" && $(stat -c %u "$nft_bin") == 0 ]] || exit 77
mode=$(stat -c %a "$nft_bin")
(( (8#$mode & 022) == 0 )) || exit 77
nft_digest=$(sha256sum -- "$nft_bin")
export ICESLAB_AWG_FENCE_NFT_SHA256=${nft_digest%% *}
unshare -Urnm true || exit 77
work=$(mktemp -d /tmp/iceslab-awg-nft.XXXXXXXX)
trap 'rm -f -- "$work/kernel.test" "$work/report"; rmdir -- "$work"' EXIT
GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off go test -buildvcs=false -mod=readonly -c -o "$work/kernel.test" ./internal/core/amneziawg
parent_net=$(readlink /proc/self/ns/net)
parent_user=$(readlink /proc/self/ns/user)
parent_mnt=$(readlink /proc/self/ns/mnt)
export parent_net parent_user parent_mnt
for test_name in TestNFTDeviceFenceLaunchIdentity TestNFTDeviceFenceKernel TestNFTManagedDeviceLaunch TestNFTManagedDeviceReplaced TestNFTManagedDeviceRetired TestNFTManagedDeviceLostACK TestNFTManagedDeviceDownRace TestNFTDualManagedDeviceLaunch TestNFTDualManagedDeviceShutdown TestNFTDualManagedDevicePending TestNFTDualManagedDeviceOverlap TestNFTDualManagedDeviceHookFailure; do
result=0
unshare -Urnm bash -euo pipefail -s -- "$work/kernel.test" "$test_name" >"$work/report" 2>&1 <<'PROBE' || result=$?
for kind in user net mnt; do
  key=parent_$kind
  [[ -n "${!key}" && $(readlink "/proc/self/ns/$kind") != "${!key}" ]]
done
[[ $EUID == 0 && $(/usr/sbin/ip -o link show | cut -d: -f2) == ' lo' ]]
[[ -z $(/usr/sbin/ip -4 route show default) && -z $(/usr/sbin/ip -6 route show default) ]]
/usr/sbin/ip link set lo up
cd internal/core/amneziawg
export ICESLAB_AWG_FENCE_PROOF=1
exec "$1" -test.v -test.run "^$2$" -test.timeout 30s
PROBE
if [[ $result != 0 || $(grep -c "^=== RUN   ${test_name}$" "$work/report") != 1 ||
      $(grep -c "^--- PASS: ${test_name} (" "$work/report") != 1 ||
      $(grep -Ec '^[[:space:]]*(===|---)' "$work/report") != 2 || $(tail -n1 "$work/report") != PASS ]]; then
  grep -oE 'device_(nft_kernel|launch|dual_launch)_linux_test.go:[0-9]+' "$work/report" || true
  grep -oE 'delayed-stage=(timer-(pending|expired|commit|window|readback)|renew-(listen|socket|mark|elapsed|hook|write-deadline|send|commit)|unclassified) elapsed-ms=[0-9]+ expired-ms=-?[0-9]+ neighbor-ms=-?[0-9]+$' "$work/report" || true
  echo "FAIL isolated AWG kernel proof"
  exit 1
fi
done
echo 'PASS NFTDeviceFenceKernel: dual link isolation, managed fresh and stored startup, protected teardown, late withdrawal and restart replay, lost ACK, link swap during teardown, startup UDP drop and grant counters, launch identity, expired renewal refused in kernel, neighbor live, changed proof rejected, independent deny, link ownership loss'
