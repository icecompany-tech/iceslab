#!/usr/bin/env bash
# T28.1: synthetic loopback transport measurement through the pinned Xray.
set -euo pipefail
umask 077

[[ ${EUID:-1} != 0 ]] || { printf '%s\n' 'FAIL stage=guard code=77' >&2; exit 77; }
http_mode=0
case $# in
  0) ;;
  1) [[ $1 == --http ]] || { printf '%s\n' 'FAIL stage=args code=2' >&2; exit 2; }; http_mode=1 ;;
  *) printf '%s\n' 'FAIL stage=args code=2' >&2; exit 2 ;;
esac

root=$(cd "$(dirname "$0")/../.." && pwd -P)
cd "$root/apps/node"
for tool in ip unshare setpriv python3 go sha256sum setsid mktemp find; do
  command -v "$tool" >/dev/null || { printf 'FAIL stage=tool code=77 tool=%s\n' "$tool" >&2; exit 77; }
done
[[ -x /usr/sbin/ip ]] || { printf '%s\n' 'FAIL stage=tool code=77' >&2; exit 77; }
for key in ${!PG@} ${!ICESLAB_@}; do unset "$key"; done
unset GOFLAGS GOENV
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off'

zip=${LOCAL_XRAY_ZIP:?set LOCAL_XRAY_ZIP to the pinned Linux amd64 Xray 26.3.27 archive}
case "$zip" in
  /*) ;;
  *) printf '%s\n' 'FAIL stage=xray-zip code=2' >&2; exit 2 ;;
esac
[[ -f "$zip" && ! -L "$zip" ]] || { printf '%s\n' 'FAIL stage=xray-zip code=2' >&2; exit 2; }
readonly EXPECTED_XRAY_ZIP_SHA=23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae
readonly EXPECTED_XRAY_BINARY_SHA=8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed
archive_sha=$(sha256sum "$zip" | awk '{print $1}')
[[ "$archive_sha" == "$EXPECTED_XRAY_ZIP_SHA" ]] || { printf '%s\n' 'FAIL stage=xray-zip code=1' >&2; exit 1; }

dir=$(mktemp -d /tmp/iceslab-t28-transport.XXXXXXXX)
chmod 700 "$dir"
mkdir -m 700 -- "$dir/tmp"
child=
cleanup() {
  local status=$?
  local cleanup_status=0
  local target entry
  trap - EXIT INT TERM
  trap '' INT TERM
  if [[ -n "$child" ]]; then
    kill -TERM -- "-$child" 2>/dev/null || kill -TERM "$child" 2>/dev/null || true
    for _ in {1..20}; do
      kill -0 -- "-$child" 2>/dev/null || break
      sleep 0.05
    done
    if kill -0 -- "-$child" 2>/dev/null; then
      kill -KILL -- "-$child" 2>/dev/null || true
      for _ in {1..20}; do
        kill -0 -- "-$child" 2>/dev/null || break
        sleep 0.05
      done
      kill -0 -- "-$child" 2>/dev/null && cleanup_status=1
    fi
    if (( cleanup_status == 0 )); then
      wait "$child" 2>/dev/null || true
    fi
  fi
  target="$dir/tmp"
  if [[ -L "$target" || ! -d "$target" ]]; then
    cleanup_status=1
  else
    while IFS= read -r -d '' entry; do
      if [[ -L "$entry" ]]; then
        cleanup_status=1
        rm -f -- "$entry" || true
      elif ! rm -rf -- "$entry"; then
        cleanup_status=1
      fi
    done < <(find -- "$target" -mindepth 1 -maxdepth 1 -print0)
    [[ -z "$(find -- "$target" -mindepth 1 -print -quit)" ]] || cleanup_status=1
    rmdir -- "$target" || cleanup_status=1
  fi
  for file in "$dir/node.test" "$dir/xray" "$dir/node.log" "$dir/compile.log"; do
    if [[ -L "$file" ]]; then
      cleanup_status=1
      rm -f -- "$file" || true
    elif [[ -e "$file" ]]; then
      rm -f -- "$file" || cleanup_status=1
    fi
    [[ ! -e "$file" && ! -L "$file" ]] || cleanup_status=1
  done
  if [[ -L "$dir" || ! -d "$dir" ]]; then
    cleanup_status=1
  else
    rmdir -- "$dir" || cleanup_status=1
  fi
  if (( status != 0 )); then
    exit "$status"
  fi
  if (( cleanup_status != 0 )); then
    printf '%s\n' 'FAIL stage=cleanup code=1' >&2
    exit 1
  fi
  if [[ -n ${metrics:-} ]]; then
    printf '%s\n' "$metrics"
  fi
  exit 0
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

if ! GOWORK=off go test -mod=readonly -buildvcs=false -c -o "$dir/node.test" ./internal/server >"$dir/compile.log" 2>&1; then
  printf '%s\n' 'FAIL stage=compile code=1' >&2
  grep -oE '[A-Za-z0-9_.-]+\.go:[0-9]+' "$dir/compile.log" | sort -u | head -20 >&2 || true
  exit 1
fi
[[ -x "$dir/node.test" && ! -L "$dir/node.test" ]] || { printf '%s\n' 'FAIL stage=compile code=1' >&2; exit 1; }

if ! python3 -I - "$zip" "$dir/xray" "$EXPECTED_XRAY_ZIP_SHA" "$EXPECTED_XRAY_BINARY_SHA" <<'PY'
import hashlib
import io
from pathlib import Path
import sys
import zipfile

archive, output, expected_archive, expected_binary = sys.argv[1:]
data = Path(archive).read_bytes()
if hashlib.sha256(data).hexdigest() != expected_archive:
    raise SystemExit(1)
with zipfile.ZipFile(io.BytesIO(data)) as bundle:
    info = bundle.getinfo("xray")
    if info.is_dir() or info.external_attr & 0o17000000000000:
        raise SystemExit(1)
    binary = bundle.read("xray")
if hashlib.sha256(binary).hexdigest() != expected_binary:
    raise SystemExit(1)
Path(output).write_bytes(binary)
PY
then
  printf '%s\n' 'FAIL stage=xray-extract code=1' >&2
  exit 1
fi
chmod 700 "$dir/xray"

parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
[[ $parent_user =~ ^user:\[[0-9]+\]$ && $parent_net =~ ^net:\[[0-9]+\]$ ]] || {
  printf '%s\n' 'FAIL stage=guard code=1' >&2
  exit 1
}

rc=0
runtime_env=(
  "HOME=$dir" "TMPDIR=$dir/tmp" "PATH=$PATH" "XRAY_BIN=$dir/xray"
  "ICESLAB_DIRECT_PRODUCT_PARENT_USER_NS=$parent_user"
  "ICESLAB_DIRECT_PRODUCT_PARENT_NET_NS=$parent_net"
  'ICESLAB_DIRECT_PRODUCT_LIVE=1' 'ICESLAB_T28_LIVE=1'
)
if (( http_mode )); then
  runtime_env+=( 'ICESLAB_T28_HTTP=1' )
fi
(
  cd "$root/apps/node/internal/server"
  exec setsid env -i "${runtime_env[@]}" \
    unshare -Urn --mount --propagation private --pid --fork --kill-child --mount-proc \
      /bin/bash -euo pipefail -s -- "$parent_user" "$parent_net" "$dir/node.test" <<'INNER'
parent_user=$1
parent_net=$2
test_bin=$3
[[ $(readlink /proc/self/ns/user) != "$parent_user" && $(readlink /proc/self/ns/net) != "$parent_net" ]] || {
  printf '%s\n' 'FAIL stage=namespace code=1' >&2
  exit 1
}
mapfile -t ifaces < <(/usr/sbin/ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//')
[[ ${#ifaces[@]} == 1 && ${ifaces[0]} == lo ]] || { printf '%s\n' 'FAIL stage=network code=1' >&2; exit 1; }
[[ -z $(/usr/sbin/ip -4 route show table all default) && -z $(/usr/sbin/ip -6 route show table all default) ]] || {
  printf '%s\n' 'FAIL stage=network code=1' >&2
  exit 1
}
/usr/sbin/ip link set lo up
exec setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
  "$test_bin" -test.v -test.count=1 -test.timeout=150s -test.run '^TestLiveT28Transport$'
INNER
) >"$dir/node.log" 2>&1 &
child=$!
wait "$child" || rc=$?
child=

metrics=$(python3 -I - "$dir/node.log" "$rc" "$http_mode" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys

path, raw_status, raw_http = sys.argv[1:]
status = int(raw_status)
http_mode = raw_http == "1"
expected_name = "TestLiveT28Transport"
tcp_expected = {("direct", "1"), ("direct", "4"), ("xray", "1"), ("xray", "4")}
udp_expected = {"direct", "xray"}
runs = Counter()
passes = Counter()
tcp = []
udp = []
mode_lines = []
locations = set()
bad = False
try:
    lines = Path(path).read_text(encoding="utf-8", errors="replace").splitlines()
except OSError:
    lines = []
    bad = True
for line_index, line in enumerate(lines):
    if re.search(r"(?:SKIP|FAIL)", line):
        bad = True
    locations.update(re.findall(r"(?:[A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]+\.go:[0-9]+", line))
    match = re.match(r"^\s*=== RUN\s+(\S+)$", line)
    if match:
        runs[match.group(1)] += 1
    match = re.match(r"^\s*--- PASS:\s+(\S+)\s+\([0-9.]+s\)", line)
    if match:
        passes[match.group(1)] += 1
    if line.startswith("T28 TCP "):
        match = re.fullmatch(
            r"T28 TCP path=(direct|xray) streams=(1|4) rounds=20 bytes=1048576 "
            r"median_Bps=([0-9]+) p95_first_us=([0-9]+) errors=0", line)
        if match:
            tcp.append((match.group(1), match.group(2), line))
            if int(match.group(3)) == 0:
                bad = True
        else:
            bad = True
    elif line.startswith("T28 MODE "):
        if line in {"T28 MODE http", "T28 MODE short"}:
            mode_lines.append((line.removeprefix("T28 MODE "), line_index))
        else:
            bad = True
    elif line.startswith("T28 UDP "):
        match = re.fullmatch(
            r"T28 UDP path=(direct|xray) sent=100 received=100 p50_us=([0-9]+) "
            r"p95_us=([0-9]+) jitter_us=([0-9]+) lost=0 duplicates=0", line)
        if match:
            udp.append((match.group(1), line))
            if int(match.group(2)) > int(match.group(3)):
                bad = True
        else:
            bad = True
    elif line.startswith("T28"):
        bad = True
tcp_keys = [(path, streams) for path, streams, _ in tcp]
udp_keys = [path for path, _ in udp]
expected_mode = "http" if http_mode else "short"
mode_ok = (len(mode_lines) == 1 and mode_lines[0][0] == expected_mode
           and mode_lines[0][1] > max((index for index, line in enumerate(lines)
                                      if line.startswith("T28 TCP ")), default=-1))
valid = (
    raw_http in {"0", "1"} and status == 0 and not bad and runs == Counter({expected_name: 1})
    and passes == Counter({expected_name: 1})
    and len(tcp) == 4 and Counter(tcp_keys) == Counter(tcp_expected)
    and len(udp) == 2 and Counter(udp_keys) == Counter(udp_expected)
    and mode_ok
)
if not valid:
    print("FAIL stage=verify code=1", file=sys.stderr)
    if locations:
        print("locations=" + ",".join(sorted(locations)), file=sys.stderr)
    raise SystemExit(1)
for _, _, line in tcp:
    print(line)
for _, line in udp:
    print(line)
print("PASS TestLiveT28Transport HTTP" if http_mode else "PASS TestLiveT28Transport")
PY
)
exit 0
