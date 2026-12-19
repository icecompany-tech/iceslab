#!/usr/bin/env bash
set -Eeuo pipefail

die() {
  printf 'FAIL: %s\n' "$1" >&2
  exit 1
}

usage() {
  printf 'usage: SINGBOX_BIN=/absolute/path/to/sing-box %s gre-r1-a gre-r1-b\n' "$0" >&2
  exit 2
}

[[ $# -eq 2 ]] || usage
: "$SINGBOX_BIN"
NETNS_A=$1
NETNS_B=$2

case "$SINGBOX_BIN" in
  /*) ;;
  *) die 'SINGBOX_BIN must be an absolute path' ;;
esac
[[ -f "$SINGBOX_BIN" && -x "$SINGBOX_BIN" && ! -L "$SINGBOX_BIN" ]] ||
  die 'SINGBOX_BIN must be a regular executable, not a symlink'

for command_name in ip curl python3 openssl mktemp grep sleep ping iptables sha256sum; do
  command -v "$command_name" >/dev/null 2>&1 || die "$command_name is unavailable"
done
ip netns exec "$NETNS_A" true >/dev/null 2>&1 || die "namespace $NETNS_A is unavailable"
ip netns exec "$NETNS_B" true >/dev/null 2>&1 || die "namespace $NETNS_B is unavailable"

version=$("$SINGBOX_BIN" version 2>/dev/null) || die 'sing-box version failed'
grep -Fq '1.13.14' <<<"$version" || die 'sing-box is not pinned to 1.13.14'
grep -Fq 'with_v2ray_api' <<<"$version" || die 'sing-box lacks the required with_v2ray_api build feature'

GRE_DEV=gre1
OUTER_A=192.0.2.1
OUTER_B=192.0.2.2
INNER_A=198.18.0.1
INNER_B=198.18.0.2
SNI=link.iceslab.local
ECHO_PORT=28090
SS_PORT=28443
VLESS_PORT=28444
HY2_PORT=28445
TUIC_PORT=28446
SOCKS_SS=28080
SOCKS_VLESS=28081
SOCKS_HY2=28082
SOCKS_TUIC=28083
MARKER='GRE_SINGBOX_MULTI_PROTOCOL_R1_MARKER'
VLESS_UUID='00000000-0000-4000-8000-000000000006'
TUIC_UUID='00000000-0000-4000-8000-000000000007'

tmp_base=/tmp
if [[ -v TMPDIR && -n "$TMPDIR" ]]; then tmp_base=$TMPDIR; fi
tmp=$(mktemp -d "$tmp_base/gre-multiprotocol.XXXXXX")
chmod 700 "$tmp"
server_config=$tmp/server.json
client_config=$tmp/client.json
server_cert=$tmp/server.crt
server_key=$tmp/server.key
server_log=$tmp/server.log
client_log=$tmp/client.log
echo_log=$tmp/echo.log
server_pid=''
client_pid=''
echo_pid=''
proto47_a=0
proto47_b=0
gre_down=0

cleanup() {
  status=$?
  trap - EXIT
  if [[ "$gre_down" -eq 1 ]]; then
    ip netns exec "$NETNS_A" ip link set dev "$GRE_DEV" up >/dev/null 2>&1 || :
  fi
  if [[ "$proto47_a" -eq 1 ]]; then
    ip netns exec "$NETNS_A" iptables -w -D INPUT -p 47 -j DROP >/dev/null 2>&1 || :
  fi
  if [[ "$proto47_b" -eq 1 ]]; then
    ip netns exec "$NETNS_B" iptables -w -D INPUT -p 47 -j DROP >/dev/null 2>&1 || :
  fi
  for pid in "$client_pid" "$server_pid" "$echo_pid"; do
    [[ -n "$pid" ]] && kill "$pid" 2>/dev/null || :
  done
  for pid in "$client_pid" "$server_pid" "$echo_pid"; do
    [[ -n "$pid" ]] && wait "$pid" 2>/dev/null || :
  done
  if [[ "$status" -ne 0 && -v GRE_SINGBOX_LOG_DIR && -d "$GRE_SINGBOX_LOG_DIR" ]]; then
    cp "$server_log" "$GRE_SINGBOX_LOG_DIR/multiprotocol-server.log" 2>/dev/null || :
    cp "$client_log" "$GRE_SINGBOX_LOG_DIR/multiprotocol-client.log" 2>/dev/null || :
    cp "$echo_log" "$GRE_SINGBOX_LOG_DIR/multiprotocol-echo.log" 2>/dev/null || :
  fi
  rm -rf -- "$tmp"
  exit "$status"
}
trap cleanup EXIT

route_a=$(ip netns exec "$NETNS_A" ip -4 route get "$INNER_B") || die 'A cannot route to the GRE peer'
route_b=$(ip netns exec "$NETNS_B" ip -4 route get "$INNER_A") || die 'B cannot route to the GRE peer'
grep -Eq 'dev[[:space:]]+gre1([[:space:]]|$)' <<<"$route_a" || die 'A route does not use gre1'
grep -Eq 'dev[[:space:]]+gre1([[:space:]]|$)' <<<"$route_b" || die 'B route does not use gre1'
[[ -z "$(ip netns exec "$NETNS_A" ip -4 route show default)" ]] || die 'A has a default route'
[[ -z "$(ip netns exec "$NETNS_B" ip -4 route show default)" ]] || die 'B has a default route'

openssl req -x509 -newkey ed25519 -nodes -days 2 \
  -subj "/CN=$SNI" \
  -addext 'basicConstraints=critical,CA:FALSE' \
  -addext 'keyUsage=critical,digitalSignature' \
  -addext 'extendedKeyUsage=serverAuth' \
  -addext "subjectAltName=DNS:$SNI" \
  -keyout "$server_key" -out "$server_cert" >/dev/null 2>&1 || die 'synthetic TLS certificate generation failed'
tls_pin=$(openssl x509 -in "$server_cert" -outform DER | sha256sum | awk '{print $1}')
[[ "$tls_pin" =~ ^[0-9a-f]{64}$ ]] || die 'synthetic TLS certificate pin is invalid'

server_psk=$(openssl rand -base64 32 | tr -d '\n')
ss_user_psk=$(openssl rand -base64 32 | tr -d '\n')
hy2_password=$(openssl rand -hex 24)
hy2_obfs_password=$(openssl rand -hex 24)
tuic_password=$(openssl rand -hex 24)

SERVER_PSK="$server_psk" SS_USER_PSK="$ss_user_psk" HY2_PASSWORD="$hy2_password" \
HY2_OBFS_PASSWORD="$hy2_obfs_password" TUIC_PASSWORD="$tuic_password" \
VLESS_UUID="$VLESS_UUID" TUIC_UUID="$TUIC_UUID" \
python3 - "$server_cert" "$server_key" "$server_config" "$client_config" <<'PY'
import json
import os
import sys

cert_path, key_path, server_path, client_path = sys.argv[1:]
cert = open(cert_path, encoding="ascii").read().strip().splitlines()
key = open(key_path, encoding="ascii").read().strip().splitlines()
server_psk = os.environ["SERVER_PSK"]
ss_user_psk = os.environ["SS_USER_PSK"]
hy2_password = os.environ["HY2_PASSWORD"]
hy2_obfs_password = os.environ["HY2_OBFS_PASSWORD"]
tuic_password = os.environ["TUIC_PASSWORD"]
vless_uuid = os.environ["VLESS_UUID"]
tuic_uuid = os.environ["TUIC_UUID"]
inner = "198.18.0.2"
sni = "link.iceslab.local"

def tls_server():
    return {"enabled": True, "server_name": sni, "certificate": cert, "key": key}

def tls_client():
    return {"enabled": True, "insecure": False, "server_name": sni, "certificate": cert}

server_inbounds = [
    {"type": "shadowsocks", "tag": "in-ss", "listen": inner, "listen_port": 28443,
     "method": "2022-blake3-aes-256-gcm", "password": server_psk,
     "users": [{"name": "gre-r1-user", "password": ss_user_psk}]},
    {"type": "vless", "tag": "in-vless", "listen": inner, "listen_port": 28444,
     "users": [{"uuid": vless_uuid}], "tls": tls_server()},
    {"type": "hysteria2", "tag": "in-hy2", "listen": inner, "listen_port": 28445,
     "users": [{"password": hy2_password}],
     "obfs": {"type": "salamander", "password": hy2_obfs_password}, "tls": tls_server()},
    {"type": "tuic", "tag": "in-tuic", "listen": inner, "listen_port": 28446,
     "users": [{"uuid": tuic_uuid, "password": tuic_password}],
     "congestion_control": "cubic", "tls": tls_server()},
]
server = {
    "log": {"level": "warn"},
    "inbounds": server_inbounds,
    "outbounds": [{"type": "direct", "tag": "gre-egress", "bind_interface": "gre1"},
                  {"type": "block", "tag": "gre-block"}],
    "route": {"rules": [{"inbound": [x], "action": "route", "outbound": "gre-egress"}
                        for x in ["in-ss", "in-vless", "in-hy2", "in-tuic"]],
              "final": "gre-block"},
}

client_inbounds = [
    ("socks-ss", 28080), ("socks-vless", 28081),
    ("socks-hy2", 28082), ("socks-tuic", 28083),
]
client_outbounds = [
    {"type": "shadowsocks", "tag": "out-ss", "server": inner, "server_port": 28443,
     "method": "2022-blake3-aes-256-gcm", "password": server_psk + ":" + ss_user_psk,
     "bind_interface": "gre1", "inet4_bind_address": "198.18.0.1"},
    {"type": "vless", "tag": "out-vless", "server": inner, "server_port": 28444,
     "uuid": vless_uuid, "tls": tls_client(),
     "bind_interface": "gre1", "inet4_bind_address": "198.18.0.1"},
    {"type": "hysteria2", "tag": "out-hy2", "server": inner, "server_port": 28445,
     "password": hy2_password, "obfs": {"type": "salamander", "password": hy2_obfs_password},
     "tls": tls_client(), "bind_interface": "gre1", "inet4_bind_address": "198.18.0.1"},
    {"type": "tuic", "tag": "out-tuic", "server": inner, "server_port": 28446,
     "uuid": tuic_uuid, "password": tuic_password, "congestion_control": "cubic",
     "tls": tls_client(), "bind_interface": "gre1", "inet4_bind_address": "198.18.0.1"},
    {"type": "block", "tag": "gre-block"},
]
client = {
    "log": {"level": "warn"},
    "inbounds": [{"type": "socks", "tag": tag, "listen": "127.0.0.1", "listen_port": port}
                 for tag, port in client_inbounds],
    "outbounds": client_outbounds,
    "route": {"rules": [{"inbound": [tag], "action": "route", "outbound": out}
                        for tag, out in [("socks-ss", "out-ss"), ("socks-vless", "out-vless"),
                                         ("socks-hy2", "out-hy2"), ("socks-tuic", "out-tuic")]],
              "final": "gre-block"},
}

json.dump(server, open(server_path, "w", encoding="utf-8"), indent=2)
json.dump(client, open(client_path, "w", encoding="utf-8"), indent=2)
PY

python3 - "$server_config" "$client_config" "$server_cert" <<'PY'
import json
import sys

server_path, client_path, cert_path = sys.argv[1:]
server = json.load(open(server_path, encoding="utf-8"))
client = json.load(open(client_path, encoding="utf-8"))
cert = open(cert_path, encoding="ascii").read().strip().splitlines()
new_protocols = {"vless", "hysteria2", "tuic"}

def fail(message):
    raise SystemExit(message)

client_types = {x["type"] for x in client["outbounds"]}
if "direct" in client_types or client["route"].get("final") != "gre-block":
    fail("client has a Direct fallback")
if not any(x.get("type") == "block" and x.get("tag") == "gre-block" for x in client["outbounds"]):
    fail("client block final is missing")
server_egress = next((x for x in server["outbounds"] if x.get("tag") == "gre-egress"), None)
if not server_egress or server_egress.get("type") != "direct" or server_egress.get("bind_interface") != "gre1":
    fail("server egress is not explicitly bound to GRE")
for config in (server, client):
    for item in config["inbounds"] + config["outbounds"]:
        if item.get("type") in new_protocols:
            tls = item.get("tls")
            if not tls or tls.get("enabled") is not True or tls.get("insecure") is True:
                fail("new GRE protocol is not TLS-pinned")
            if "reality" in tls or "flow" in item:
                fail("new GRE protocol contains REALITY or VLESS flow")
            if tls.get("certificate") != cert:
                fail("new GRE protocol does not pin the exact synthetic certificate")
        if config is client and item.get("type") in {"shadowsocks", "vless", "hysteria2", "tuic"}:
            if item.get("bind_interface") != "gre1" or item.get("inet4_bind_address") != "198.18.0.1":
                fail("client GRE outbound is not bound to gre1/198.18.0.1")
        if item.get("type") == "hysteria2":
            obfs = item.get("obfs")
            if not obfs or obfs.get("type") != "salamander" or not obfs.get("password"):
                fail("Hysteria2 salamander obfs is missing")
if any(item.get("type") == "direct" for item in client["outbounds"]):
    fail("client Direct fallback is present")
print("GRE_MULTI_PROTOCOL_CONFIG_POLICY=PASS")
PY

"$SINGBOX_BIN" check -c "$server_config" >"$tmp/check-server.log" 2>&1 || die 'sing-box rejected the multi-protocol server config'
"$SINGBOX_BIN" check -c "$client_config" >"$tmp/check-client.log" 2>&1 || die 'sing-box rejected the multi-protocol client config'

cat >"$tmp/echo.py" <<PY
import socket
marker = b"$MARKER"
with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as listener:
    listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    listener.bind(("$INNER_B", $ECHO_PORT))
    listener.listen(8)
    while True:
        conn, _ = listener.accept()
        with conn:
            conn.settimeout(2)
            request = conn.recv(4096)
            if request.startswith(b"GET "):
                body = marker
                response = (b"HTTP/1.1 200 OK\\r\\nContent-Length: " + str(len(body)).encode() +
                            b"\\r\\nConnection: close\\r\\n\\r\\n" + body)
            else:
                response = b"HTTP/1.1 400 Bad Request\\r\\nContent-Length: 0\\r\\n\\r\\n"
            conn.sendall(response)
PY

ip netns exec "$NETNS_B" python3 "$tmp/echo.py" >"$echo_log" 2>&1 &
echo_pid=$!
ip netns exec "$NETNS_B" "$SINGBOX_BIN" run -c "$server_config" >"$server_log" 2>&1 &
server_pid=$!
ip netns exec "$NETNS_A" "$SINGBOX_BIN" run -c "$client_config" >"$client_log" 2>&1 &
client_pid=$!

wait_for_alive() {
  kill -0 "$echo_pid" 2>/dev/null || die 'synthetic echo process exited'
  kill -0 "$server_pid" 2>/dev/null || die 'multi-protocol GRE server sing-box exited'
  kill -0 "$client_pid" 2>/dev/null || die 'multi-protocol GRE client sing-box exited'
}

probe() {
  local name=$1 port=$2
  ip netns exec "$NETNS_A" true >/dev/null 2>&1 || die 'A namespace exec failed before curl'
  ip netns exec "$NETNS_A" curl --version >/dev/null 2>&1 || die 'curl is not executable inside A namespace'
  wait_for_alive
  ip netns exec "$NETNS_A" curl --silent --show-error --fail --max-time 2 \
    --noproxy '' --socks5-hostname "127.0.0.1:$port" \
    "http://$INNER_B:$ECHO_PORT/" 2>>"$tmp/$name-curl.log"
}

assert_socks_listener() {
  local name=$1 port=$2
  if ! ip netns exec "$NETNS_A" python3 - "$port" <<'PY'
import socket
import sys

with socket.create_connection(("127.0.0.1", int(sys.argv[1])), timeout=1):
    pass
PY
  then
    die "$name SOCKS listener is not accepting TCP"
  fi
}

expect_probe_fail() {
  local name=$1 port=$2
  local rc
  wait_for_alive
  assert_socks_listener "$name-before" "$port"
  set +e
  probe "$name" "$port" >/dev/null
  rc=$?
  set -e
  wait_for_alive
  assert_socks_listener "$name-after" "$port"
  case "$rc" in
    5|6|7|28|35|52|55|56|97) ;;
    0) die "$name crossed GRE while the tunnel was intentionally unavailable (Direct bypass)" ;;
    *) die "$name returned unexpected curl execution/status code $rc" ;;
  esac
}

wait_ready() {
  local ready=0
  for _ in {1..60}; do
    wait_for_alive
    ready=1
    for pair in 'ss 28080' 'vless 28081' 'hy2 28082' 'tuic 28083'; do
      set -- $pair
      if ! body=$(probe "$1" "$2"); then
        ready=0
        break
      fi
      [[ "$body" == "$MARKER" ]] || die "$1 marker mismatch"
    done
    [[ "$ready" -eq 1 ]] && return 0
    sleep 0.2
  done
  die 'one or more GRE multi-protocol links did not become ready'
}

wait_ready
ip netns exec "$NETNS_A" ip link set dev "$GRE_DEV" down
gre_down=1
for pair in 'ss 28080' 'vless 28081' 'hy2 28082' 'tuic 28083'; do
  set -- $pair
  expect_probe_fail "$1-loss" "$2"
done
ip netns exec "$NETNS_A" ip link set dev "$GRE_DEV" up
gre_down=0
wait_ready

ip netns exec "$NETNS_A" iptables -w -I INPUT -p 47 -j DROP
proto47_a=1
ip netns exec "$NETNS_B" iptables -w -I INPUT -p 47 -j DROP
proto47_b=1
ip netns exec "$NETNS_A" ping -n -c 1 -W 1 -M do -s 32 "$OUTER_B" >/dev/null || die 'A underlay failed while protocol 47 was dropped'
ip netns exec "$NETNS_B" ping -n -c 1 -W 1 -M do -s 32 "$OUTER_A" >/dev/null || die 'B underlay failed while protocol 47 was dropped'
for pair in 'ss 28080' 'vless 28081' 'hy2 28082' 'tuic 28083'; do
  set -- $pair
  expect_probe_fail "$1-protocol47" "$2"
done
ip netns exec "$NETNS_A" iptables -w -D INPUT -p 47 -j DROP
proto47_a=0
ip netns exec "$NETNS_B" iptables -w -D INPUT -p 47 -j DROP
proto47_b=0
wait_ready

printf 'TLS_CERT_PIN_SHA256=%s\n' "$tls_pin"
printf '%s\n' 'PASS GRE SS2022/VLESS-TLS/Hysteria2-TLS/TUIC-TLS crossed the isolated GRE pair; no Direct fallback; loss/recovery verified'
