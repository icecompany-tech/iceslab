#!/usr/bin/env bash
set -Eeuo pipefail

fail() {
  printf 'T11 FAIL stage=%s\n' "$1" >&2
  exit 1
}

blocked() {
  printf 'T11 BLOCKED stage=%s\n' "$1" >&2
  exit 77
}

[ "$(id -u)" -ne 0 ] || fail must-run-non-root
for command_name in awk bash grep ip iptables mount nsenter ping python3 readlink sysctl unshare mktemp; do
  command -v "$command_name" >/dev/null 2>&1 || blocked "missing-$command_name"
done
[ -d /sys/module/ip_gre ] || blocked ip-gre-module-not-loaded

parent_user_ns=$(readlink /proc/self/ns/user) || fail parent-user-namespace-unreadable
parent_net_ns=$(readlink /proc/self/ns/net) || fail parent-network-namespace-unreadable
parent_mount_ns=$(readlink /proc/self/ns/mnt) || fail parent-mount-namespace-unreadable
tmp_root=$(mktemp -d /tmp/iceslab-e4-native-gre.XXXXXX)
child_script="$tmp_root/child.sh"
tcp_server="$tmp_root/tcp-server.py"
udp_server="$tmp_root/udp-server.py"
tcp_probe="$tmp_root/tcp-probe.py"
udp_probe="$tmp_root/udp-probe.py"
outer_pid=
client_pid=
edge_pid=
exit_pid=
observer_pid=

cleanup() {
  trap - EXIT INT TERM
  for pid in "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
    if [ -n "$pid" ]; then kill -TERM "$pid" 2>/dev/null || true; fi
  done
  for pid in "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
    if [ -n "$pid" ]; then wait "$pid" 2>/dev/null || true; fi
  done
  if [ -n "$outer_pid" ]; then
    kill -TERM "$outer_pid" 2>/dev/null || true
    wait "$outer_pid" 2>/dev/null || true
  fi
  rm -rf -- "$tmp_root"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

cat >"$child_script" <<'SH'
#!/usr/bin/env bash
set -Eeuo pipefail
ready=$1
: >"$ready"
exec sleep infinity
SH
chmod 700 "$child_script"

cat >"$tcp_server" <<'PY'
import socket
import socketserver
import threading
from pathlib import Path


class FlowHandler(socketserver.StreamRequestHandler):
    def handle(self):
        self.request.settimeout(10)
        third = self.client_address[0] in ("198.51.100.4", "10.77.0.4")
        with self.rfile as stream:
            for line in stream:
                if third:
                    # Record receipt before writing the reply. A lost reply
                    # must not conceal a one-way TCP delivery after revoke.
                    with Path(__file__).with_name("third.received").open("ab") as log:
                        log.write(line)
                self.wfile.write(self.client_address[0].encode("ascii") + b"|" + line)


# The persistent TCP echo service is separate from the HTTP probes.
service = socketserver.ThreadingTCPServer(("198.51.100.2", 18111), FlowHandler)
threading.Thread(target=service.serve_forever, daemon=True).start()

with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as listener:
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    listener.bind(("198.51.100.2", 18081))
    listener.listen(8)
    while True:
        connection, address = listener.accept()
        body = b"t11-tcp-observer|" + address[0].encode("ascii") + b"\n"
        with connection:
            request = connection.recv(4096)
            if request.startswith(b"GET "):
                response = (
                    b"HTTP/1.1 200 OK\r\nContent-Length: "
                    + str(len(body)).encode("ascii")
                    + b"\r\nConnection: close\r\n\r\n"
                    + body
                )
            else:
                response = b"HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n"
            connection.sendall(response)
PY

cat >"$udp_server" <<'PY'
import socket

with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as listener:
    listener.bind(("198.51.100.2", 18082))
    while True:
        message, address = listener.recvfrom(4096)
        listener.sendto(b"t11-udp-observer|" + address[0].encode("ascii") + b"|" + message, address)
PY

cat >"$tcp_probe" <<'PY'
import socket
import sys

source, target, port, expected = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4].encode("ascii")
try:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as client:
        client.settimeout(2)
        client.bind((source, 0))
        client.connect((target, port))
        client.sendall(b"GET /t11 HTTP/1.1\r\nHost: synthetic\r\nConnection: close\r\n\r\n")
        chunks = []
        total = 0
        while True:
            chunk = client.recv(4096)
            if not chunk:
                break
            total += len(chunk)
            if total > 65536:
                raise RuntimeError("response-too-large")
            chunks.append(chunk)
    response = b"".join(chunks)
    if b"\r\n\r\n" not in response or not response.startswith(b"HTTP/1.1 200 "):
        raise RuntimeError("unexpected-tcp-status")
    if response.split(b"\r\n\r\n", 1)[1] != expected + b"\n":
        raise RuntimeError("unexpected-tcp-marker")
except (OSError, TimeoutError):
    raise SystemExit(1)
except RuntimeError:
    raise SystemExit(2)
PY

cat >"$udp_probe" <<'PY'
import socket
import sys

source, target, port, marker = sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4].encode("ascii")
try:
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as client:
        client.settimeout(2)
        client.bind((source, 0))
        client.sendto(marker, (target, port))
        response, _ = client.recvfrom(4096)
    if response != b"t11-udp-observer|198.51.100.1|" + marker:
        raise RuntimeError("unexpected-udp-marker")
except (OSError, TimeoutError):
    raise SystemExit(1)
except RuntimeError:
    raise SystemExit(2)
PY

unshare -Urnm bash -eu -s -- \
  "$parent_user_ns" "$parent_net_ns" "$parent_mount_ns" "$tmp_root" \
  "$child_script" "$tcp_server" "$udp_server" "$tcp_probe" "$udp_probe" <<'INNER' &
parent_user_ns=$1
parent_net_ns=$2
parent_mount_ns=$3
tmp_root=$4
child_script=$5
tcp_server=$6
udp_server=$7
tcp_probe=$8
udp_probe=$9
entry_table=1001
exit_table=1002
entry_priority=2001
exit_priority=2002
gre_key=700

fail_inner() {
  printf 'T11 FAIL stage=%s\n' "$1" >&2
  exit 1
}

blocked_inner() {
  printf 'T11 BLOCKED stage=%s\n' "$1" >&2
  exit 77
}

[ "$(readlink /proc/self/ns/user)" != "$parent_user_ns" ] || fail_inner user-namespace-not-distinct
[ "$(readlink /proc/self/ns/net)" != "$parent_net_ns" ] || fail_inner network-namespace-not-distinct
[ "$(readlink /proc/self/ns/mnt)" != "$parent_mount_ns" ] || fail_inner mount-namespace-not-distinct
[ "$(id -u)" -eq 0 ] || fail_inner user-map
mount --make-rprivate / || fail_inner private-mounts
sysctl -q -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || blocked_inner ipv4-forwarding-not-supported
iptables -t nat -L POSTROUTING >/dev/null 2>&1 || blocked_inner iptables-nat-not-supported

client_ready="$tmp_root/client.ready"
edge_ready="$tmp_root/edge.ready"
exit_ready="$tmp_root/exit.ready"
observer_ready="$tmp_root/observer.ready"
client_pid=
edge_pid=
exit_pid=
observer_pid=
tcp_pid=
udp_pid=

cleanup_inner() {
  trap - EXIT INT TERM
  for pid in "$tcp_pid" "$udp_pid" "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
    if [ -n "$pid" ]; then kill -TERM "$pid" 2>/dev/null || true; fi
  done
  for pid in "$tcp_pid" "$udp_pid" "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
    if [ -n "$pid" ]; then wait "$pid" 2>/dev/null || true; fi
  done
}
trap cleanup_inner EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

unshare -n bash -eu "$child_script" "$client_ready" & client_pid=$!
unshare -n bash -eu "$child_script" "$edge_ready" & edge_pid=$!
unshare -n bash -eu "$child_script" "$exit_ready" & exit_pid=$!
unshare -n bash -eu "$child_script" "$observer_ready" & observer_pid=$!

router_ns=$(readlink /proc/self/ns/net)
for peer in "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
  peer_ns=
  for _ in {1..100}; do
    peer_ns=$(readlink "/proc/$peer/ns/net") || fail_inner missing-child-network-namespace
    if [ "$peer_ns" != "$router_ns" ]; then break; fi
    sleep 0.02
  done
  [ "$peer_ns" != "$router_ns" ] && [ "$peer_ns" != "$parent_net_ns" ] ||
    fail_inner child-network-namespace-not-distinct
done
for ready in "$client_ready" "$edge_ready" "$exit_ready" "$observer_ready"; do
  for _ in {1..100}; do
    [ -f "$ready" ] && break
    sleep 0.02
  done
  [ -f "$ready" ] || fail_inner child-readiness-timeout
done

ip link add ce0 type veth peer name cl0
ip link set cl0 netns "$client_pid"
ip link set ce0 netns "$edge_pid"
ip link add ea0 type veth peer name eb0
ip link set ea0 netns "$edge_pid"
ip link set eb0 netns "$exit_pid"
ip link add eo0 type veth peer name ob0
ip link set eo0 netns "$exit_pid"
ip link set ob0 netns "$observer_pid"

ns() {
  local pid=$1
  shift
  nsenter -t "$pid" -n -- "$@"
}

for pid in "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
  ns "$pid" ip link set lo up
done
ns "$client_pid" ip link set cl0 up
ns "$edge_pid" ip link set ce0 up
ns "$edge_pid" ip link set ea0 up
ns "$exit_pid" ip link set eb0 up
ns "$exit_pid" ip link set eo0 up
ns "$observer_pid" ip link set ob0 up
ns "$client_pid" ip addr add 10.77.0.2/29 dev cl0
ns "$client_pid" ip addr add 10.77.0.3/29 dev cl0
ns "$edge_pid" ip addr add 10.77.0.1/29 dev ce0
ns "$edge_pid" ip addr add 192.0.2.1/30 dev ea0
ns "$exit_pid" ip addr add 192.0.2.2/30 dev eb0
ns "$exit_pid" ip addr add 198.51.100.1/24 dev eo0
ns "$exit_pid" ip addr add 198.51.100.3/24 dev eo0
ns "$observer_pid" ip addr add 198.51.100.2/24 dev ob0
ns "$client_pid" ip route add 198.51.100.0/24 via 10.77.0.1 dev cl0
ns "$observer_pid" ip route add 10.77.0.0/29 via 198.51.100.1 dev ob0

ns "$edge_pid" ip tunnel add e4gre1 mode gre local 192.0.2.1 remote 192.0.2.2 key "$gre_key" ttl 64 ||
  blocked_inner gre-a-not-supported
ns "$exit_pid" ip tunnel add e4gre1 mode gre local 192.0.2.2 remote 192.0.2.1 key "$gre_key" ttl 64 ||
  blocked_inner gre-b-not-supported
ns "$edge_pid" ip link set e4gre1 mtu 1400
ns "$exit_pid" ip link set e4gre1 mtu 1400
ns "$edge_pid" ip addr add 172.23.0.0/31 dev e4gre1
ns "$exit_pid" ip addr add 172.23.0.1/31 dev e4gre1
ns "$edge_pid" ip link set e4gre1 up
ns "$exit_pid" ip link set e4gre1 up
# Mirror the node's dedicated RPDB tables. A missing tunnel route must
# terminate lookup here even if a later table has a usable route.
ns "$edge_pid" ip route add unreachable default metric 32760 table "$entry_table"
ns "$exit_pid" ip route add unreachable default metric 32760 table "$exit_table"
ns "$edge_pid" ip rule add iif ce0 from 10.77.0.0/29 priority "$entry_priority" table "$entry_table"
ns "$exit_pid" ip rule add iif eo0 to 10.77.0.0/29 priority "$exit_priority" table "$exit_table"
check_stops() {
  for pair in "$edge_pid:$entry_table" "$exit_pid:$exit_table"; do
    ns "${pair%:*}" ip -4 route show table "${pair#*:}" type unreachable |
      grep -E '^unreachable default .*metric 32760( |$)' >/dev/null || fail_inner terminal-route-missing
  done
}
restore_tunnel_routes() {
  check_stops
  ns "$edge_pid" ip route add default via 172.23.0.1 dev e4gre1 metric 10 table "$entry_table"
  ns "$exit_pid" ip route add 10.77.0.0/29 via 172.23.0.0 dev e4gre1 metric 10 table "$exit_table"
  ns "$edge_pid" ip -4 route get 198.51.100.2 from 10.77.0.2 iif ce0 | grep -F 'dev e4gre1' >/dev/null || fail_inner entry-policy-route
  ns "$exit_pid" ip -4 route get 10.77.0.2 from 198.51.100.2 iif eo0 | grep -F 'dev e4gre1' >/dev/null || fail_inner exit-policy-route
}
ns "$edge_pid" sysctl -q -w net.ipv4.ip_forward=1 || blocked_inner edge-forwarding-not-supported
ns "$exit_pid" sysctl -q -w net.ipv4.ip_forward=1 || blocked_inner exit-forwarding-not-supported
restore_tunnel_routes
ns "$edge_pid" iptables -A FORWARD -i ce0 -o e4gre1 -j ACCEPT
ns "$edge_pid" iptables -A FORWARD -i e4gre1 -o ce0 -j ACCEPT
ns "$exit_pid" iptables -A FORWARD -i e4gre1 -o eo0 -j ACCEPT
ns "$exit_pid" iptables -A FORWARD -i eo0 -o e4gre1 -j ACCEPT
ns "$edge_pid" iptables -t mangle -A FORWARD -i ce0 -o e4gre1 -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu ||
  blocked_inner edge-pmtu-mss-not-supported
ns "$exit_pid" iptables -t mangle -A FORWARD -i eo0 -o e4gre1 -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu ||
  blocked_inner exit-pmtu-mss-not-supported
ns "$exit_pid" iptables -t nat -A POSTROUTING -s 10.77.0.3/32 -d 198.51.100.0/24 \
  -o eo0 -j SNAT --to-source 198.51.100.3
ns "$exit_pid" iptables -t nat -A POSTROUTING -s 10.77.0.2/32 -d 198.51.100.0/24 \
  -o eo0 -j SNAT --to-source 198.51.100.1

for pid in "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
  [ -z "$(ns "$pid" ip -4 route show default)" ] || fail_inner default-route-present
done
# iproute2 can display a 32-bit key as a dotted IPv4 value.
for peer in "$edge_pid" "$exit_pid"; do
  ns "$peer" ip tunnel show e4gre1 | python3 -c '
import ipaddress, re, sys
fields = re.findall(r"\b([io]?key)\s+([0-9.]+)", sys.stdin.read())
values = {k: int(ipaddress.IPv4Address(v)) if "." in v else int(v) for k, v in fields}
expected = int(sys.argv[1])
if values not in ({"key": expected}, {"ikey": expected, "okey": expected}):
    sys.exit(1)
' "$gre_key" || fail_inner keyed-gre-key-mismatch
done
ns "$edge_pid" ip -o addr show dev e4gre1 | grep -F '172.23.0.0/31' >/dev/null || fail_inner edge-inner-prefix-mismatch
ns "$exit_pid" ip -o addr show dev e4gre1 | grep -F '172.23.0.1/31' >/dev/null || fail_inner exit-inner-prefix-mismatch
case "$(ns "$edge_pid" ip -o link show dev e4gre1)" in *'mtu 1400'*) ;; *) fail_inner edge-mtu-mismatch ;; esac
case "$(ns "$exit_pid" ip -o link show dev e4gre1)" in *'mtu 1400'*) ;; *) fail_inner exit-mtu-mismatch ;; esac
edge_routes=$(ns "$edge_pid" ip -4 route show table "$entry_table" type unicast default)
case "$edge_routes" in *'dev e4gre1'*) ;; *) fail_inner direct-route-present ;; esac
case "$edge_routes" in *'dev ea0'*) fail_inner underlay-route-to-observer ;; esac
[ -z "$(ns "$edge_pid" ip -4 route show table main 198.51.100.0/24)" ] || fail_inner edge-main-table-route
exit_routes=$(ns "$exit_pid" ip -4 route show table "$exit_table" 10.77.0.0/29)
case "$exit_routes" in *'dev e4gre1'*) ;; *) fail_inner return-route-missing ;; esac
[ -z "$(ns "$exit_pid" ip -4 route show table main 10.77.0.0/29)" ] || fail_inner exit-main-table-route

nsenter -t "$observer_pid" -n -- python3 "$tcp_server" >"$tmp_root/tcp.log" 2>&1 & tcp_pid=$!
nsenter -t "$observer_pid" -n -- python3 "$udp_server" >"$tmp_root/udp.log" 2>&1 & udp_pid=$!

for _ in {1..100}; do
  if ns "$observer_pid" python3 - <<'PY' >/dev/null 2>&1
import socket
with socket.create_connection(("198.51.100.2", 18081), timeout=0.1):
    pass
PY
  then break; fi
  kill -0 "$tcp_pid" 2>/dev/null || fail_inner tcp-observer-exited
  sleep 0.02
done
kill -0 "$tcp_pid" 2>/dev/null || fail_inner tcp-observer-readiness-timeout
kill -0 "$udp_pid" 2>/dev/null || fail_inner udp-observer-readiness-timeout

tcp_ok() {
  ns "$client_pid" python3 "$tcp_probe" 10.77.0.2 198.51.100.2 18081 't11-tcp-observer|198.51.100.1'
}
udp_ok() {
  ns "$client_pid" python3 "$udp_probe" 10.77.0.2 198.51.100.2 18082 "t11-udp-$1"
}
# Keep both flows open concurrently with identical transport ports. The
# observer echoes its actual peer IP, so crossed mappings cannot pass.
same_port() {
  ns "$client_pid" python3 - "$1" <<'PY'
from contextlib import ExitStack
import socket
import sys

port = int(sys.argv[1])
for kind, target in ((socket.SOCK_STREAM, 18081), (socket.SOCK_DGRAM, 18082)):
    with ExitStack() as stack:
        flows = []
        for suffix in ("2", "3"):
            sock = stack.enter_context(socket.socket(socket.AF_INET, kind))
            sock.settimeout(3)
            sock.bind(("10.77.0." + suffix, port))
            sock.connect(("198.51.100.2", target))
            flows.append((sock, b"198.51.100.1" if suffix == "2" else b"198.51.100.3"))
        for sock, ip in flows:
            sock.sendall(b"GET /t11 HTTP/1.0\r\n\r\n" if kind == socket.SOCK_STREAM else ip)
        for sock, ip in flows:
            if kind == socket.SOCK_STREAM:
                with sock.makefile("rb") as stream:
                    response = stream.read(4096)
                if not response.startswith(b"HTTP/1.1 200 ") or response.partition(b"\r\n\r\n")[2] != b"t11-tcp-observer|" + ip + b"\n":
                    raise SystemExit(2)
            elif sock.recv(4096) != b"t11-udp-observer|" + ip + b"|" + ip:
                raise SystemExit(2)
PY
}
icmp_ok() {
  ns "$client_pid" ping -n -c 1 -W 1 -M do -s "$1" 198.51.100.2 >/dev/null 2>&1
}
expect_transport_failure() {
  case "$1" in 1) ;; *) fail_inner "unexpected-transport-status-$1" ;; esac
}
expect_ping_failure() {
  case "$1" in 1) ;; *) fail_inner "unexpected-ping-status-$1" ;; esac
}
snat_packets() {
  ns "$exit_pid" iptables -t nat -L POSTROUTING -v -n -x --line-numbers |
    awk -v n="$1" '$1 == n { print $2; exit }'
}
mss_packets() {
  ns "$1" iptables -t mangle -L FORWARD -v -n -x --line-numbers |
    awk '$1 == 1 { print $2; exit }'
}
forward_packets() {
  ns "$exit_pid" iptables -L FORWARD -v -n -x --line-numbers |
    awk '$1 ~ /^[0-9]+$/ && $2 + 0 > 0 { total += $2 } END { print total + 0 }'
}

ns "$exit_pid" iptables -t nat -Z POSTROUTING
ns "$exit_pid" iptables -Z FORWARD
ns "$edge_pid" iptables -t mangle -Z FORWARD
ns "$exit_pid" iptables -t mangle -Z FORWARD
tcp_ok || fail_inner tcp-positive-failed
udp_ok positive || fail_inner udp-positive-failed
icmp_ok 1372 || fail_inner icmp-mtu-boundary-failed
same_port 28001 || fail_inner same-source-port
snat_before=$(snat_packets 2)
second_before=$(snat_packets 1)
[ "$second_before" -gt 0 ] || fail_inner second-snat-counter
forward_before=$(forward_packets)
edge_mss=$(mss_packets "$edge_pid")
exit_mss=$(mss_packets "$exit_pid")
[ "$snat_before" -gt 0 ] || fail_inner snat-counter-not-incremented
[ "$forward_before" -gt 0 ] || fail_inner forward-counter-not-incremented
[ "$edge_mss" -gt 0 ] && [ "$exit_mss" -gt 0 ] || fail_inner pmtu-mss-counter-not-incremented
set +e
icmp_ok 1373
icmp_status=$?
set -e
[ "$icmp_status" -ne 0 ] || fail_inner icmp-oversize-accepted
[ "$icmp_status" -eq 1 ] || fail_inner "unexpected-ping-status-$icmp_status"

# Provide a working, lower-priority alternate path on the *isolated*
# underlay. Prove it with one control packet using explicit higher priority
# rules, then remove only the control rules. Count the bypass independently
# at both routers, including packets whose reply could never come back.
ns "$edge_pid" ip route add 198.51.100.0/24 via 192.0.2.2 dev ea0 table 1101
ns "$exit_pid" ip route add 10.77.0.0/29 via 192.0.2.1 dev eb0 table 1102
bypass_rules() {
  ns "$edge_pid" ip rule "$1" iif ce0 from 10.77.0.0/29 priority "$2" table 1101
  ns "$exit_pid" ip rule "$1" iif eo0 to 10.77.0.0/29 priority "$2" table 1102
}
bypass_rules add 3001
bypass_rules add 1901
ns "$edge_pid" iptables -I FORWARD -i ce0 -o ea0 -d 198.51.100.2 -j ACCEPT
ns "$exit_pid" iptables -I FORWARD -i eo0 -o eb0 -d 10.77.0.2 -j ACCEPT
ns "$observer_pid" iptables -A INPUT -i ob0 -p udp --dport 18082 -j ACCEPT
first_count() {
  ns "$1" iptables -L "$2" -v -n -x --line-numbers |
    awk '$1 == 1 {print $2; exit}'
}
no_bypass() {
  [ "$(first_count "$edge_pid" FORWARD)" = 0 ] || fail_inner direct-request-leak
  [ "$(first_count "$exit_pid" FORWARD)" = 0 ] || fail_inner direct-reply-leak
}
udp_ok direct-control || fail_inner bypass-control-unreachable
[ "$(first_count "$edge_pid" FORWARD)" -gt 0 ] || fail_inner direct-request-counter
[ "$(first_count "$exit_pid" FORWARD)" -gt 0 ] || fail_inner direct-reply-counter
[ "$(first_count "$observer_pid" INPUT)" -gt 0 ] || fail_inner direct-observer-counter
bypass_rules del 1901
ns "$edge_pid" iptables -Z FORWARD 1
ns "$exit_pid" iptables -Z FORWARD 1
ns "$observer_pid" iptables -Z INPUT

ns "$edge_pid" ip link set e4gre1 down
ns "$exit_pid" ip link set e4gre1 down
check_stops
set +e
tcp_ok; tcp_status=$?
udp_ok down; udp_status=$?
icmp_ok 32; icmp_status=$?
set -e
expect_transport_failure "$tcp_status"
expect_transport_failure "$udp_status"
expect_ping_failure "$icmp_status"
no_bypass
[ "$(first_count "$observer_pid" INPUT)" = 0 ] || fail_inner down-observer-received
case "$(ns "$edge_pid" ip -o link show dev e4gre1)" in *'UP'*) fail_inner gre-down-state-mismatch ;; esac
case "$(ns "$exit_pid" ip -o link show dev e4gre1)" in *'UP'*) fail_inner gre-down-state-mismatch ;; esac
ns "$edge_pid" ip link set e4gre1 up
ns "$exit_pid" ip link set e4gre1 up
# Administrative down removes the device-bound routes. Link up alone
# does not re-install them. Only reapply the two routes owned by this lab.
restore_tunnel_routes
tcp_ok || fail_inner tcp-down-recovery-failed
udp_ok down-recovery || fail_inner udp-down-recovery-failed
icmp_ok 32 || fail_inner icmp-down-recovery-failed

# Blocking both ends at once would only prove the forward loss. Drop
# each direction separately and require an actual protocol-47 hit.
loss_and_recovery() {
  local pid=$1 iface=$2 direction=$3 dropped
  ns "$observer_pid" iptables -Z INPUT
  ns "$pid" iptables -I INPUT -i "$iface" -p 47 -j DROP
  case "$(ns "$edge_pid" ip -o link show dev ea0)" in *'UP'*) ;; *) fail_inner underlay-a-not-up ;; esac
  case "$(ns "$exit_pid" ip -o link show dev eb0)" in *'UP'*) ;; *) fail_inner underlay-b-not-up ;; esac
  set +e
  tcp_ok; tcp_status=$?
  udp_ok "loss-$direction"; udp_status=$?
  icmp_ok 32; icmp_status=$?
  set -e
  expect_transport_failure "$tcp_status"
  expect_transport_failure "$udp_status"
  expect_ping_failure "$icmp_status"
  no_bypass
  if [ "$direction" = forward ]; then
    [ "$(first_count "$observer_pid" INPUT)" = 0 ] || fail_inner forward-loss-observer-received
  else
    # With only replies blocked, the request through GRE must still arrive.
    [ "$(first_count "$observer_pid" INPUT)" -gt 0 ] || fail_inner reverse-loss-request-missing
  fi
  dropped=$(ns "$pid" iptables -L INPUT -v -n -x --line-numbers |
    awk '$1 == 1 && $4 == "DROP" { print $2; exit }')
  [ "$dropped" -gt 0 ] || fail_inner "no-loss-counter-$direction"
  ns "$pid" iptables -D INPUT -i "$iface" -p 47 -j DROP
  tcp_ok || fail_inner "tcp-loss-recovery-$direction"
  udp_ok "loss-recovery-$direction" || fail_inner "udp-loss-recovery-$direction"
  icmp_ok 32 || fail_inner "icmp-loss-recovery-$direction"
}
loss_and_recovery "$exit_pid" eb0 forward
loss_and_recovery "$edge_pid" ea0 reverse
# Verify the negotiated path bound on actual SYN and SYN-ACK at the
# receiving endpoints as well as the TCPMSS rule counters on the routers.
for receiver in "$observer_pid" "$client_pid"; do
  ns "$receiver" iptables -I INPUT -p tcp --tcp-flags SYN SYN -m tcpmss --mss 1360 -j ACCEPT
done
same_port 28002 || fail_inner same-source-port-after-recovery
for receiver in "$observer_pid" "$client_pid"; do
  [ "$(first_count "$receiver" INPUT)" -ge 2 ] || fail_inner wrong-endpoint-mss
done
no_bypass
snat_after=$(snat_packets 2)
[ "$(snat_packets 1)" -gt "$second_before" ] || fail_inner second-snat-counter-did-not-grow
forward_after=$(forward_packets)
[ "$snat_after" -gt "$snat_before" ] || fail_inner snat-counter-did-not-grow
[ "$forward_after" -gt "$forward_before" ] || fail_inner forward-counter-did-not-grow
[ "$(mss_packets "$edge_pid")" -gt "$edge_mss" ] && [ "$(mss_packets "$exit_pid")" -gt "$exit_mss" ] || fail_inner pmtu-mss-counter-did-not-grow

printf 'PASS T11 native TCP UDP ICMP GRE-only SNAT same-port reverse-path MTU down loss47-forward loss47-reverse recovery counters MSS1360 no-bypass\n'

# Three independent source selectors use one kernel tunnel. These are lab
# rules, not a panel rollout. Withdraw only the third selector while keeping
# the first two TCP streams and connected UDP sockets open.
ns "$client_pid" ip addr add 10.77.0.4/29 dev cl0
ns "$exit_pid" ip addr add 198.51.100.4/24 dev eo0
ns "$exit_pid" iptables -t nat -A POSTROUTING -s 10.77.0.4/32 -d 198.51.100.0/24 \
  -o eo0 -j SNAT --to-source 198.51.100.4
# Count arrivals independently of the reply, with and without source NAT.
for source in 10.77.0.4 198.51.100.4; do
  ns "$observer_pid" iptables -I INPUT -i ob0 -s "$source" -p tcp --dport 18111 --syn -j ACCEPT
done
for source in 10.77.0.4 198.51.100.4; do
  ns "$observer_pid" iptables -I INPUT -i ob0 -s "$source" -p udp --dport 18082 -j ACCEPT
done
ns "$client_pid" python3 - "$edge_pid" "$exit_pid" <<'PY'
import socket
import subprocess
import sys
from contextlib import ExitStack

edge, exit_node = sys.argv[1:]


def modify(pid, *args):
    subprocess.run(["nsenter", "-t", pid, "-n", "--", "iptables", *args], check=True, timeout=3)


def exchange(flows, phase):
    for tcp, reader, udp, expected in flows:
        tcp.sendall(phase + b"\n")
        udp.sendall(phase)
    for tcp, reader, udp, expected in flows:
        if reader.readline(128) != expected + b"|" + phase + b"\n":
            raise SystemExit("T12 TCP stream or mapping changed")
        if udp.recv(128) != b"t11-udp-observer|" + expected + b"|" + phase:
            raise SystemExit("T12 UDP mapping changed")


def require_silence(sock):
    try:
        sock.recv(128)
    except TimeoutError:
        return
    raise SystemExit("T12 revoked flow still receives data or closed unexpectedly")


with ExitStack() as stack:
    flows = []
    for suffix, expected in (("2", b"198.51.100.1"), ("3", b"198.51.100.3"), ("4", b"198.51.100.4")):
        tcp = stack.enter_context(socket.socket(socket.AF_INET, socket.SOCK_STREAM))
        udp = stack.enter_context(socket.socket(socket.AF_INET, socket.SOCK_DGRAM))
        for sock, port in ((tcp, 18111), (udp, 18082)):
            sock.settimeout(1)
            sock.bind(("10.77.0." + suffix, 28003))
            sock.connect(("198.51.100.2", port))
        flows.append((tcp, stack.enter_context(tcp.makefile("rb")), udp, expected))

    exchange(flows, b"before")
    # Removing SNAT alone does not stop established conntrack flows.
    for pid, ingress in ((edge, "ce0"), (exit_node, "e4gre1")):
        modify(pid, "-I", "FORWARD", "-i", ingress, "-s", "10.77.0.4/32", "-j", "DROP")
    for pid, ingress in ((exit_node, "eo0"), (edge, "e4gre1")):
        modify(pid, "-I", "FORWARD", "-i", ingress, "-d", "10.77.0.4/32", "-j", "DROP")
    modify(exit_node, "-t", "nat", "-D", "POSTROUTING", "-s", "10.77.0.4/32", "-d", "198.51.100.0/24",
           "-o", "eo0", "-j", "SNAT", "--to-source", "198.51.100.4")
    tcp, _, udp, _ = flows[2]
    tcp.sendall(b"revoked\n")
    udp.sendall(b"revoked")
    exchange(flows[:2], b"during")
    require_silence(udp)
    require_silence(tcp)
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as fresh:
        fresh.settimeout(1)
        fresh.bind(("10.77.0.4", 28004))
        fresh.connect(("198.51.100.2", 18082))
        fresh.sendall(b"new")
        require_silence(fresh)
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as fresh:
        fresh.settimeout(1)
        fresh.bind(("10.77.0.4", 28004))
        try:
            fresh.connect(("198.51.100.2", 18111))
        except TimeoutError:
            pass
        else:
            raise SystemExit("T12 new revoked TCP session established")
    exchange(flows[:2], b"after")
PY
# Exactly one pre-revocation UDP request from the third product and no
# later packets, including an unsnatted request after removing its SNAT.
[ "$(first_count "$observer_pid" INPUT)" = 1 ] || fail_inner third-product-udp-count
ns "$observer_pid" iptables -L INPUT -v -n -x --line-numbers |
  awk '$1 == 2 && $2 == 0 {udp=1} $1 == 3 && $2 == 1 {syn=1} $1 == 4 && $2 == 0 {raw=1}
       END {exit !(udp && syn && raw)}' || fail_inner third-product-revoked-leak
[ "$(cat "$tmp_root/third.received")" = before ] || fail_inner third-product-tcp-leak
printf 'PASS T12 isolated GRE three SNAT addresses, two surviving TCP and UDP flows per protocol\n'
INNER
outer_pid=$!
status=0
wait "$outer_pid" || status=$?
outer_pid=
[ "$status" -eq 0 ] || exit "$status"

printf 'PASS T11 isolated native GRE lab\n'
