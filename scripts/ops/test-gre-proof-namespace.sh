#!/usr/bin/env bash
set -Eeuo pipefail

die() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

blocked() {
  printf 'BLOCKED: %s\n' "$1" >&2
  exit 77
}

: "${SINGBOX_BIN:?SINGBOX_BIN must contain the absolute sing-box path}"

case "$SINGBOX_BIN" in
  /*) ;;
  *) die 'SINGBOX_BIN must be absolute' ;;
esac
[[ -f "$SINGBOX_BIN" && -x "$SINGBOX_BIN" && ! -L "$SINGBOX_BIN" ]] ||
  die 'SINGBOX_BIN must be a regular executable, not a symlink'

if [[ "${CI:-}" != true || "${GITHUB_ACTIONS:-}" != true || "${RUNNER_OS:-}" != Linux ]]; then
  blocked 'the GRE proof requires a disposable hosted Linux runner'
fi

inside=0
if [[ "${1:-}" == --inside ]]; then
  [[ $# -eq 4 ]] || die 'invalid private-runner invocation'
  inside=1
  parent_ns=$2
  parent_mount_ns=$3
  TEST_BIN=$4
else
  [[ $# -eq 1 ]] || die 'usage: test-gre-proof-namespace.sh /absolute/path/to/gre-proof.test'
  TEST_BIN=$1
fi

case "$TEST_BIN" in
  /*) ;;
  *) die 'the test binary must be absolute' ;;
esac
[[ -f "$TEST_BIN" && -x "$TEST_BIN" && ! -L "$TEST_BIN" ]] ||
  die 'the test binary must be a regular executable, not a symlink'

for command_name in bash ip mount mountpoint readlink python3 grep unshare stat; do
  command -v "$command_name" >/dev/null 2>&1 || die "$command_name is unavailable"
done
command -v nft >/dev/null 2>&1 || die 'nft is unavailable'
[[ "$(stat -c '%u' "$SINGBOX_BIN")" == 0 ]] || die 'SINGBOX_BIN must be owned by root on the disposable runner'

parent_ns=${ICESLAB_GRE_PARENT_NS:-${parent_ns:-}}
if [[ ! "$parent_ns" =~ ^net:\[[1-9][0-9]*\]$ ]]; then
  die 'ICESLAB_GRE_PARENT_NS is not a verified network namespace ID'
fi

if [[ "$inside" -eq 0 ]]; then
  parent_ns_now=$(readlink /proc/self/ns/net) || die 'cannot read the runner network namespace'
  parent_mount_ns=$(readlink /proc/self/ns/mnt) || die 'cannot read the runner mount namespace'
  [[ "$parent_ns_now" == "$parent_ns" ]] || die 'the supplied parent network namespace is not this runner'
  [[ "$parent_mount_ns" =~ ^mnt:\[[1-9][0-9]*\]$ ]] || die 'invalid parent mount namespace ID'
else
  current_ns=$(readlink /proc/self/ns/net) || die 'cannot read the private network namespace'
  current_mount_ns=$(readlink /proc/self/ns/mnt) || die 'cannot read the private mount namespace'
  [[ "$current_ns" =~ ^net:\[[1-9][0-9]*\]$ && "$current_mount_ns" =~ ^mnt:\[[1-9][0-9]*\]$ ]] ||
    die 'private namespace IDs are invalid'
  [[ "$current_ns" != "$parent_ns" ]] || die 'unshare did not create a private network namespace'
  [[ "$current_mount_ns" != "$parent_mount_ns" ]] || die 'unshare did not create a private mount namespace'
fi

version=$("$SINGBOX_BIN" version 2>/dev/null) || die 'sing-box version failed'
grep -Fq 'sing-box version 1.13.14' <<<"$version" || die 'sing-box is not pinned to 1.13.14'
grep -Fq 'with_v2ray_api' <<<"$version" || die 'sing-box lacks the required with_v2ray_api build feature'

if [[ "$inside" -eq 0 ]]; then
  exec unshare --user --map-root-user --mount --pid --fork --mount-proc --net -- bash "$0" --inside "$parent_ns" "$parent_mount_ns" "$TEST_BIN"
fi

# The outer invocation is intentionally the only place that enters the private
# runner namespace.  Everything below runs without access to the host network.
mount --make-rprivate /
run_root=$(mktemp -d /tmp/gre-proof-run.XXXXXX)
run_mounted=0
ns_a=gp-a
ns_b=gp-b
ns_a_created=0
ns_b_created=0
marker_pid=''
singbox_pid=''
test_log="$run_root/test.log"

cleanup() {
  rc=$?
  set +e
  if [[ -n "$marker_pid" ]]; then kill "$marker_pid" 2>/dev/null; fi
  if [[ -n "$singbox_pid" ]]; then kill "$singbox_pid" 2>/dev/null; fi
  if [[ -n "$marker_pid" ]]; then wait "$marker_pid" 2>/dev/null; fi
  if [[ -n "$singbox_pid" ]]; then wait "$singbox_pid" 2>/dev/null; fi
  cleanup_rc=0
  if [[ "$ns_b_created" -eq 1 ]]; then ip netns del "$ns_b" || cleanup_rc=1; fi
  if [[ "$ns_a_created" -eq 1 ]]; then ip netns del "$ns_a" || cleanup_rc=1; fi
  if [[ "$run_mounted" -eq 1 ]]; then
    if mountpoint -q /run/netns; then
      umount /run/netns || cleanup_rc=1
    fi
    umount /run || cleanup_rc=1
  fi
  rm -rf -- "$run_root" || cleanup_rc=1
  if [[ "$cleanup_rc" -ne 0 && "$rc" -eq 0 ]]; then rc=1; fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mount -t tmpfs -o mode=755,size=16m tmpfs /run
run_mounted=1
mkdir -p /run/netns
[[ "$(readlink -f /var/run)" == /run ]] || die '/var/run does not resolve to the private /run'
export IP_NETNS_DIR=/run/netns

ip netns add "$ns_a"
ns_a_created=1
ip netns add "$ns_b"
ns_b_created=1
ip link add gred0 type veth peer name gred1
ip link set gred0 netns "$ns_a"
ip link set gred1 netns "$ns_b"

ip netns exec "$ns_a" ip link set lo up
ip netns exec "$ns_a" ip link set gred0 up
ip netns exec "$ns_a" ip addr add 198.18.0.1/30 dev gred0
ip netns exec "$ns_b" ip link set lo up
ip netns exec "$ns_b" ip link set gred1 up
ip netns exec "$ns_b" ip addr add 198.18.0.2/30 dev gred1
ip netns exec "$ns_b" ip tunnel add gre-peer mode gre local 198.18.0.2 remote 198.18.0.1 ttl 64
ip netns exec "$ns_b" ip link set gre-peer mtu 1400 up
ip netns exec "$ns_b" ip addr add 172.23.197.2/30 dev gre-peer

marker_py="$run_root/marker.py"
cat >"$marker_py" <<'PY'
import socket

body = b"synthetic-gre-peer"
with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as listener:
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    listener.bind(("0.0.0.0", 39091))
    listener.listen(8)
    while True:
        conn, _ = listener.accept()
        with conn:
            conn.settimeout(2)
            request = conn.recv(4096)
            if request.startswith(b"GET "):
                response = (b"HTTP/1.1 200 OK\r\nContent-Length: " +
                            str(len(body)).encode() +
                            b"\r\nConnection: close\r\n\r\n" + body)
            else:
                response = b"HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n"
            conn.sendall(response)
PY

peer_config="$run_root/peer.json"
peer_server_key='AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA='
peer_user_key='AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE='
python3 - "$peer_server_key" "$peer_user_key" <<'PY'
import base64
import sys

keys = [base64.b64decode(value, validate=True) for value in sys.argv[1:]]
if any(len(value) != 32 for value in keys) or keys[0] == keys[1]:
    raise SystemExit("synthetic SS2022 keys must be distinct 256-bit values")
PY
cat >"$peer_config" <<'JSON'
{
  "log": {"level": "warn"},
  "inbounds": [{
    "type": "shadowsocks",
    "tag": "gre-proof-in",
    "listen": "172.23.197.2",
    "listen_port": 27003,
    "method": "2022-blake3-aes-256-gcm",
    "password": "__SERVER_KEY__",
    "users": [{"name": "synthetic", "password": "__USER_KEY__"}]
  }],
  "outbounds": [{
    "type": "direct",
    "tag": "gre-proof-direct",
    "bind_interface": "gre-peer"
  }]
}
JSON
sed -i "s#__SERVER_KEY__#$peer_server_key#; s#__USER_KEY__#$peer_user_key#" "$peer_config"

"$SINGBOX_BIN" check -c "$peer_config" >/dev/null 2>&1 || die 'sing-box rejected the synthetic GRE peer config'
ip netns exec "$ns_b" python3 "$marker_py" >/dev/null 2>&1 &
marker_pid=$!
ip netns exec "$ns_b" "$SINGBOX_BIN" run -c "$peer_config" >/dev/null 2>&1 &
singbox_pid=$!
for _ in {1..40}; do
  kill -0 "$marker_pid" 2>/dev/null || die 'synthetic GRE marker exited'
  kill -0 "$singbox_pid" 2>/dev/null || die 'synthetic GRE peer sing-box exited'
  if ip netns exec "$ns_b" python3 - <<'PY' >/dev/null 2>&1
import socket
with socket.create_connection(("172.23.197.2", 39091), timeout=0.2):
    pass
PY
  then break; fi
  sleep 0.1
done

set +e
ip netns exec "$ns_a" env ICESLAB_GRE_PARENT_NS="$parent_ns" ICESLAB_GRE_PROOF_SS2022_NS_TEST=1 SINGBOX_BIN="$SINGBOX_BIN" \
  "$TEST_BIN" -test.run '^TestGREProofSingBoxNamespace$' -test.v -test.timeout=55s >"$test_log" 2>&1
test_rc=$?
set -e
if [[ "$test_rc" -ne 0 ]]; then
  printf 'GRE proof test exited with %s; safe diagnostics:\n' "$test_rc" >&2
  awk '
    match($0, /[[:alnum:]_.\/-]+\.go:[0-9]+/) {
      location = substr($0, RSTART, RLENGTH)
      reason = substr($0, RSTART + RLENGTH)
      sub(/^[[:space:]:-]*/, "", reason)
      lowered = tolower(reason)
      if (lowered ~ /(config|credential|password|secret|token|authorization|request|https?:|\?)/) {
        reason = "[redacted sensitive diagnostic]"
      } else {
        gsub(/[[:alnum:]_+\/=:-]{24,}/, "[redacted]", reason)
      }
      printf "  %s: %s\n", location, reason
    }
  ' "$test_log" >&2
  exit "$test_rc"
fi
grep -F -- '--- PASS: TestGREProofSingBoxNamespace (' "$test_log" >/dev/null ||
  die 'GRE proof test did not report its named PASS'
if grep -F -- '--- SKIP:' "$test_log" >/dev/null; then
  die 'GRE proof test unexpectedly skipped'
fi
printf '%s\n' 'PASS GRE proof sing-box namespace crossed the synthetic GRE peer'
