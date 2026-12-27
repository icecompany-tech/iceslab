#!/usr/bin/env bash
# Run each Linux backend test in its own disposable user and network
# namespace. The runner never loads modules or changes host routes.
set -euo pipefail
umask 077

blocked() {
  printf 'BLOCKED T11 node kernel test (%s)\n' "$1" >&2
  exit 77
}
[[ $(id -u) != 0 ]] || blocked unprivileged-launch-required
for tool in go ip nft ping unshare readlink mktemp grep; do
  command -v "$tool" >/dev/null || blocked "$tool"
done
[[ -d /sys/module/ip_gre ]] || blocked ip_gre-not-loaded
unshare -Urn true || blocked namespaces-unavailable

[[ ! -L /usr/sbin/nft && -x /usr/sbin/nft && -f /usr/sbin/nft && $(stat -c %u /usr/sbin/nft) == 0 ]] || blocked "untrusted nft"
(( (8#$(stat -c %a /usr/sbin/nft) & 0022) == 0 )) || blocked "writable nft"
root=$(cd "$(dirname "$0")/../.." && pwd)
work=$(mktemp -d /tmp/iceslab-gre-node.XXXXXXXX)
cleanup() {
  rm -f -- "$work/kernel.test" "$work/result"
  rmdir -- "$work"
}
trap cleanup EXIT

cd "$root/apps/node"
GOWORK=off go test -mod=readonly -buildvcs=false -c -o "$work/kernel.test" ./internal/nativegre
unset ICESLAB_GRE_PAIR_ROLE ICESLAB_GRE_PAIR_START
export ICESLAB_GRE_LINK_LIVE=1 ICESLAB_GRE_PAIR_LIVE=1
ICESLAB_GRE_LINK_PARENT_UID=$(id -u)
ICESLAB_GRE_LINK_PARENT_USER=$(readlink /proc/self/ns/user)
ICESLAB_GRE_LINK_PARENT_NET=$(readlink /proc/self/ns/net)
export ICESLAB_GRE_LINK_PARENT_UID ICESLAB_GRE_LINK_PARENT_USER ICESLAB_GRE_LINK_PARENT_NET

# Discard the entire disposable namespace after the simulated interruption.
# A fresh namespace must support a normal create with the same planned name.
for test in TestLinuxGRELinkInterruptedNamespace TestLinuxGRELinkOwnedNamespace TestLinuxGREPairNamespace TestLinuxGREPairExpiryNamespace TestLinuxGREPairExitExpiryNamespace; do
  if ! unshare -Urn -- "$work/kernel.test" -test.v -test.timeout=30s \
      -test.run "^$test$" >"$work/result" 2>&1 ||
      grep -Eq -- '--- (FAIL|SKIP):' "$work/result" ||
      [[ $(grep -Fxc -- "=== RUN   $test" "$work/result") != 1 ]] ||
      [[ $(grep -Fc -- "--- PASS: $test (" "$work/result") != 1 ]]; then
    printf 'FAIL %s\n' "$test" >&2
    # Keep diagnostic text limited to known classes and literal reasons
    # from this checkout. Never print the raw kernel or subprocess output.
    grep -Eio '[[:alnum:]_]+\.go:[0-9]+|native GRE (resource conflict|path not confirmed)|invalid native GRE plan|operation not permitted|permission denied|read-only file system|network is unreachable|i/o timeout|bridge carrier timeout|context deadline exceeded|invalid argument|file exists|no such device|operation not supported|unexpected inventory owner|wrong (TCP )?SNAT|packet [A-Z] allowed=(true|false)|wait [A-Z]:' "$work/result" >&2 || true
    grep -Fof <(sed -n 's/.*greConflict("\([^"]\+\)").*/\1/p' internal/nativegre/gre_*_linux.go) "$work/result" >&2 || true
    exit 1
  fi
  printf 'PASS %s\n' "$test"
done
