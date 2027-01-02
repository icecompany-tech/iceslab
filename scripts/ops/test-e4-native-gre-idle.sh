#!/usr/bin/env bash
set -Eeuo pipefail

# T13 is an autonomous QA harness for the native-GRE path used by
# test-e4-native-gre.sh. It never calls a coordinator or an agent API.
# --long uses a real 600-second budget and 60-second sampling by default.

fail() {
  printf 'T13 FAIL stage=%s\n' "$1" >&2
  exit 1
}

blocked() {
  printf 'T13 BLOCKED stage=%s\n' "$1" >&2
  exit 77
}

long_mode=0
interval_seconds=60
budget_seconds=600
idle_seconds=2

while [ "$#" -gt 0 ]; do
  case "$1" in
    --long)
      long_mode=1
      shift
      ;;
    --interval-seconds)
      [ "$#" -ge 2 ] || fail missing-interval
      interval_seconds=$2
      shift 2
      ;;
    --budget-seconds)
      [ "$#" -ge 2 ] || fail missing-budget
      budget_seconds=$2
      shift 2
      ;;
    --idle-seconds)
      [ "$#" -ge 2 ] || fail missing-idle
      idle_seconds=$2
      shift 2
      ;;
    --help)
      printf '%s\n' \
        'usage: test-e4-native-gre-idle.sh [--long] [--interval-seconds N] [--budget-seconds N] [--idle-seconds N]' \
        '--long defaults to a real 600-second budget sampled every 60 seconds'
      exit 0
      ;;
    *)
      fail "unknown-option-$1"
      ;;
  esac
done

for duration in "$interval_seconds" "$budget_seconds" "$idle_seconds"; do
  [[ "$duration" =~ ^[1-9][0-9]{0,4}$ ]] || fail invalid-duration
done
if [ "$long_mode" -eq 1 ] && [ "$budget_seconds" -le "$interval_seconds" ]; then
  fail interval-exceeds-budget
fi

[ "$(id -u)" -ne 0 ] || fail must-run-non-root
for command_name in bash date openssl grep ip iptables mount nsenter ping python3 readlink sleep sysctl unshare mktemp awk; do
  command -v "$command_name" >/dev/null 2>&1 || blocked "missing-$command_name"
done
[ -d /sys/module/ip_gre ] || blocked ip-gre-module-not-loaded

parent_user_ns=$(readlink /proc/self/ns/user) || fail parent-user-namespace-unreadable
parent_net_ns=$(readlink /proc/self/ns/net) || fail parent-network-namespace-unreadable
parent_mount_ns=$(readlink /proc/self/ns/mnt) || fail parent-mount-namespace-unreadable
tmp_root=$(mktemp -d /tmp/iceslab-e4-native-gre-idle.XXXXXX)
child_script="$tmp_root/child.sh"
probe_script="$tmp_root/probe.py"
server_script="$tmp_root/server.py"
idle_stats="$tmp_root/idle.tsv"
long_stats="$tmp_root/long.tsv"
outer_pid=
client_pid=
edge_pid=
exit_pid=
observer_pid=
client_server_pid=
observer_server_pid=

cleanup() {
  trap - EXIT INT TERM
  for pid in "$client_server_pid" "$observer_server_pid" "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
    if [ -n "$pid" ]; then kill -TERM "$pid" 2>/dev/null || true; fi
  done
  for pid in "$client_server_pid" "$observer_server_pid" "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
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

# Ephemeral lab identity. Each TCP sample performs a fresh, verified TLS
# handshake. No request is sent to an external resolver or CA.
umask 077
openssl req -new -newkey rsa:2048 -nodes -x509 -days 1 \
  -subj /CN=t13.invalid -addext subjectAltName=DNS:t13.invalid \
  -keyout "$tmp_root/observer.key" -out "$tmp_root/observer.crt" \
  >/dev/null 2>&1 || blocked local-tls-identity

cat >"$server_script" <<'PY'
import http.server
import pathlib
import socket
import ssl
import sys
import threading

root = pathlib.Path(__file__).parent
bind_ip, tcp_port, udp_port, label = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4]
tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
tls.load_cert_chain(root / "observer.crt", root / "observer.key")


class Observer(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = ("t13-" + label + "-https|" + self.client_address[0] + "|" + self.path).encode("ascii")
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


with http.server.HTTPServer((bind_ip, tcp_port), Observer, bind_and_activate=False) as server:
    # Bypass HTTPServer.server_bind's reverse lookup on the bound address.
    server.socket.bind((bind_ip, tcp_port))
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    server.server_activate()
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as listener:
        listener.bind((bind_ip, udp_port))
        threading.Thread(target=server.serve_forever, daemon=True).start()
        (root / (label + ".ready-server")).touch()
        while True:
            message, address = listener.recvfrom(4096)
            prefix = ("t13-" + label + "-udp|" + address[0] + "|").encode("ascii")
            listener.sendto(prefix + message, address)
PY

cat >"$probe_script" <<'PY'
import http.client
import pathlib
import socket
import ssl
import sys
import time

mode, source, target, port, label, marker = sys.argv[1:]
port = int(port)
peer = "198.51.100.1" if label == "exit" else "198.51.100.2"
prefix = ("t13-" + label + "-" + mode + "|" + peer + "|").encode("ascii")
started = time.monotonic_ns()
try:
    if mode == "https":
        tls = ssl.create_default_context(cafile=str(pathlib.Path(__file__).with_name("observer.crt")))
        with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as client:
            client.settimeout(3)
            client.bind((source, 0))
            client.connect((target, port))
            with tls.wrap_socket(client, server_hostname="t13.invalid") as secure:
                path = ("/t13/" + marker).encode("ascii")
                secure.sendall(b"GET " + path + b" HTTP/1.1\r\nHost: t13.invalid\r\nConnection: close\r\n\r\n")
                with http.client.HTTPResponse(secure) as response:
                    response.begin()
                    if response.status != 200 or response.read(4096) != prefix + path:
                        raise RuntimeError("unexpected-https-response")
    elif mode == "udp":
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as client:
            client.settimeout(3)
            client.bind((source, 0))
            client.connect((target, port))
            message = marker.encode("ascii")
            client.sendall(message)
            if client.recv(4096) != prefix + message:
                raise RuntimeError("unexpected-udp-response")
    else:
        raise RuntimeError("unknown-probe-mode")
except (OSError, http.client.HTTPException):
    raise SystemExit(1)
except RuntimeError:
    raise SystemExit(2)
finally:
    print(started // 1000, (time.monotonic_ns() - started) // 1000)
PY

unshare -Urnm bash -eu -s -- \
  "$parent_user_ns" "$parent_net_ns" "$parent_mount_ns" "$tmp_root" \
  "$child_script" "$probe_script" "$server_script" \
  "$long_mode" "$interval_seconds" "$budget_seconds" "$idle_seconds" <<'INNER' &
parent_user_ns=$1
parent_net_ns=$2
parent_mount_ns=$3
tmp_root=$4
child_script=$5
probe_script=$6
server_script=$7
long_mode=$8
interval_seconds=$9
budget_seconds=${10}
idle_seconds=${11}
idle_stats="$tmp_root/idle.tsv"
long_stats="$tmp_root/long.tsv"
entry_table=1001
exit_table=1002
entry_priority=2001
exit_priority=2002
gre_key=700
client_pid=
edge_pid=
exit_pid=
observer_pid=
client_server_pid=
observer_server_pid=

fail_inner() {
  printf 'T13 FAIL stage=%s\n' "$1" >&2
  exit 1
}

blocked_inner() {
  printf 'T13 BLOCKED stage=%s\n' "$1" >&2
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
unshare -n bash -eu "$child_script" "$client_ready" & client_pid=$!
unshare -n bash -eu "$child_script" "$edge_ready" & edge_pid=$!
unshare -n bash -eu "$child_script" "$exit_ready" & exit_pid=$!
unshare -n bash -eu "$child_script" "$observer_ready" & observer_pid=$!

cleanup_inner() {
  trap - EXIT INT TERM
  for pid in "$client_server_pid" "$observer_server_pid" "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
    if [ -n "$pid" ]; then kill -TERM "$pid" 2>/dev/null || true; fi
  done
  for pid in "$client_server_pid" "$observer_server_pid" "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
    if [ -n "$pid" ]; then wait "$pid" 2>/dev/null || true; fi
  done
}
trap cleanup_inner EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

router_ns=$(readlink /proc/self/ns/net)
for peer in "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do
  peer_ns=
  for _ in {1..100}; do
    peer_ns=$(readlink "/proc/$peer/ns/net") || fail_inner missing-child-network-namespace
    if [ "$peer_ns" != "$router_ns" ]; then break; fi
    sleep 0.02
  done
  [ "$peer_ns" != "$router_ns" ] && [ "$peer_ns" != "$parent_net_ns" ] || fail_inner child-network-namespace-not-distinct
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

for pid in "$client_pid" "$edge_pid" "$exit_pid" "$observer_pid"; do ns "$pid" ip link set lo up; done
ns "$client_pid" ip link set cl0 up
ns "$edge_pid" ip link set ce0 up
ns "$edge_pid" ip link set ea0 up
ns "$exit_pid" ip link set eb0 up
ns "$exit_pid" ip link set eo0 up
ns "$observer_pid" ip link set ob0 up
ns "$client_pid" ip addr add 10.77.0.2/30 dev cl0
ns "$edge_pid" ip addr add 10.77.0.1/30 dev ce0
ns "$edge_pid" ip addr add 192.0.2.1/30 dev ea0
ns "$exit_pid" ip addr add 192.0.2.2/30 dev eb0
ns "$exit_pid" ip addr add 198.51.100.1/24 dev eo0
ns "$observer_pid" ip addr add 198.51.100.2/24 dev ob0
ns "$client_pid" ip route add 198.51.100.0/24 via 10.77.0.1 dev cl0
ns "$observer_pid" ip route add 10.77.0.0/30 via 198.51.100.1 dev ob0

ns "$edge_pid" ip tunnel add e4gre1 mode gre local 192.0.2.1 remote 192.0.2.2 key "$gre_key" ttl 64 || blocked_inner gre-a-not-supported
ns "$exit_pid" ip tunnel add e4gre1 mode gre local 192.0.2.2 remote 192.0.2.1 key "$gre_key" ttl 64 || blocked_inner gre-b-not-supported
ns "$edge_pid" ip link set e4gre1 mtu 1400
ns "$exit_pid" ip link set e4gre1 mtu 1400
ns "$edge_pid" ip addr add 172.23.0.0/31 dev e4gre1
ns "$exit_pid" ip addr add 172.23.0.1/31 dev e4gre1
ns "$edge_pid" ip link set e4gre1 up
ns "$exit_pid" ip link set e4gre1 up
ns "$edge_pid" ip route add 198.51.100.0/24 dev e4gre1 table "$entry_table"
ns "$edge_pid" ip rule add from 10.77.0.0/30 priority "$entry_priority" table "$entry_table"
ns "$exit_pid" ip route add 10.77.0.0/30 dev e4gre1 table "$exit_table"
ns "$exit_pid" ip rule add to 10.77.0.0/30 priority "$exit_priority" table "$exit_table"
ns "$edge_pid" sysctl -q -w net.ipv4.ip_forward=1 || blocked_inner edge-forwarding-not-supported
ns "$exit_pid" sysctl -q -w net.ipv4.ip_forward=1 || blocked_inner exit-forwarding-not-supported
ns "$edge_pid" iptables -A FORWARD -i ce0 -o e4gre1 -j ACCEPT
ns "$edge_pid" iptables -A FORWARD -i e4gre1 -o ce0 -j ACCEPT
ns "$exit_pid" iptables -A FORWARD -i e4gre1 -o eo0 -j ACCEPT
ns "$exit_pid" iptables -A FORWARD -i eo0 -o e4gre1 -j ACCEPT
ns "$edge_pid" iptables -t mangle -A FORWARD -i ce0 -o e4gre1 -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu || blocked_inner edge-pmtu-mss-not-supported
ns "$exit_pid" iptables -t mangle -A FORWARD -i eo0 -o e4gre1 -p tcp --tcp-flags SYN,RST SYN -j TCPMSS --clamp-mss-to-pmtu || blocked_inner exit-pmtu-mss-not-supported
ns "$exit_pid" iptables -t nat -A POSTROUTING -s 10.77.0.0/30 -d 198.51.100.0/24 -o eo0 -j SNAT --to-source 198.51.100.1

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
ns "$edge_pid" ip -4 route get 198.51.100.2 from 10.77.0.2 iif ce0 | grep -F 'dev e4gre1' >/dev/null || fail_inner entry-policy-route
ns "$exit_pid" ip -4 route get 10.77.0.2 | grep -F 'dev e4gre1' >/dev/null || fail_inner exit-policy-route
case "$(ns "$edge_pid" ip -o link show dev e4gre1)" in *'mtu 1400'*) ;; *) fail_inner edge-mtu-mismatch ;; esac
case "$(ns "$exit_pid" ip -o link show dev e4gre1)" in *'mtu 1400'*) ;; *) fail_inner exit-mtu-mismatch ;; esac

nsenter -t "$client_pid" -n -- python3 "$server_script" 10.77.0.2 18181 18182 entry >"$tmp_root/client-server.log" 2>&1 &
client_server_pid=$!
nsenter -t "$observer_pid" -n -- python3 "$server_script" 198.51.100.2 18181 18182 exit >"$tmp_root/observer-server.log" 2>&1 &
observer_server_pid=$!
for _ in {1..150}; do
  if [ -f "$tmp_root/entry.ready-server" ] && [ -f "$tmp_root/exit.ready-server" ]; then break; fi
  sleep 0.02
done
[ -f "$tmp_root/entry.ready-server" ] && [ -f "$tmp_root/exit.ready-server" ] || fail_inner readiness-timeout
kill -0 "$client_server_pid" 2>/dev/null || fail_inner client-server-exited
kill -0 "$observer_server_pid" 2>/dev/null || fail_inner observer-server-exited

run_probe() {
  local phase direction protocol source_pid source_ip target_ip target_port label stats_file marker elapsed finished rc
  phase=$1
  direction=$2
  protocol=$3
  source_pid=$4
  source_ip=$5
  target_ip=$6
  target_port=$7
  label=$8
  stats_file=$9
  marker="sample-$phase-$direction-$protocol"
  set +e
  elapsed=$(ns "$source_pid" python3 "$probe_script" "$protocol" "$source_ip" "$target_ip" "$target_port" "$label" "$marker")
  rc=$?
  set -e
  read -r sample_us elapsed <<<"$elapsed" || fail_inner missing-sample-time
  [[ "$sample_us" =~ ^[0-9]+$ ]] || fail_inner invalid-sample-start
  [[ "$elapsed" =~ ^[0-9]+$ ]] || fail_inner invalid-sample-time
  finished=$(date +%s)
  printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$finished" "$phase" "$direction" "$protocol" "$rc" "$elapsed" "$sample_us" >>"$stats_file"
  [ "$rc" -eq 0 ] || fail_inner "$phase-$direction-$protocol-status-$rc"
}

run_round() {
  phase=$1
  stats_file=$2
  run_probe "$phase" entry-to-exit https "$client_pid" 10.77.0.2 198.51.100.2 18181 exit "$stats_file"
  run_probe "$phase" entry-to-exit udp "$client_pid" 10.77.0.2 198.51.100.2 18182 exit "$stats_file"
  run_probe "$phase" exit-to-entry https "$observer_pid" 198.51.100.2 10.77.0.2 18181 entry "$stats_file"
  run_probe "$phase" exit-to-entry udp "$observer_pid" 198.51.100.2 10.77.0.2 18182 entry "$stats_file"
}

printf 'timestamp\tphase\tdirection\tprotocol\trc\tmicroseconds\tstarted_monotonic_us\n' >"$idle_stats"
printf 'timestamp\tphase\tdirection\tprotocol\trc\tmicroseconds\tstarted_monotonic_us\n' >"$long_stats"
run_round initial "$idle_stats"
if [ "$long_mode" -eq 1 ]; then
  # Keepalives run in the reverse direction until the idle period ends.
  # Anchor both protocols to the same monotonic clock. A delayed wakeup
  # must fail instead of bunching missed observations together.
  monotonic_us() { python3 -c 'import time; print(time.monotonic_ns()//1000)'; }
  sleep_until() {
    python3 - "$1" <<'PY'
import sys
import time
remaining = int(sys.argv[1]) - time.monotonic_ns() // 1000
if remaining > 0:
    time.sleep(remaining / 1_000_000)
PY
  }
  long_start=$(monotonic_us)
  long_deadline=$((long_start+budget_seconds*1000000))
  interval_us=$((interval_seconds*1000000))
  # Allow scheduling jitter up to 1 s (a quarter interval for quick tests).
  jitter_us=$((interval_us/4 < 1000000 ? interval_us/4 : 1000000))
  last_https=$long_start
  last_udp=$long_start
  check_spacing() {
    local delta=$((sample_us-$1))
    (( sample_us >= next_sample && sample_us <= next_sample+jitter_us &&
       sample_us < long_deadline && delta >= interval_us-jitter_us &&
       delta <= interval_us+jitter_us )) || fail_inner "missed-$2-interval"
  }
  next_sample=$((long_start+interval_us))
  long_samples=0
  while ((next_sample < long_deadline)); do
    sleep_until "$next_sample"
    (( $(monotonic_us) <= next_sample+jitter_us )) || fail_inner missed-keepalive
    long_samples=$((long_samples+1))
    run_probe "long-$long_samples" exit-to-entry https "$observer_pid" 198.51.100.2 10.77.0.2 18181 entry "$long_stats"
    check_spacing "$last_https" https
    last_https=$sample_us
    run_probe "long-$long_samples" exit-to-entry udp "$observer_pid" 198.51.100.2 10.77.0.2 18182 entry "$long_stats"
    check_spacing "$last_udp" udp
    last_udp=$sample_us
    next_sample=$((next_sample+interval_us))
  done
  sleep_until "$long_deadline"
  elapsed_us=$(($(monotonic_us)-long_start))
  (( elapsed_us >= budget_seconds*1000000 )) || fail_inner short-idle-window
  printf 'T13 monotonic elapsed_us=%s jitter_limit_us=%s\n' "$elapsed_us" "$jitter_us"
  (( long_samples == (budget_seconds-1)/interval_seconds )) || fail_inner missed-keepalive
  printf 'T13 LONG budget=%s interval=%s samples=%s\n' "$budget_seconds" "$interval_seconds" "$long_samples"
else
  sleep "$idle_seconds"
  printf 'T13 LONG disabled budget=%s interval=%s\n' "$budget_seconds" "$interval_seconds"
fi

run_round after-idle-1 "$idle_stats"
run_round after-idle-2 "$idle_stats"
idle_total=$(awk 'NR > 1 { total += 1 } END { print total + 0 }' "$idle_stats")
idle_failed=$(awk 'NR > 1 && $5 != 0 { total += 1 } END { print total + 0 }' "$idle_stats")
long_total=$(awk 'NR > 1 { total += 1 } END { print total + 0 }' "$long_stats")
long_failed=$(awk 'NR > 1 && $5 != 0 { total += 1 } END { print total + 0 }' "$long_stats")
[ "$idle_total" -eq 12 ] || fail_inner "idle-stat-count-$idle_total"
[ "$idle_failed" -eq 0 ] || fail_inner "idle-stat-failures-$idle_failed"
if [ "$long_mode" -eq 1 ]; then
  [ "$long_total" -eq $((long_samples*2)) ] || fail_inner "long-stat-count-$long_total"
  [ "$long_failed" -eq 0 ] || fail_inner "long-stat-failures-$long_failed"
fi
cat "$idle_stats" "$long_stats"
printf 'PASS T13 idle stats total=%s failed=%s long total=%s failed=%s\n' "$idle_total" "$idle_failed" "$long_total" "$long_failed"
INNER
outer_pid=$!
status=0
wait "$outer_pid" || status=$?
outer_pid=
[ "$status" -eq 0 ] || exit "$status"

printf 'PASS T13 isolated native GRE idle and optional long observation\n'
