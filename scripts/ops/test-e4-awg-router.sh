#!/bin/bash
set -euo pipefail
umask 077
[[ $EUID != 0 ]] || exit 77
[[ $# == 1 ]] || exit 2
pkg=$1
cd "$(dirname "$0")/../.."
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOENV=off
[[ -f $pkg && ! -L $pkg && $(sha256sum <"$pkg") == "e23dc9bbc1952574f66d52351391cafffb9169c5ee47ccedb3e5d8952d0423fa  -" ]]
for cmd in /usr/sbin/nft /usr/sbin/ip; do
  tool=$(readlink -f "$cmd")
  [[ -x $tool && -f $tool && $(stat -c %u "$tool") == 0 ]] && (( (8#$(stat -c %a "$tool") & 022) == 0 )) || exit 77
done
root=$(mktemp -d /tmp/iceslab-router-XXXXXXXX)
cleanup() {
  rm -f -- "$root/miniupnpd" "$root/router.test"
  rmdir "$root"
}
trap cleanup EXIT
dpkg-deb --fsys-tarfile "$pkg" | tar -xOf - ./usr/sbin/miniupnpd >"$root/miniupnpd"
[[ $(sha256sum <"$root/miniupnpd") == "fafda40eb41b290d7934ce7249a2f42606f896247e340a913d15e9d7902202f2  -" ]]
chmod 700 "$root/miniupnpd"
go test -mod=readonly -buildvcs=false -c -o "$root/router.test" ./apps/panel/awgowner
for mode in withdraw expiry; do
env -i mode="$mode" PATH=/usr/sbin:/usr/bin:/sbin:/bin TZ=UTC LC_ALL=C root="$root" probe="$PWD/scripts/ops/test-e4-awg-router.py" parent_net="$(readlink /proc/self/ns/net)" parent_mnt="$(readlink /proc/self/ns/mnt)" parent_user="$(readlink /proc/self/ns/user)" unshare -Urnmpf --mount-proc --kill-child=KILL bash -euo pipefail <<'ROUTER'
[[ $(readlink /proc/self/ns/net) != "$parent_net" && $(readlink /proc/self/ns/mnt) != "$parent_mnt" && $(readlink /proc/self/ns/user) != "$parent_user" && $(ip -o link show | wc -l) == 1 && -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
mount --make-rprivate /
mount -t tmpfs -o mode=0700,nosuid,nodev,noexec tmpfs /run
cd /run
ip link set lo up
exec python3 -I "$probe"
ROUTER
done
