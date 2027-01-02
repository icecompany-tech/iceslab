#!/usr/bin/env bash
set -euo pipefail
fail(){ printf 'T02 FAIL stage=%s\n' "$1" >&2; exit 1; }
blocked(){ printf 'T02 BLOCKED stage=%s\n' "$1" >&2; exit 77; }
[ "$(id -u)" -ne 0 ] || fail must-run-non-root
for c in ip iptables mount nsenter python3 unshare mktemp sysctl; do
  command -v "$c" >/dev/null 2>&1 || blocked "missing-$c"
done
parent_user_ns=$(readlink /proc/self/ns/user)
parent_net_ns=$(readlink /proc/self/ns/net)
parent_mount_ns=$(readlink /proc/self/ns/mnt)
tmp_root=$(mktemp -d "${TMPDIR:-/tmp}/iceslab-e4-nat.XXXXXX")
child_script="$tmp_root/child.sh"
observer_script="$tmp_root/observer.py"
probe_script="$tmp_root/probe.py"
router_pid=
cleanup(){
  trap - EXIT INT TERM
  if [ -n "$router_pid" ]; then
    kill -TERM "$router_pid" 2>/dev/null || true
    wait "$router_pid" 2>/dev/null || true
  fi
  rm -rf -- "$tmp_root"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
# Probe kernel networking features only inside the private namespaces.

cat >"$observer_script" <<'PY'
import http.server, sys
bind_ip, name, port = sys.argv[1], sys.argv[2], int(sys.argv[3])
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = f"{name}|{self.client_address[0]}|ok\n".encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *_args):
        pass
http.server.ThreadingHTTPServer((bind_ip, port), Handler).serve_forever()
PY

cat >"$probe_script" <<'PY'
import socket, sys
source_ip, observer_ip, expected = sys.argv[1], sys.argv[2], sys.argv[3]
s = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
s.settimeout(3)
s.bind((source_ip, 0))
s.connect((observer_ip, 18081))
s.sendall(b"GET / HTTP/1.0\r\nHost: local\r\n\r\n")
chunks, total = [], 0
while True:
    chunk = s.recv(4096)
    if not chunk:
        break
    total += len(chunk)
    if total > 1048576:
        raise SystemExit("response-too-large")
    chunks.append(chunk)
s.close()
response = b"".join(chunks).decode("ascii", "strict")
header, separator, body = response.partition("\r\n\r\n")
if not separator or not header.startswith("HTTP/1.0 200 "):
    raise SystemExit("unexpected-http-status")
if body.strip() != expected:
    raise SystemExit(f"unexpected-observer-response:{body.strip()}")
PY

cat >"$child_script" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
role=$1; iface=$2; address=$3; prefix=$4; network=$5; gateway=$6
ready=$7; observer_py=${8:-}; observer_ip=${9:-}; observer_name=${10:-}
for _ in {1..100}; do
  ip link show "$iface" >/dev/null 2>&1 && break
  sleep 0.05
done
ip link show "$iface" >/dev/null 2>&1
ip link set lo up
ip link set "$iface" up
ip addr add "$address/$prefix" dev "$iface"
if [ -n "$network" ]; then ip route add "$network" via "$gateway" dev "$iface"; fi
[ -z "$(ip -4 route show default)" ]
if [ "$role" = observer ]; then
  server_pid=
  stop(){ [ -n "$server_pid" ] && kill "$server_pid" 2>/dev/null || true; [ -n "$server_pid" ] && wait "$server_pid" 2>/dev/null || true; }
  trap stop EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM
  python3 "$observer_py" "$observer_ip" "$observer_name" 18081 >"$ready.log" 2>&1 &
  server_pid=$!
  for _ in {1..100}; do
    kill -0 "$server_pid" 2>/dev/null || exit 42
    if python3 - "$observer_ip" >/dev/null 2>&1 <<'PY'
import socket, sys
s=socket.socket(socket.AF_INET, socket.SOCK_STREAM)
s.settimeout(0.1)
s.connect((sys.argv[1], 18081))
s.close()
PY
    then : >"$ready"; break; fi
    sleep 0.05
  done
  [ -f "$ready" ] || exit 43
  while kill -0 "$server_pid" 2>/dev/null; do sleep 1; done
else
  : >"$ready"
  while :; do sleep 1; done
fi
SH

unshare -Urnm bash -eu -s -- \
  "$parent_user_ns" "$parent_net_ns" "$parent_mount_ns" "$tmp_root" \
  "$child_script" "$observer_script" "$probe_script" <<'INNER' &
parent_user_ns=$1; parent_net_ns=$2; parent_mount_ns=$3
tmp_root=$4; child_script=$5; observer_script=$6; probe_script=$7
fail_inner(){ printf 'T02 FAIL stage=%s\n' "$1" >&2; exit 1; }
blocked_inner(){ printf 'T02 BLOCKED stage=%s\n' "$1" >&2; exit 77; }
[ "$(readlink /proc/self/ns/user)" != "$parent_user_ns" ] || fail_inner user-namespace-not-distinct
[ "$(readlink /proc/self/ns/net)" != "$parent_net_ns" ] || fail_inner network-namespace-not-distinct
[ "$(readlink /proc/self/ns/mnt)" != "$parent_mount_ns" ] || fail_inner mount-namespace-not-distinct
[ "$(id -u)" -eq 0 ] || fail_inner user-map
mount --make-rprivate / || fail_inner private-mounts
sysctl -q -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || blocked_inner ipv4-forwarding-not-supported
iptables -t nat -L POSTROUTING >/dev/null 2>&1 || blocked_inner iptables-nat-not-supported

sa_ready="$tmp_root/sa.ready"; sb_ready="$tmp_root/sb.ready"
oa_ready="$tmp_root/oa.ready"; ob_ready="$tmp_root/ob.ready"
sa_pid=''; sb_pid=''; oa_pid=''; ob_pid=''
cleanup_inner(){
  trap - EXIT INT TERM
  for p in "$sa_pid" "$sb_pid" "$oa_pid" "$ob_pid"; do [ -n "$p" ] && kill "$p" 2>/dev/null || true; done
  for p in "$sa_pid" "$sb_pid" "$oa_pid" "$ob_pid"; do [ -n "$p" ] && wait "$p" 2>/dev/null || true; done
  if ip link show br0 >/dev/null 2>&1; then ip link del br0 || fail_inner cleanup-bridge; fi
}
trap cleanup_inner EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

unshare -n bash -eu "$child_script" source sa0 10.77.0.2 30 198.51.100.0/24 10.77.0.1 "$sa_ready" & sa_pid=$!
unshare -n bash -eu "$child_script" source sb0 10.77.0.6 30 198.51.100.0/24 10.77.0.5 "$sb_ready" & sb_pid=$!
unshare -n bash -eu "$child_script" observer oa0 198.51.100.2 24 '' '' "$oa_ready" "$observer_script" 198.51.100.2 observer-a & oa_pid=$!
unshare -n bash -eu "$child_script" observer ob0 198.51.100.3 24 '' '' "$ob_ready" "$observer_script" 198.51.100.3 observer-b & ob_pid=$!

router_ns=$(readlink /proc/self/ns/net)
for peer in "$sa_pid" "$sb_pid" "$oa_pid" "$ob_pid"; do
  for _ in {1..100}; do
    peer_ns=$(readlink "/proc/$peer/ns/net") || fail_inner missing-peer
    if [ "$peer_ns" != "$router_ns" ]; then break; fi
    sleep 0.02
  done
  [ "$peer_ns" != "$router_ns" ] && [ "$peer_ns" != "$parent_net_ns" ] || fail_inner invalid-peer
done
ip link add rsa0 type veth peer name sa0 || blocked_inner source-a-veth-not-supported
ip link set sa0 netns "$sa_pid" || blocked_inner source-a-veth-move
ip link add rsb0 type veth peer name sb0 || blocked_inner source-b-veth-not-supported
ip link set sb0 netns "$sb_pid" || blocked_inner source-b-veth-move
ip link add roa0 type veth peer name oa0 || blocked_inner observer-a-veth-not-supported
ip link set oa0 netns "$oa_pid" || blocked_inner observer-a-veth-move
ip link add rob0 type veth peer name ob0 || blocked_inner observer-b-veth-not-supported
ip link set ob0 netns "$ob_pid" || blocked_inner observer-b-veth-move
ip link add br0 type bridge || blocked_inner bridge-not-supported-in-namespace
ip link set roa0 master br0
ip link set rob0 master br0
ip link set br0 up; ip link set rsa0 up; ip link set rsb0 up
ip link set roa0 up; ip link set rob0 up
ip addr add 10.77.0.1/30 dev rsa0
ip addr add 10.77.0.5/30 dev rsb0
ip addr add 198.51.100.1/24 dev br0
ip addr add 198.51.100.11/32 dev br0
ip addr add 198.51.100.12/32 dev br0
sysctl -q -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || blocked_inner ipv4-forwarding-after-veth
iptables -t nat -A POSTROUTING -s 10.77.0.2/32 -d 198.51.100.0/24 -j SNAT --to-source 198.51.100.11 || blocked_inner snat-a-not-supported
iptables -t nat -A POSTROUTING -s 10.77.0.6/32 -d 198.51.100.0/24 -j SNAT --to-source 198.51.100.12 || blocked_inner snat-b-not-supported
iptables -t nat -C POSTROUTING -s 10.77.0.2/32 -d 198.51.100.0/24 -j SNAT --to-source 198.51.100.11
iptables -t nat -C POSTROUTING -s 10.77.0.6/32 -d 198.51.100.0/24 -j SNAT --to-source 198.51.100.12
[ -z "$(ip -4 route show default)" ] || fail_inner router-default-route

ready(){
  for _ in {1..100}; do [ -f "$1" ] && return 0; sleep 0.05; done
  return 1
}
ready "$sa_ready" || fail_inner source-a-readiness-timeout
ready "$sb_ready" || fail_inner source-b-readiness-timeout
ready "$oa_ready" || fail_inner observer-a-readiness-timeout
ready "$ob_ready" || fail_inner observer-b-readiness-timeout
probe(){ nsenter -t "$1" -n python3 "$probe_script" "$2" "$3" "$4"; }

probe "$sa_pid" 10.77.0.2 198.51.100.2 'observer-a|198.51.100.11|ok'
probe "$sa_pid" 10.77.0.2 198.51.100.3 'observer-b|198.51.100.11|ok'
probe "$sb_pid" 10.77.0.6 198.51.100.2 'observer-a|198.51.100.12|ok'
probe "$sb_pid" 10.77.0.6 198.51.100.3 'observer-b|198.51.100.12|ok'

iptables -t nat -R POSTROUTING 1 -s 10.77.0.2/32 -d 198.51.100.0/24 -j SNAT --to-source 198.51.100.12
iptables -t nat -C POSTROUTING -s 10.77.0.2/32 -d 198.51.100.0/24 -j SNAT --to-source 198.51.100.12
iptables -t nat -C POSTROUTING  -s 10.77.0.6/32 -d 198.51.100.0/24 -j SNAT --to-source 198.51.100.12
probe "$sa_pid" 10.77.0.2 198.51.100.2 'observer-a|198.51.100.12|ok'
probe "$sa_pid" 10.77.0.2 198.51.100.3 'observer-b|198.51.100.12|ok'
probe "$sb_pid" 10.77.0.6 198.51.100.2 'observer-a|198.51.100.12|ok'
probe "$sb_pid" 10.77.0.6 198.51.100.3 'observer-b|198.51.100.12|ok'

kill "$oa_pid"; wait "$oa_pid" 2>/dev/null || true; oa_pid=
if probe "$sa_pid" 10.77.0.2 198.51.100.2 'observer-a|198.51.100.12|ok' 2>"$tmp_root/offline.err"; then
  fail_inner failed-observer-still-reachable
fi
grep -Eq '^(ConnectionRefusedError|TimeoutError|OSError: \[Errno (101|113)\])' "$tmp_root/offline.err" || fail_inner unexpected-probe-error
probe "$sa_pid" 10.77.0.2 198.51.100.3 'observer-b|198.51.100.12|ok'
probe "$sb_pid" 10.77.0.6 198.51.100.3 'observer-b|198.51.100.12|ok'
[ -z "$(ip -4 route show default)" ] || fail_inner router-default-route-after-failure
printf 'PASS: isolated iptables SNAT, two observers, one remap, one observer failure\n'
INNER
router_pid=$!
status=0
wait "$router_pid" || status=$?
router_pid=
[ "$status" -eq 0 ] || exit "$status"

printf 'PASS: T02 isolated synthetic NAT lab\n'
