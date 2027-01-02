#!/usr/bin/env bash
# Disposable AWG DNAT topology lab. No forwarding, NAT or host sockets outside
# the private user, network and mount namespaces created below.
set -euo pipefail
umask 077
mode=baseline
unset ICESLAB_E4_PORT_BRIDGE
case "${1:-}" in
  '') [[ $# == 0 ]] || exit 2 ;;
  --panel)
  [[ $# == 2 ]] || exit 2
  [[ $2 =~ ^/tmp/iceslab-t15-[a-zA-Z0-9]{8}/bridge$ && -d $2 && ! -L $2 && $(readlink -f -- "$2") == "$2" ]] || exit 2
  for d in "$2" "${2%/bridge}"; do
    [[ $(stat -c '%u:%a' -- "$d") == "$EUID:700" ]] || exit 2
  done
  export ICESLAB_E4_PORT_BRIDGE="$2"
  [[ -z ${!PG*} && -z ${ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL+x} ]] || exit 2
  mode=handover ;;
  --claims|--reuse|--recover|--restart|--handover) [[ $# == 1 ]] || exit 2; mode=${1#--} ;;
  *) exit 2 ;;
esac

fail(){ printf 'T15 FAIL stage=%s\n' "$1" >&2; exit 1; }
blocked(){ printf 'T15 BLOCKED stage=%s\n' "$1" >&2; exit 77; }
[ "$(id -u)" -ne 0 ] || fail must-run-non-root
for c in ip iptables mount nsenter python3 unshare mktemp sysctl; do
  command -v "$c" >/dev/null 2>&1 || blocked "missing-$c"
done

parent_user_ns=$(readlink /proc/self/ns/user)
parent_net_ns=$(readlink /proc/self/ns/net)
parent_mount_ns=$(readlink /proc/self/ns/mnt)
tmp_root=$(mktemp -d "${TMPDIR:-/tmp}/iceslab-e4-awg-dnat.XXXXXX")
peer_script="$tmp_root/peer.py"
probe_script="$tmp_root/probe.py"
child_script="$tmp_root/child.sh"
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

if [[ $mode != baseline ]]; then
  root=$(cd "$(dirname "$0")/../.." && pwd -P)
  [[ -x /usr/sbin/nft && -f /usr/sbin/nft && ! -L /usr/sbin/nft ]] || blocked nft
  [[ $(stat -c %u /usr/sbin/nft) == 0 ]] && (( (8#$(stat -c %a /usr/sbin/nft) & 022) == 0 )) || blocked nft-owner
  export GOWORK=off GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
  go test -C "$root/apps/node" -buildvcs=false -mod=readonly -c -o "$tmp_root/claims.test" ./internal/awgports
  if [[ $mode == handover ]]; then
    go test -C "$root/apps/node" -buildvcs=false -mod=readonly -c -o "$tmp_root/server.test" ./internal/server
    chmod 0700 "$tmp_root/server.test"
    ICESLAB_DNAT_NFT_SHA256=$(sha256sum /usr/sbin/nft | cut -d' ' -f1)
    export ICESLAB_DNAT_NFT_SHA256
  fi
  cp "$root/scripts/ops/test-e4-awg-dnat.py" "$tmp_root/claims.py"
  if [[ -n ${ICESLAB_E4_PORT_BRIDGE:-} ]]; then
    cp "$root/scripts/ops/test-e4-awg-port-handover.py" "$tmp_root/port_lab.py"
    if [[ ${ICESLAB_E4_PORT_ROUTER:-} == 1 ]]; then
      cp "$root/scripts/ops/"test-e4-awg-{tunnel,router,router-link}.py "$tmp_root/"
    fi
  fi
  export ICESLAB_AWGPORTS_PARENT_NET ICESLAB_AWGPORTS_PARENT_USER
  ICESLAB_AWGPORTS_PARENT_NET=$(stat -Lc %i /proc/self/ns/net)
  ICESLAB_AWGPORTS_PARENT_USER=$(stat -Lc %i /proc/self/ns/user)
fi

cat >"$peer_script" <<'PY'
import signal, socket, sys, threading, time

bind_ip, peer_name, public_ip, peer_first, ready = sys.argv[1:]
peer_first = int(peer_first)
ports = (peer_first, peer_first + 1)
stop = threading.Event()
sockets = []

def close_all(_signum, _frame):
    stop.set()
    for item in sockets:
        try:
            item.close()
        except OSError:
            pass

signal.signal(signal.SIGTERM, close_all)
signal.signal(signal.SIGINT, close_all)

def body(port, transport):
    return f"{peer_name}|public={public_ip}|peerFirst={peer_first}|peerPort={port}|transport={transport}|ok\n".encode()

def tcp(port):
    sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    sock.bind((bind_ip, port))
    sock.listen(16)
    sock.settimeout(0.2)
    sockets.append(sock)
    while not stop.is_set():
        try:
            conn, _ = sock.accept()
        except socket.timeout:
            continue
        except OSError:
            break
        with conn:
            conn.settimeout(1)
            try:
                conn.recv(4096)
                conn.sendall(body(port, "tcp"))
            except OSError:
                pass

def udp(port):
    sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    sock.bind((bind_ip, port))
    sock.settimeout(0.2)
    sockets.append(sock)
    while not stop.is_set():
        try:
            _, peer = sock.recvfrom(4096)
        except socket.timeout:
            continue
        except OSError:
            break
        try:
            sock.sendto(body(port, "udp"), peer)
        except OSError:
            pass

for port in ports:
    threading.Thread(target=tcp, args=(port,), daemon=True).start()
    threading.Thread(target=udp, args=(port,), daemon=True).start()
open(ready, "w", encoding="ascii").close()
while not stop.is_set():
    time.sleep(0.2)
PY

cat >"$probe_script" <<'PY'
import errno, socket, sys

source_ip, source_port, target_ip, target_port, transport, mode, expected = sys.argv[1:]
source_port, target_port = int(source_port), int(target_port)
family = socket.AF_INET
kind = socket.SOCK_STREAM if transport == "tcp" else socket.SOCK_DGRAM
sock = socket.socket(family, kind)
sock.settimeout(2)
sock.bind((source_ip, source_port))
print(f"SOCKET {source_ip}:{source_port}", flush=True)
try:
    if transport == "tcp":
        sock.connect((target_ip, target_port))
        if sock.getpeername() != (target_ip, target_port):
            print("TRANSPORT_ERROR unexpected-tcp-source", flush=True)
            raise SystemExit(3)
        sock.sendall(b"synthetic-t15\n")
        chunks = []
        while True:
            chunk = sock.recv(4096)
            if not chunk:
                break
            chunks.append(chunk)
        response = b"".join(chunks).decode("ascii", "strict").strip()
    else:
        sock.sendto(b"synthetic-t15\n", (target_ip, target_port))
        packet, source = sock.recvfrom(4096)
        if source != (target_ip, target_port):
            print("TRANSPORT_ERROR unexpected-udp-source", flush=True)
            raise SystemExit(3)
        response = packet.decode("ascii", "strict").strip()
except (TimeoutError, ConnectionRefusedError) as exc:
    print(f"UNAVAILABLE reason={'timeout' if isinstance(exc, TimeoutError) else 'connection_refused'}", flush=True)
    raise SystemExit(2)
except OSError as exc:
    if exc.errno in (errno.ETIMEDOUT, errno.ECONNREFUSED):
        print(f"UNAVAILABLE reason={'timeout' if exc.errno == errno.ETIMEDOUT else 'connection_refused'}", flush=True)
        raise SystemExit(2)
    print("TRANSPORT_ERROR socket", flush=True)
    raise SystemExit(3)
finally:
    sock.close()
if mode == "unavailable":
    print("UNEXPECTED_RESPONSE", flush=True)
    raise SystemExit(4)
if response != expected:
    print("TRANSPORT_ERROR unexpected-response", flush=True)
    raise SystemExit(3)
print(f"RESPONSE {response}")
PY

cat >"$child_script" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
role=$1; iface=$2; address=$3; prefix=$4; network=$5; gateway=$6; ready=$7
peer_py=${8:-}; peer_name=${9:-}; public_ip=${10:-}; peer_first=${11:-}
found=0
for _ in {1..100}; do
  if ip link show "$iface" >/dev/null 2>&1; then found=1; break; fi
  sleep 0.05
done
[ "$found" -eq 1 ] || { printf 'T15 BLOCKED stage=interface-move-%s\n' "$iface" >&2; exit 77; }
ip link set lo up
ip link set "$iface" up
ip addr add "$address/$prefix" dev "$iface"
if [ -n "$network" ]; then ip route add "$network" via "$gateway" dev "$iface"; fi
[ -z "$(ip -4 route show default)" ]
if [ "$role" = peer ]; then
  exec python3 -I "$peer_py" "$address" "$peer_name" "$public_ip" "$peer_first" "$ready"
else
  : >"$ready"
  exec sleep infinity
fi
SH

pid_args=()
if [[ ${ICESLAB_E4_PORT_ROUTER:-} == 1 ]]; then
  [[ -n ${ICESLAB_E4_PORT_BRIDGE:-} && $mode == handover ]] || exit 2
  pid_args=(--pid --fork --kill-child=KILL --mount-proc)
fi
unshare -Urnm "${pid_args[@]}" bash -eu -s -- \
  "$parent_user_ns" "$parent_net_ns" "$parent_mount_ns" "$tmp_root" \
  "$child_script" "$peer_script" "$probe_script" "$mode" <<'INNER' &
parent_user_ns=$1; parent_net_ns=$2; parent_mount_ns=$3
tmp_root=$4; child_script=$5; peer_script=$6; probe_script=$7
mode=$8
peer_role=peer
if [[ $mode != baseline ]]; then peer_role=observer; fi
fail_inner(){ printf 'T15 FAIL stage=%s\n' "$1" >&2; exit 1; }
blocked_inner(){ printf 'T15 BLOCKED stage=%s\n' "$1" >&2; exit 77; }
[ "$(readlink /proc/self/ns/user)" != "$parent_user_ns" ] || fail_inner user-namespace-not-distinct
[ "$(readlink /proc/self/ns/net)" != "$parent_net_ns" ] || fail_inner network-namespace-not-distinct
[ "$(readlink /proc/self/ns/mnt)" != "$parent_mount_ns" ] || fail_inner mount-namespace-not-distinct
[ "$(id -u)" -eq 0 ] || fail_inner user-map
mount --make-rprivate / || fail_inner private-mounts
if [[ ${ICESLAB_E4_PORT_ROUTER:-} == 1 ]]; then
  mount -t tmpfs -o size=4m,nosuid,nodev,noexec,mode=0700 tmpfs /run || blocked_inner private-run
  export TZ=UTC ICESLAB_AWG_ORDERED_LAB=1
  unset ICESLAB_E4_AWG3_TUNNEL ICESLAB_E4_AWG_DUAL_TUNNEL
fi
sysctl -q -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || blocked_inner ipv4-forwarding-not-supported
if [[ $mode == baseline ]]; then
  iptables -t nat -L PREROUTING >/dev/null 2>&1 || blocked_inner iptables-nat-not-supported
fi

pa_ready="$tmp_root/pa.ready"; pb_ready="$tmp_root/pb.ready"
oa_ready="$tmp_root/oa.ready"; ob_ready="$tmp_root/ob.ready"
pa_pid=''; pb_pid=''; oa_pid=''; ob_pid=''
cleanup_inner(){
  trap - EXIT INT TERM
  for p in "$pa_pid" "$pb_pid" "$oa_pid" "$ob_pid"; do [ -n "$p" ] && kill -TERM "$p" 2>/dev/null || true; done
  for p in "$pa_pid" "$pb_pid" "$oa_pid" "$ob_pid"; do [ -n "$p" ] && wait "$p" 2>/dev/null || true; done
  if ip link show br0 >/dev/null 2>&1; then ip link del br0 || fail_inner cleanup-bridge; fi
}
trap cleanup_inner EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

unshare -n bash -eu "$child_script" "$peer_role" pa0 10.77.0.2 30 198.51.100.0/24 10.77.0.1 "$pa_ready" "$peer_script" peer-a 198.51.100.11 31011 & pa_pid=$!
unshare -n bash -eu "$child_script" "$peer_role" pb0 10.77.0.6 30 198.51.100.0/24 10.77.0.5 "$pb_ready" "$peer_script" peer-b 198.51.100.12 32011 & pb_pid=$!
unshare -n bash -eu "$child_script" observer oa0 198.51.100.2 24 10.77.0.0/29 198.51.100.1 "$oa_ready" & oa_pid=$!
unshare -n bash -eu "$child_script" observer ob0 198.51.100.3 24 10.77.0.0/29 198.51.100.1 "$ob_ready" & ob_pid=$!

router_ns=$(readlink /proc/self/ns/net)
for peer in "$pa_pid" "$pb_pid" "$oa_pid" "$ob_pid"; do
  for _ in {1..100}; do
    peer_ns=$(readlink "/proc/$peer/ns/net") || fail_inner missing-peer
    if [ "$peer_ns" != "$router_ns" ]; then break; fi
    sleep 0.02
  done
  [ "$peer_ns" != "$router_ns" ] && [ "$peer_ns" != "$parent_net_ns" ] || fail_inner invalid-peer
done

ip link add rsa0 type veth peer name pa0 || blocked_inner peer-a-veth-not-supported
ip link set pa0 netns "$pa_pid" || blocked_inner peer-a-veth-move
ip link add rsb0 type veth peer name pb0 || blocked_inner peer-b-veth-not-supported
ip link set pb0 netns "$pb_pid" || blocked_inner peer-b-veth-move
ip link add roa0 type veth peer name oa0 || blocked_inner observer-a-veth-not-supported
ip link set oa0 netns "$oa_pid" || blocked_inner observer-a-veth-move
ip link add rob0 type veth peer name ob0 || blocked_inner observer-b-veth-not-supported
ip link set ob0 netns "$ob_pid" || blocked_inner observer-b-veth-move
ip link add br0 type bridge || blocked_inner bridge-not-supported-in-namespace
ip link set roa0 master br0
ip link set rob0 master br0
ip link set lo up
ip link set br0 up; ip link set rsa0 up; ip link set rsb0 up
ip link set roa0 up; ip link set rob0 up
ip addr add 10.77.0.1/30 dev rsa0
ip addr add 10.77.0.5/30 dev rsb0
ip addr add 198.51.100.1/24 dev br0
ip addr add 198.51.100.11/32 dev br0
ip addr add 198.51.100.12/32 dev br0
sysctl -q -w net.ipv4.ip_forward=1 >/dev/null 2>&1 || blocked_inner ipv4-forwarding-after-veth

ready(){ for _ in {1..100}; do [ -f "$1" ] && return 0; sleep 0.05; done; return 1; }
ready "$pa_ready" || fail_inner peer-a-readiness-timeout
ready "$pb_ready" || fail_inner peer-b-readiness-timeout
ready "$oa_ready" || fail_inner observer-a-readiness-timeout
ready "$ob_ready" || fail_inner observer-b-readiness-timeout
if [[ $mode != baseline ]]; then
  [[ -z $(ip route show default) && -z $(ip -6 route show default) ]] || fail_inner router-default-route
  ICESLAB_AWGPORTS_DNAT_SMOKE=1 ICESLAB_DNAT_MODE="$mode" python3 -I "$tmp_root/claims.py" "$tmp_root/claims.test" "$pa_pid" "$pb_pid" "$oa_pid" "$ob_pid"
  exit 0
fi

for proto in tcp udp; do
  iptables -t nat -A PREROUTING -d 198.51.100.11 -p "$proto" --dport 24011 -j DNAT --to-destination 10.77.0.2:31011 || blocked_inner dnat-a-$proto-24011
  iptables -t nat -A PREROUTING -d 198.51.100.11 -p "$proto" --dport 24012 -j DNAT --to-destination 10.77.0.2:31012 || blocked_inner dnat-a-$proto-24012
done
# Direct access to the peer subnet must stay blocked even when routable.
iptables -A FORWARD -i rsa0 -o br0 -s 10.77.0.2 -m conntrack --ctstate ESTABLISHED --ctdir REPLY -j ACCEPT || blocked_inner return-a
iptables -P FORWARD DROP || blocked_inner forward-policy
for proto in tcp udp; do
  for port in 24011 24012; do
    iptables -A FORWARD -i br0 -o rsa0 -d 10.77.0.2 -p "$proto" --dport "$((port+7000))" \
      -m conntrack --ctstate DNAT --ctdir ORIGINAL --ctorigdst 198.51.100.11 --ctorigdstport "$port" -j ACCEPT || blocked_inner forward-a
  done
  iptables -t nat -C PREROUTING -d 198.51.100.11 -p "$proto" --dport 24011 -j DNAT --to-destination 10.77.0.2:31011
  iptables -t nat -C PREROUTING -d 198.51.100.11 -p "$proto" --dport 24012 -j DNAT --to-destination 10.77.0.2:31012
done
[ -z "$(ip -4 route show default)" ] || fail_inner router-default-route

probe(){ nsenter -t "$1" -n python3 -I "$probe_script" "$2" "$3" "$4" "$5" "$6" "$7" "$8"; }
negative_probe(){
  local log=$1; shift
  set +e
  probe "$@" >"$log" 2>&1
  local status=$?
  set -e
  [ "$status" -eq 2 ] || fail_inner "negative-probe-status-$status"
  grep -Eq '^UNAVAILABLE reason=(timeout|connection_refused)$' "$log" || fail_inner negative-probe-unexpected-error
}
expect_response(){ local output=$1 expected=$2; printf '%s\n' "$output" | grep -F "RESPONSE $expected" >/dev/null || fail_inner wrong-response-address; }

want_a_tcp_1='peer-a|public=198.51.100.11|peerFirst=31011|peerPort=31011|transport=tcp|ok'
want_a_tcp_2='peer-a|public=198.51.100.11|peerFirst=31011|peerPort=31012|transport=tcp|ok'
want_a_udp_1='peer-a|public=198.51.100.11|peerFirst=31011|peerPort=31011|transport=udp|ok'
want_a_udp_2='peer-a|public=198.51.100.11|peerFirst=31011|peerPort=31012|transport=udp|ok'
expect_response "$(probe "$oa_pid" 198.51.100.2 35001 198.51.100.11 24011 tcp response "$want_a_tcp_1")" "$want_a_tcp_1"
expect_response "$(probe "$oa_pid" 198.51.100.2 35002 198.51.100.11 24012 tcp response "$want_a_tcp_2")" "$want_a_tcp_2"
expect_response "$(probe "$oa_pid" 198.51.100.2 35003 198.51.100.11 24011 udp response "$want_a_udp_1")" "$want_a_udp_1"
expect_response "$(probe "$oa_pid" 198.51.100.2 35004 198.51.100.11 24012 udp response "$want_a_udp_2")" "$want_a_udp_2"

negative_probe "$tmp_root/out-of-range.log" "$oa_pid" 198.51.100.2 35007 198.51.100.11 24013 tcp unavailable -
negative_probe "$tmp_root/neighbor-ip-tcp.log" "$ob_pid" 198.51.100.3 35008 198.51.100.12 24011 tcp unavailable -
negative_probe "$tmp_root/neighbor-ip-udp.log" "$ob_pid" 198.51.100.3 35009 198.51.100.12 24012 udp unavailable -
# A closed port on B would be a false positive. Prove both listeners locally.
check_listeners(){
  local pid=$1 ip=$2 name=$3 public=$4 first=$5 sport=$6 proto port expected
  for proto in tcp udp; do
    for port in "$first" "$((first+1))"; do
      expected="$name|public=$public|peerFirst=$first|peerPort=$port|transport=$proto|ok"
      probe "$pid" "$ip" "$sport" "$ip" "$port" "$proto" response "$expected" >/dev/null || fail_inner "listener-$name-$proto-$port"
      sport=$((sport+1))
    done
  done
}
check_listeners "$pb_pid" 10.77.0.6 peer-b 198.51.100.12 32011 35100
negative_probe "$tmp_root/out-of-range-udp.log" "$oa_pid" 198.51.100.2 35006 198.51.100.11 24013 udp unavailable -
negative_probe "$tmp_root/direct-tcp.log" "$oa_pid" 198.51.100.2 35016 10.77.0.2 31011 tcp unavailable -
negative_probe "$tmp_root/direct-udp.log" "$oa_pid" 198.51.100.2 35017 10.77.0.2 31012 udp unavailable -
negative_probe "$tmp_root/foreign-peer-tcp.log" "$oa_pid" 198.51.100.2 35010 10.77.0.6 32011 tcp unavailable -
negative_probe "$tmp_root/foreign-peer-udp.log" "$oa_pid" 198.51.100.2 35011 10.77.0.6 32012 udp unavailable -

iptables -t nat -D PREROUTING -d 198.51.100.11 -p tcp --dport 24011 -j DNAT --to-destination 10.77.0.2:31011
iptables -t nat -D PREROUTING -d 198.51.100.11 -p tcp --dport 24012 -j DNAT --to-destination 10.77.0.2:31012
iptables -t nat -D PREROUTING -d 198.51.100.11 -p udp --dport 24011 -j DNAT --to-destination 10.77.0.2:31011
iptables -t nat -D PREROUTING -d 198.51.100.11 -p udp --dport 24012 -j DNAT --to-destination 10.77.0.2:31012
sport=35012
for proto in tcp udp; do
  for port in 24011 24012; do
    log="$tmp_root/removed-$proto-$port.log"
    negative_probe "$log" "$oa_pid" 198.51.100.2 "$sport" 198.51.100.11 "$port" "$proto" unavailable -
    grep -Fqx "SOCKET 198.51.100.2:$sport" "$log" || fail_inner missing-post-removal-source-socket
    sport=$((sport+1))
  done
done
check_listeners "$pa_pid" 10.77.0.2 peer-a 198.51.100.11 31011 35200
check_listeners "$pb_pid" 10.77.0.6 peer-b 198.51.100.12 32011 35300

[ -z "$(ip -4 route show default)" ] || fail_inner router-default-route-after-removal
printf 'PASS: T15 isolated DNAT TCP UDP peerFirst exact-address and cleanup topology\n'
INNER
router_pid=$!
status=0
wait "$router_pid" || status=$?
router_pid=
[ "$status" -eq 0 ] || exit "$status"
if [[ $mode != baseline ]]; then
  printf 'PASS T15 isolated claims and DNAT on veth\n'
else
  printf 'PASS: T15 isolated synthetic AWG DNAT lab\n'
fi
