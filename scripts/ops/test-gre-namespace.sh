#!/bin/sh
set -eu

# GRE R1 smoke. The caller must provide a disposable Linux runner. The only
# host-side change permitted by the workflow is loading ip_gre on that runner;
# all links, routes, mounts and namespaces below are disposable and isolated.

blocked() {
  printf '%s\n' "$1" >&2
  exit 77
}

failed() {
  printf '%s\n' "$1" >&2
  exit 1
}

test "${GITHUB_ACTIONS:-}" = true && test "${CI:-}" = true &&
  test "${RUNNER_OS:-}" = Linux ||
  blocked 'BLOCKED: GRE smoke is allowed only on a hosted Linux GitHub runner'

command -v unshare >/dev/null 2>&1 || blocked 'BLOCKED: unshare is unavailable'
command -v ip >/dev/null 2>&1 || blocked 'BLOCKED: ip is unavailable'
command -v ping >/dev/null 2>&1 || blocked 'BLOCKED: ping is unavailable'
command -v mount >/dev/null 2>&1 || blocked 'BLOCKED: mount is unavailable'
command -v iptables >/dev/null 2>&1 || blocked 'BLOCKED: iptables is unavailable'
test -d /sys/module/ip_gre || blocked 'BLOCKED: ip_gre is not loaded'
test -n "${SINGBOX_BIN:-}" || blocked 'BLOCKED: SINGBOX_BIN is required'
case "$SINGBOX_BIN" in
  /*) ;;
  *) blocked 'BLOCKED: SINGBOX_BIN must be absolute' ;;
esac
test -f "$SINGBOX_BIN" && test -x "$SINGBOX_BIN" && test ! -L "$SINGBOX_BIN" ||
  blocked 'BLOCKED: SINGBOX_BIN must be a regular executable, not a symlink'

parent_netns=$(readlink /proc/self/ns/net)
test -n "$parent_netns" || blocked 'BLOCKED: parent network namespace is unreadable'

GRE_PARENT_NETNS="$parent_netns" unshare --user --map-root-user --mount --net sh -eu <<'INNER'
set -eu

blocked() {
  printf '%s\n' "$1" >&2
  exit 77
}

failed() {
  printf '%s\n' "$1" >&2
  exit 1
}

child_netns=$(readlink /proc/self/ns/net)
test -n "$child_netns" && test "$child_netns" != "$GRE_PARENT_NETNS" ||
  blocked 'BLOCKED: child network namespace is not distinct'
mount --make-rprivate / 2>/dev/null || blocked 'BLOCKED: mount namespace is not private'
test -d /run && test -e /var/run || blocked 'BLOCKED: runtime directories are unavailable'
mount -t tmpfs -o mode=0755,nosuid,nodev,noexec tmpfs /run ||
  blocked 'BLOCKED: private /run tmpfs could not be mounted'
mkdir -p /run/netns
run_real=$(readlink -f /run) || blocked 'BLOCKED: cannot resolve /run'
var_run_real=$(readlink -f /var/run) || blocked 'BLOCKED: cannot resolve /var/run'
test -n "$run_real" && test "$var_run_real" = "$run_real" ||
  blocked 'BLOCKED: /var/run does not resolve to the private /run'
mkdir -p /var/run/netns
export IP_NETNS_DIR=/run/netns
ip link set lo up

NS_A='gre-r1-a'
NS_B='gre-r1-b'
UNDER_A='gre1a'
UNDER_B='gre1b'
GRE_NAME='gre1'
INNER_MTU=1476
NS_A_CREATED=0
NS_B_CREATED=0

existing_netns=$(ip netns list) || blocked 'BLOCKED: cannot inspect existing netns names'
case "${existing_netns}\n" in
  *"$NS_A"*|*"$NS_B"*)
  blocked 'BLOCKED: fixed GRE smoke netns name already exists'
  ;;
esac
if ip link show "$UNDER_A" >/dev/null 2>&1 || ip link show "$UNDER_B" >/dev/null 2>&1; then
  blocked 'BLOCKED: fixed GRE smoke veth name already exists'
fi

cleanup() {
  cleanup_rc=0
  if [ "$NS_B_CREATED" -eq 1 ]; then
    if ip netns del "$NS_B"; then NS_B_CREATED=0; else cleanup_rc=1; fi
  fi
  if [ "$NS_A_CREATED" -eq 1 ]; then
    if ip netns del "$NS_A"; then NS_A_CREATED=0; else cleanup_rc=1; fi
  fi
  return "$cleanup_rc"
}

on_exit() {
  status=$?
  trap - EXIT INT TERM
  cleanup_rc=0
  if cleanup; then :; else cleanup_rc=$?; fi
  if [ "$cleanup_rc" -ne 0 ]; then
    printf '%s\n' 'FAIL: cleanup failed' >&2
    status=1
  fi
  exit "$status"
}

on_signal() {
  signal=$1
  trap - EXIT INT TERM
  cleanup_rc=0
  if cleanup; then :; else cleanup_rc=$?; fi
  if [ "$cleanup_rc" -ne 0 ]; then
    printf '%s\n' 'FAIL: cleanup failed after signal' >&2
  fi
  if [ "$signal" = INT ]; then exit 130; fi
  exit 143
}

trap on_exit EXIT
trap 'on_signal INT' INT
trap 'on_signal TERM' TERM

ip netns add "$NS_A"
NS_A_CREATED=1
ip netns add "$NS_B"
NS_B_CREATED=1
ip link add "$UNDER_A" type veth peer name "$UNDER_B"
ip link set "$UNDER_A" netns "$NS_A"
ip link set "$UNDER_B" netns "$NS_B"

ip netns exec "$NS_A" ip addr add 192.0.2.1/30 dev "$UNDER_A"
ip netns exec "$NS_B" ip addr add 192.0.2.2/30 dev "$UNDER_B"
ip netns exec "$NS_A" ip link set lo up
ip netns exec "$NS_B" ip link set lo up
ip netns exec "$NS_A" ip link set "$UNDER_A" up
ip netns exec "$NS_B" ip link set "$UNDER_B" up

ip netns exec "$NS_A" ip tunnel add "$GRE_NAME" mode gre local 192.0.2.1 remote 192.0.2.2 ttl 64
ip netns exec "$NS_B" ip tunnel add "$GRE_NAME" mode gre local 192.0.2.2 remote 192.0.2.1 ttl 64
ip netns exec "$NS_A" ip link set "$GRE_NAME" mtu "$INNER_MTU"
ip netns exec "$NS_B" ip link set "$GRE_NAME" mtu "$INNER_MTU"
ip netns exec "$NS_A" ip addr add 198.18.0.1/30 dev "$GRE_NAME"
ip netns exec "$NS_B" ip addr add 198.18.0.2/30 dev "$GRE_NAME"
ip netns exec "$NS_A" ip link set "$GRE_NAME" up
ip netns exec "$NS_B" ip link set "$GRE_NAME" up

route_a=$(ip netns exec "$NS_A" ip route get 198.18.0.2)
route_b=$(ip netns exec "$NS_B" ip route get 198.18.0.1)
case "$route_a" in *"dev $GRE_NAME"*) ;; *) failed 'FAIL: A route does not use GRE' ;; esac
case "$route_b" in *"dev $GRE_NAME"*) ;; *) failed 'FAIL: B route does not use GRE' ;; esac

mtu_a=$(ip netns exec "$NS_A" ip -o link show dev "$GRE_NAME")
mtu_b=$(ip netns exec "$NS_B" ip -o link show dev "$GRE_NAME")
case "$mtu_a" in *"mtu $INNER_MTU"*) ;; *) failed 'FAIL: A GRE MTU mismatch' ;; esac
case "$mtu_b" in *"mtu $INNER_MTU"*) ;; *) failed 'FAIL: B GRE MTU mismatch' ;; esac

ping_status() {
  namespace=$1
  destination=$2
  payload=$3
  ip netns exec "$namespace" true >/dev/null 2>&1 ||
    failed 'FAIL: namespace exec unavailable before ping'
  if ip netns exec "$namespace" ping -n -c 1 -W 1 -M do -s "$payload" "$destination" >/dev/null 2>&1; then
    return 0
  else
    ping_rc=$?
  fi
  case "$ping_rc" in
    1) return 1 ;;
    *) failed "FAIL: ping execution error ($ping_rc)" ;;
  esac
}

expect_ping_fail() {
  if ping_status "$1" "$2" "$3"; then
    failed 'FAIL: expected ping failure passed'
  fi
}

# 1500 path MTU - 24 byte IPv4/GRE overhead = 1476 inner packet;
# IPv4+ICMP consumes 28 bytes, so 1448 is the exact payload boundary.
ping_status "$NS_A" 198.18.0.2 1448 || failed 'FAIL: A boundary ping failed'
ping_status "$NS_B" 198.18.0.1 1448 || failed 'FAIL: B boundary ping failed'
expect_ping_fail "$NS_A" 198.18.0.2 1449
expect_ping_fail "$NS_B" 198.18.0.1 1449

under_a_state=$(ip netns exec "$NS_A" ip -o link show dev "$UNDER_A")
under_b_state=$(ip netns exec "$NS_B" ip -o link show dev "$UNDER_B")
case "$under_a_state" in *"UP"*) ;; *) failed 'FAIL: A underlay left UP check failed' ;; esac
case "$under_b_state" in *"UP"*) ;; *) failed 'FAIL: B underlay left UP check failed' ;; esac
ip netns exec "$NS_A" iptables -w -I INPUT -p 47 -j DROP
ip netns exec "$NS_B" iptables -w -I INPUT -p 47 -j DROP
gre_a_state=$(ip netns exec "$NS_A" ip -o link show dev "$GRE_NAME")
gre_b_state=$(ip netns exec "$NS_B" ip -o link show dev "$GRE_NAME")
case "$gre_a_state" in *"UP"*) ;; *) failed 'FAIL: A GRE tunnel left UP check failed' ;; esac
case "$gre_b_state" in *"UP"*) ;; *) failed 'FAIL: B GRE tunnel left UP check failed' ;; esac
expect_ping_fail "$NS_A" 198.18.0.2 32
expect_ping_fail "$NS_B" 198.18.0.1 32
ip netns exec "$NS_A" iptables -w -D INPUT -p 47 -j DROP
ip netns exec "$NS_B" iptables -w -D INPUT -p 47 -j DROP
ping_status "$NS_A" 198.18.0.2 32 || failed 'FAIL: A recovery ping failed'
ping_status "$NS_B" 198.18.0.1 32 || failed 'FAIL: B recovery ping failed'

export NS_A NS_B SINGBOX_BIN GRE_SINGBOX_LOG_DIR
bash scripts/ops/test-gre-multiprotocol.sh "$NS_A" "$NS_B"

ip netns del "$NS_B"
NS_B_CREATED=0
ip netns del "$NS_A"
NS_A_CREATED=0
netns_list=$(ip netns list) || failed 'FAIL: ip netns list failed during cleanup verification'
case "${netns_list}\n" in
  *"$NS_A"*|*"$NS_B"*) failed 'FAIL: GRE smoke namespace remains after cleanup' ;;
esac
trap - EXIT INT TERM
printf '%s\n' 'PASS two netns GRE bidirectional/MTU/break/recovery/cleanup'
INNER
