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
: "${SINGBOX_BIN:?SINGBOX_BIN must contain the absolute sing-box path}"
NETNS_A=$1
NETNS_B=$2

case "$SINGBOX_BIN" in
  /*) ;;
  *) die 'SINGBOX_BIN must be an absolute path' ;;
esac
[[ -f "$SINGBOX_BIN" && -x "$SINGBOX_BIN" && ! -L "$SINGBOX_BIN" ]] ||
  die 'SINGBOX_BIN must be a regular executable, not a symlink'

case "$NETNS_A" in
  ''|*[!A-Za-z0-9_.-]*) die 'invalid first network namespace name' ;;
esac
case "$NETNS_B" in
  ''|*[!A-Za-z0-9_.-]*) die 'invalid second network namespace name' ;;
esac
[[ "$NETNS_A" != "$NETNS_B" ]] || die 'network namespace names must differ'

for command_name in ip curl python3 mktemp grep sed sleep ping iptables; do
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
SS_PORT=28443
SOCKS_PORT=28080
ECHO_PORT=28090
MARKER='GRE_SINGBOX_R1_MARKER'
USER_ID='00000000-0000-4000-8000-000000000006'

tmp=$(mktemp -d "${TMPDIR:-/tmp}/gre-singbox.XXXXXX")
chmod 700 "$tmp"
server_config="$tmp/server.json"
client_config="$tmp/client.json"
echo_script="$tmp/echo.py"
server_log="$tmp/server.log"
client_log="$tmp/client.log"
echo_log="$tmp/echo.log"
server_pid=''
client_pid=''
echo_pid=''
gre_down=0
proto47_a=0
proto47_b=0

cleanup() {
  if [[ "$gre_down" -eq 1 ]]; then
    ip netns exec "$NETNS_A" ip link set dev "$GRE_DEV" up >/dev/null 2>&1 || :
  fi
  if [[ "$proto47_a" -eq 1 ]]; then
    ip netns exec "$NETNS_A" iptables -w -D INPUT -p 47 -j DROP >/dev/null 2>&1 || :
  fi
  if [[ "$proto47_b" -eq 1 ]]; then
    ip netns exec "$NETNS_B" iptables -w -D INPUT -p 47 -j DROP >/dev/null 2>&1 || :
  fi
  if [[ -n "$client_pid" ]]; then kill "$client_pid" 2>/dev/null || :; fi
  if [[ -n "$server_pid" ]]; then kill "$server_pid" 2>/dev/null || :; fi
  if [[ -n "$echo_pid" ]]; then kill "$echo_pid" 2>/dev/null || :; fi
  if [[ -n "$client_pid" ]]; then wait "$client_pid" 2>/dev/null || :; fi
  if [[ -n "$server_pid" ]]; then wait "$server_pid" 2>/dev/null || :; fi
  if [[ -n "$echo_pid" ]]; then wait "$echo_pid" 2>/dev/null || :; fi
  rm -rf -- "$tmp"
}
trap cleanup EXIT

route_a=$(ip netns exec "$NETNS_A" ip -4 route get "$INNER_B") || die 'A cannot route to the GRE peer'
route_b=$(ip netns exec "$NETNS_B" ip -4 route get "$INNER_A") || die 'B cannot route to the GRE peer'
grep -Eq 'dev[[:space:]]+gre1([[:space:]]|$)' <<<"$route_a" || die 'A route does not use gre1'
grep -Eq 'dev[[:space:]]+gre1([[:space:]]|$)' <<<"$route_b" || die 'B route does not use gre1'
grep -Eq 'src[[:space:]]+198\.18\.0\.1([[:space:]]|$)' <<<"$route_a" || die 'A route has an unexpected source'
grep -Eq 'src[[:space:]]+198\.18\.0\.2([[:space:]]|$)' <<<"$route_b" || die 'B route has an unexpected source'
tunnel_a=$(ip netns exec "$NETNS_A" ip tunnel show "$GRE_DEV") || die 'A has no gre1'
tunnel_b=$(ip netns exec "$NETNS_B" ip tunnel show "$GRE_DEV") || die 'B has no gre1'
grep -Fq "remote $OUTER_B local $OUTER_A" <<<"$tunnel_a" || die 'A gre1 has unexpected endpoints'
grep -Fq "remote $OUTER_A local $OUTER_B" <<<"$tunnel_b" || die 'B gre1 has unexpected endpoints'

default_a=$(ip netns exec "$NETNS_A" ip -4 route show default)
default_b=$(ip netns exec "$NETNS_B" ip -4 route show default)
[[ -z "$default_a" && -z "$default_b" ]] || die 'GRE namespaces must not have a default route'

ping_outer() {
  local namespace=$1
  local destination=$2
  ip netns exec "$namespace" ping -n -c 1 -W 1 -M do -s 32 "$destination" >/dev/null 2>&1 ||
    die "outer veth ping failed from $namespace to $destination"
}

ping_outer "$NETNS_A" "$OUTER_B"
ping_outer "$NETNS_B" "$OUTER_A"

server_psk=$(python3 - <<'PY'
import base64, secrets
print(base64.b64encode(secrets.token_bytes(32)).decode())
PY
)
user_psk=$(python3 - "$USER_ID" <<'PY'
import base64, hashlib, sys
print(base64.b64encode(hashlib.sha256((sys.argv[1] + ':ss').encode()).digest()[:32]).decode())
PY
)
python3 - "$server_psk" "$user_psk" <<'PY'
import base64, sys
server, user = (base64.b64decode(value, validate=True) for value in sys.argv[1:])
if len(server) != 32 or len(user) != 32 or server == user:
    raise SystemExit("SS2022 keys must be distinct 32-byte values")
PY

cat >"$server_config" <<EOF
{
  "log": {"level": "warn"},
  "inbounds": [{
    "type": "shadowsocks",
    "tag": "gre-ss-in",
    "listen": "$INNER_B",
    "listen_port": $SS_PORT,
    "method": "2022-blake3-aes-256-gcm",
    "password": "$server_psk",
    "users": [{"name": "gre-r1-smoke-user", "password": "$user_psk"}]
  }],
  "outbounds": [{
    "type": "direct",
    "tag": "gre-direct",
    "bind_interface": "$GRE_DEV"
  }]
}
EOF

cat >"$client_config" <<EOF
{
  "log": {"level": "warn"},
  "inbounds": [{
    "type": "socks",
    "tag": "gre-socks",
    "listen": "127.0.0.1",
    "listen_port": $SOCKS_PORT
  }],
  "outbounds": [{
    "type": "shadowsocks",
    "tag": "gre-ss-out",
    "server": "$INNER_B",
    "server_port": $SS_PORT,
    "method": "2022-blake3-aes-256-gcm",
    "password": "$server_psk:$user_psk",
    "bind_interface": "$GRE_DEV"
  }],
  "route": {"final": "gre-ss-out"}
}
EOF

cat >"$echo_script" <<PY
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
                response = (b"HTTP/1.1 200 OK\\r\\nContent-Length: " +
                            str(len(body)).encode() +
                            b"\\r\\nConnection: close\\r\\n\\r\\n" + body)
            else:
                response = b"HTTP/1.1 400 Bad Request\\r\\nContent-Length: 0\\r\\n\\r\\n"
            conn.sendall(response)
PY

"$SINGBOX_BIN" check -c "$server_config" >"$tmp/check-server.log" 2>&1 || die 'sing-box rejected the GRE server config'
"$SINGBOX_BIN" check -c "$client_config" >"$tmp/check-client.log" 2>&1 || die 'sing-box rejected the GRE client config'

ip netns exec "$NETNS_B" python3 "$echo_script" >"$echo_log" 2>&1 &
echo_pid=$!
ip netns exec "$NETNS_B" "$SINGBOX_BIN" run -c "$server_config" >"$server_log" 2>&1 &
server_pid=$!
ip netns exec "$NETNS_A" "$SINGBOX_BIN" run -c "$client_config" >"$client_log" 2>&1 &
client_pid=$!

wait_for_alive() {
  kill -0 "$echo_pid" 2>/dev/null || die 'the synthetic echo process exited'
  kill -0 "$server_pid" 2>/dev/null || die 'the GRE server sing-box process exited'
  kill -0 "$client_pid" 2>/dev/null || die 'the GRE client sing-box process exited'
}

body=''
ready=0
for _ in {1..50}; do
  wait_for_alive
  body=$(ip netns exec "$NETNS_A" curl --silent --show-error --fail --max-time 1 \
    --noproxy '' --socks5-hostname "127.0.0.1:$SOCKS_PORT" \
    "http://$INNER_B:$ECHO_PORT/" 2>>"$tmp/client-curl.log" || :)
  if [[ "$body" == "$MARKER" ]]; then
    ready=1
    break
  fi
  sleep 0.2
done
[[ "$ready" -eq 1 ]] || die 'the SS2022 SOCKS request did not cross GRE'

ip netns exec "$NETNS_A" ip link set dev "$GRE_DEV" down
gre_down=1
wait_for_alive
if body=$(ip netns exec "$NETNS_A" curl --silent --show-error --fail --max-time 1 \
  --noproxy '' --socks5-hostname "127.0.0.1:$SOCKS_PORT" \
  "http://$INNER_B:$ECHO_PORT/" 2>"$tmp/loss-curl.log"); then
  die 'the SOCKS request succeeded while gre1 was down (Direct bypass)'
fi
wait_for_alive

ip netns exec "$NETNS_A" ip link set dev "$GRE_DEV" up
gre_down=0
recovered=0
for _ in {1..50}; do
  wait_for_alive
  body=$(ip netns exec "$NETNS_A" curl --silent --show-error --fail --max-time 1 \
    --noproxy '' --socks5-hostname "127.0.0.1:$SOCKS_PORT" \
    "http://$INNER_B:$ECHO_PORT/" 2>>"$tmp/recovery-curl.log" || :)
  if [[ "$body" == "$MARKER" ]]; then
    recovered=1
    break
  fi
  sleep 0.2
done
[[ "$recovered" -eq 1 ]] || die 'the SS2022 SOCKS request did not recover after gre1 returned'

ip netns exec "$NETNS_A" iptables -w -I INPUT -p 47 -j DROP
proto47_a=1
ip netns exec "$NETNS_B" iptables -w -I INPUT -p 47 -j DROP
proto47_b=1
ping_outer "$NETNS_A" "$OUTER_B"
ping_outer "$NETNS_B" "$OUTER_A"
wait_for_alive
if body=$(ip netns exec "$NETNS_A" curl --silent --show-error --fail --max-time 1 \
  --noproxy '' --socks5-hostname "127.0.0.1:$SOCKS_PORT" \
  "http://$INNER_B:$ECHO_PORT/" 2>"$tmp/protocol47-curl.log"); then
  die 'the SOCKS request succeeded while protocol 47 was blocked'
fi
wait_for_alive

ip netns exec "$NETNS_A" iptables -w -D INPUT -p 47 -j DROP
proto47_a=0
ip netns exec "$NETNS_B" iptables -w -D INPUT -p 47 -j DROP
proto47_b=0
ping_outer "$NETNS_A" "$OUTER_B"
ping_outer "$NETNS_B" "$OUTER_A"
recovered=0
for _ in {1..50}; do
  wait_for_alive
  body=$(ip netns exec "$NETNS_A" curl --silent --show-error --fail --max-time 1 \
    --noproxy '' --socks5-hostname "127.0.0.1:$SOCKS_PORT" \
    "http://$INNER_B:$ECHO_PORT/" 2>>"$tmp/protocol47-recovery-curl.log" || :)
  if [[ "$body" == "$MARKER" ]]; then
    recovered=1
    break
  fi
  sleep 0.2
done
[[ "$recovered" -eq 1 ]] || die 'the SS2022 SOCKS request did not recover after protocol 47 returned'

printf '%s\n' 'PASS sing-box SS2022 crossed GRE, refused loss with live processes, and recovered'
