#!/usr/bin/env bash
# T14Z.2: disposable AWG fence topology.  All interfaces, routes and
# forwarding state live inside the private namespaces created below.
set -euo pipefail
umask 077

fail() { printf 'T14Z.2 FAIL stage=%s\n' "$1" >&2; exit 1; }
blocked() { printf 'T14Z.2 BLOCKED stage=%s\n' "$1" >&2; exit 77; }

[ "$(id -u)" -ne 0 ] || fail must-run-non-root

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd -- "$script_dir/../.." && pwd -P)
ip_bin=/usr/sbin/ip
nft_bin=/usr/sbin/nft
for command_name in go unshare nsenter mount readlink mktemp stat sha256sum python3; do
  command -v "$command_name" >/dev/null 2>&1 || blocked "missing-$command_name"
done
[ -x "$ip_bin" ] || blocked missing-ip
[ -f "$nft_bin" ] && [ ! -L "$nft_bin" ] && [ -x "$nft_bin" ] || blocked missing-nft
[ -f "$root/scripts/ops/test-e4-awg-fence.py" ] || fail missing-python-runner

# The fence runner may use nft, but the binaries must be trusted before any
# namespace is created.  Do not accept a group- or world-writable executable.
[ -f "$ip_bin" ] || blocked ip-not-regular
ip_real=$(readlink -f -- "$ip_bin") || blocked ip-realpath
case "$ip_real" in
  /usr/*|/bin/*) ;;
  *) fail ip-not-system-target ;;
esac
[ -f "$ip_real" ] && [ -x "$ip_real" ] || blocked ip-target-missing
[ "$(stat -c '%u' "$ip_real")" = 0 ] || fail ip-not-root-owned
ip_mode=$(stat -c '%a' "$ip_real")
(( (8#$ip_mode & 022) == 0 )) || fail ip-group-or-world-writable
[ "$(stat -c '%u' "$nft_bin")" = 0 ] || fail nft-not-root-owned
nft_mode=$(stat -c '%a' "$nft_bin")
(( (8#$nft_mode & 022) == 0 )) || fail nft-group-or-world-writable
nft_digest=$(sha256sum -- "$nft_bin")
export ICESLAB_AWG_FENCE_NFT_SHA256=${nft_digest%% *}

inherited_pg=0
for key in ${!PG@}; do inherited_pg=1; done
inherited_product_access=0
if [[ -n "${ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL+x}" ]]; then inherited_product_access=1; fi

driver_mode=0
scheduler_mode=0
case "${1-}" in
  '') ;;
  --driver) driver_mode=1 ;;
  --scheduler) scheduler_mode=1 ;;
  *) fail usage ;;
esac
(( $# <= 1 )) || fail usage
if (( scheduler_mode )); then
  (( inherited_pg == 0 )) || fail scheduler-pg-environment
  (( inherited_product_access == 0 )) || fail scheduler-product-access-environment
  scheduler_bridge=${ICESLAB_E4_AWG_BRIDGE_DIR-}
  [ -n "$scheduler_bridge" ] || fail scheduler-bridge-missing
  [[ "$scheduler_bridge" =~ ^/tmp/iceslab-awg-scheduler\.[A-Za-z0-9]{8}/bridge$ ]] || fail scheduler-bridge-path
  scheduler_root=${scheduler_bridge%/bridge}
  [ -d "$scheduler_root" ] && [ ! -L "$scheduler_root" ] || fail scheduler-root-missing
  [ -d "$scheduler_bridge" ] && [ ! -L "$scheduler_bridge" ] || fail scheduler-bridge-missing
  [ "$(readlink -f -- "$scheduler_root")" = "$scheduler_root" ] || fail scheduler-root-symlink
  [ "$(readlink -f -- "$scheduler_bridge")" = "$scheduler_bridge" ] || fail scheduler-bridge-symlink
  [ "$(stat -c '%u' "$scheduler_bridge")" = "$(id -u)" ] || fail scheduler-bridge-owner
  [ "$(stat -c '%a' "$scheduler_bridge")" = 700 ] || fail scheduler-bridge-mode
  export ICESLAB_E4_AWG_BRIDGE_DIR="$scheduler_bridge"
else
  unset ICESLAB_E4_AWG_BRIDGE_DIR ICESLAB_E4_AWG_GENERATION
fi

parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
parent_mnt=$(readlink /proc/self/ns/mnt)
export parent_user parent_net parent_mnt ICESLAB_AWG_FENCE_LAB=1
unset ICESLAB_AWG_FENCE_DRIVER ICESLAB_AWG_FENCE_SHA256
unshare -Urn true >/dev/null 2>&1 || blocked user-net-unshare-unavailable

tmp_root=$(mktemp -d "/tmp/iceslab-e4-awg-fence.XXXXXX")
if (( driver_mode || scheduler_mode )); then
  fence_test="$tmp_root/server.test"
else
  fence_test="$tmp_root/fence.test"
fi
outer_pid=
cleanup() {
  local status=$? cleanup_status=0
  trap - EXIT INT TERM
  if [ -n "$outer_pid" ]; then
    kill -TERM "$outer_pid" 2>/dev/null || true
    wait "$outer_pid" 2>/dev/null || true
  fi
  if [ -e "$fence_test" ] || [ -L "$fence_test" ]; then
    rm -f -- "$fence_test" || cleanup_status=1
  fi
  [ ! -e "$fence_test" ] && [ ! -L "$fence_test" ] || cleanup_status=1
  rmdir -- "$tmp_root" 2>/dev/null || cleanup_status=1
  if (( status == 0 && cleanup_status != 0 )); then status=1; fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Compile only.  The resulting test binary is consumed by the Python runner
# after the topology is ready; no Go test is executed by this shell stage.
test_package=./internal/core/amneziawg
if (( driver_mode || scheduler_mode )); then test_package=./internal/server; fi
(
  cd -- "$root/apps/node"
  GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
    go test -buildvcs=false -mod=readonly -c -o "$fence_test" "$test_package"
) || fail go-compile
chmod 0700 -- "$fence_test" || fail chmod-compiled-test
[ -f "$fence_test" ] && [ ! -L "$fence_test" ] && [ -x "$fence_test" ] || fail missing-compiled-test
[ "$(stat -c '%u' "$fence_test")" = "$(id -u)" ] || fail compiled-test-owner
[ "$(stat -c '%a' "$fence_test")" = 700 ] || fail compiled-test-mode
if (( driver_mode || scheduler_mode )); then
  ICESLAB_AWG_FENCE_SHA256=$(sha256sum -- "$fence_test")
  ICESLAB_AWG_FENCE_SHA256=${ICESLAB_AWG_FENCE_SHA256%% *}
  if (( driver_mode )); then export ICESLAB_AWG_FENCE_DRIVER=1; fi
  export ICESLAB_AWG_FENCE_SHA256
fi

# Each first installation needs its own network namespace and fresh sockets.
run_case() {
local mode=$1
# A failed paired run can interrupt the Go test before its cleanup callbacks.
# Xray starts its own process groups. Give this run a private PID namespace
# so that no descendant can survive the namespace init process.
local -a pid_args=()
if [[ $mode == scheduler && ${ICESLAB_E4_AWG_PAIRED:-0} == 1 ]]; then
  pid_args=(--pid --fork --kill-child=KILL --mount-proc)
fi
unshare -Urnm "${pid_args[@]}" /bin/bash -euo pipefail -s -- \
  "$parent_user" "$parent_net" "$parent_mnt" "$root" \
  "$fence_test" "$ip_bin" "$mode" <<'INNER' &
parent_user=$1
parent_net=$2
parent_mnt=$3
root=$4
fence_test=$5
ip_bin=$6
mode=$7

fail_inner() { printf 'T14Z.2 FAIL stage=%s\n' "$1" >&2; exit 1; }
blocked_inner() { printf 'T14Z.2 BLOCKED stage=%s\n' "$1" >&2; exit 77; }

if [[ $mode == scheduler && ${ICESLAB_E4_AWG_PAIRED:-0} == 1 ]]; then
  [[ $$ == 1 && $(readlink /proc/self/ns/pid) == "$(readlink /proc/1/ns/pid)" ]] || fail_inner paired-pid-namespace
fi
[ "$(readlink /proc/self/ns/user)" != "$parent_user" ] || fail_inner user-namespace-not-distinct
[ "$(readlink /proc/self/ns/net)" != "$parent_net" ] || fail_inner network-namespace-not-distinct
[ "$(readlink /proc/self/ns/mnt)" != "$parent_mnt" ] || fail_inner mount-namespace-not-distinct
[ "$(id -u)" -eq 0 ] || fail_inner user-map

router_links=0
while IFS= read -r link; do
  link=${link#*: }
  link=${link%%:*}
  link=${link%%@*}
  [ "$link" = lo ] || fail_inner router-has-unexpected-interface
  router_links=$((router_links + 1))
done < <("$ip_bin" -o link show)
[ "$router_links" -eq 1 ] || fail_inner router-interface-not-clean
[ -z "$("$ip_bin" -4 route show default)" ] || fail_inner router-ipv4-default-before-topology
[ -z "$("$ip_bin" -6 route show default)" ] || fail_inner router-ipv6-default-before-topology
mount --make-rprivate / || blocked_inner private-mounts

router_net=$(readlink /proc/self/ns/net)
pids=()
cleanup_inner() {
  local status=$? cleanup_status=0
  trap - EXIT INT TERM
  for pid in "${pids[@]}"; do
    [ -n "$pid" ] && kill -TERM "$pid" 2>/dev/null || true
  done
  for pid in "${pids[@]}"; do
    [ -n "$pid" ] && wait "$pid" 2>/dev/null || true
    if [ -n "$pid" ] && [ -e "/proc/$pid" ]; then cleanup_status=1; fi
  done
  for iface in awg0 awg3 out0 out1 out2 obs0; do
    if "$ip_bin" link show "$iface" >/dev/null 2>&1; then
      "$ip_bin" link del "$iface" 2>/dev/null || cleanup_status=1
    fi
    if "$ip_bin" link show "$iface" >/dev/null 2>&1; then cleanup_status=1; fi
  done
  if (( status == 0 && cleanup_status != 0 )); then status=1; fi
  exit "$status"
}
trap cleanup_inner EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# These are disposable child namespaces holding only the requested veth end
# and loopback.  They have no relationship to the host network namespace.
count=2
if [[ $mode == scheduler && ${ICESLAB_E4_AWG_TUNNEL-} == 1 && ${ICESLAB_E4_AWG_DUAL_TUNNEL-} == 1 ]]; then
  count=4
elif [[ $mode == scheduler && ${ICESLAB_E4_AWG_TUNNEL-} == 1 && ${ICESLAB_E4_AWG_AB-} == 1 ]]; then
  count=4
fi
for ((i=0;i<count;i++)); do
  unshare -n /bin/sleep 300 & pids+=("$!")
done
peer_pid=${pids[0]}
exit_pid=${pids[1]}
for pid in "${pids[@]}"; do
  child_net=
  for _ in {1..100}; do
    if [ -e "/proc/$pid/ns/net" ]; then
      candidate_net=$(readlink "/proc/$pid/ns/net") || blocked_inner child-namespace-read
      if [ "$candidate_net" != "$router_net" ] && [ "$candidate_net" != "$parent_net" ]; then
        child_net=$candidate_net
        break
      fi
    fi
    sleep 0.02
  done
  [ -n "$child_net" ] || blocked_inner child-namespace-not-distinct
done
peer_net=$(readlink "/proc/$peer_pid/ns/net")
exit_net=$(readlink "/proc/$exit_pid/ns/net")
[ "$peer_net" != "$exit_net" ] || fail_inner child-namespaces-not-independent

"$ip_bin" link set lo up
if [[ $mode == scheduler && ${ICESLAB_E4_AWG_TUNNEL-} == 1 ]]; then
  [[ $(readlink -f /var/run) == /run ]] || blocked_inner run-directory
  mount -t tmpfs -o size=4m,nosuid,nodev,noexec,mode=0700 tmpfs /run || blocked_inner private-run
  export ICESLAB_AWG_FENCE_LAB=1
  python3 -I "$root/scripts/ops/test-e4-awg-tunnel.py" "$fence_test" "${pids[@]}"
  exit $?
fi
"$ip_bin" link add awg0 type veth peer name peer0 || blocked_inner awg-veth
"$ip_bin" link set peer0 netns "$peer_pid" || blocked_inner peer-veth-move
"$ip_bin" link add out0 type veth peer name exit0 || blocked_inner exit-veth
"$ip_bin" link set exit0 netns "$exit_pid" || blocked_inner exit-veth-move
"$ip_bin" link set awg0 up
"$ip_bin" link set out0 up
"$ip_bin" addr add 10.77.0.1/24 dev awg0
"$ip_bin" addr add 192.0.2.1/24 dev out0

ns_ip() { nsenter -t "$1" -n -- "$ip_bin" "${@:2}"; }
ns_ip "$peer_pid" link set lo up
ns_ip "$peer_pid" link set peer0 up
ns_ip "$peer_pid" addr add 10.77.0.11/24 dev peer0
ns_ip "$peer_pid" addr add 10.77.0.12/24 dev peer0
ns_ip "$peer_pid" addr add 10.77.0.13/24 dev peer0
ns_ip "$peer_pid" route add 192.0.2.0/24 via 10.77.0.1 dev peer0
ns_ip "$exit_pid" link set lo up
ns_ip "$exit_pid" link set exit0 up
ns_ip "$exit_pid" addr add 192.0.2.2/24 dev exit0
ns_ip "$exit_pid" route add 10.77.0.0/24 via 192.0.2.1 dev exit0

# Forwarding is enabled only in this router namespace.
printf 1 > /proc/sys/net/ipv4/ip_forward || blocked_inner ipv4-forwarding

no_default_route() {
  local pid=$1
  [ -z "$(nsenter -t "$pid" -n -- "$ip_bin" -4 route show default)" ] || fail_inner child-ipv4-default-route
  [ -z "$(nsenter -t "$pid" -n -- "$ip_bin" -6 route show default)" ] || fail_inner child-ipv6-default-route
}
no_default_route "$$"
no_default_route "$peer_pid"
no_default_route "$exit_pid"

export ICESLAB_AWG_FENCE_LAB=1
set +e
python3 -I "$root/scripts/ops/test-e4-awg-fence.py" \
  "$fence_test" "$peer_pid" "$exit_pid" "$mode"
status=$?
set -e
exit "$status"
INNER
outer_pid=$!
status=0
wait "$outer_pid" || status=$?
outer_pid=
return "$status"
}
if (( scheduler_mode )); then
  run_case scheduler
elif (( driver_mode )); then
  run_case driver
else
  run_case on-time
  run_case delayed
fi
