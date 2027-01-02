#!/usr/bin/env bash
# N3: real Xray socket-option checks in a disposable user/network namespace.
set -euo pipefail
umask 077

[[ ${EUID:-1} != 0 ]] || { printf '%s\n' 'FAIL run as a non-root user' >&2; exit 2; }
launch=0
if (( $# )); then
  [[ $# == 1 && $1 == --launch ]] || { printf '%s\n' 'FAIL usage: no arguments or --launch' >&2; exit 2; }
  launch=1
fi

root=$(cd "$(dirname "$0")/../.." && pwd -P)
cd "$root/apps/node"
: "${LOCAL_XRAY_ZIP:?set LOCAL_XRAY_ZIP to the local Xray 26.3.27 archive}"
case "$LOCAL_XRAY_ZIP" in
  /*) ;;
  *) printf '%s\n' 'FAIL LOCAL_XRAY_ZIP must be an absolute path' >&2; exit 2 ;;
esac
[[ -f "$LOCAL_XRAY_ZIP" && ! -L "$LOCAL_XRAY_ZIP" ]] || {
  printf '%s\n' 'FAIL LOCAL_XRAY_ZIP must be a regular non-symlink file' >&2
  exit 2
}

tmp=$(mktemp -d /tmp/iceslab-n3-xray-sockopt.XXXXXXXX)
chmod 700 "$tmp"
cleanup() {
  local rc=$?
  trap - EXIT
  rm -f -- "$tmp"/{xray,xray-sockopt.test,report,compile.log}
  rmdir -- "$tmp" || rc=1
  exit "$rc"
}
trap cleanup EXIT

archive_sha=$(sha256sum "$LOCAL_XRAY_ZIP" | awk '{print $1}')
[[ "$archive_sha" == 23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae ]] || {
  printf '%s\n' 'FAIL unexpected Xray archive' >&2
  exit 1
}
if ! python3 -I - "$LOCAL_XRAY_ZIP" "$tmp/xray" <<'PY'
from hashlib import sha256
from pathlib import Path
from sys import argv
from zipfile import ZipFile

archive, output = map(Path, argv[1:])
with ZipFile(archive) as zf:
    info = zf.getinfo("xray")
    if info.filename != "xray" or info.is_dir():
        raise SystemExit(1)
    data = zf.read(info)
if sha256(data).hexdigest() != "8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed":
    raise SystemExit(1)
output.write_bytes(data)
PY
then
  printf '%s\n' 'FAIL unexpected Xray 26.3.27 binary' >&2
  exit 1
fi
chmod 0700 "$tmp/xray"
[[ -x "$tmp/xray" && ! -L "$tmp/xray" ]] || { printf '%s\n' 'FAIL extracted Xray binary' >&2; exit 1; }

if ! GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  GOFLAGS= GOPRIVATE= GONOPROXY= GONOSUMDB= GOVCS='*:off' \
  go test -race -mod=readonly -buildvcs=false -c -o "$tmp/xray-sockopt.test" ./internal/core/xray \
  >"$tmp/compile.log" 2>&1; then
  printf '%s\n' 'FAIL compile apps/node/internal/core/xray' >&2
  exit 1
fi
[[ -x "$tmp/xray-sockopt.test" && ! -L "$tmp/xray-sockopt.test" ]] || {
  printf '%s\n' 'FAIL missing compiled xray test binary' >&2
  exit 1
}

parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
[[ $parent_user =~ ^user:\[[0-9]+\]$ && $parent_net =~ ^net:\[[0-9]+\]$ ]] || {
  printf '%s\n' 'FAIL cannot identify parent namespaces' >&2
  exit 1
}

env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME="$tmp" \
  unshare --user --map-root-user --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  /bin/bash -euo pipefail -s -- "$parent_user" "$parent_net" \
    "$tmp/xray-sockopt.test" "$tmp/xray" \
    8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed \
    "$launch" "$tmp/report" <<'INNER'
parent_user=$1
parent_net=$2
test_bin=$3
xray_bin=$4
xray_sha=$5
launch=$6
report=$7

active_user=$(readlink /proc/self/ns/user)
active_net=$(readlink /proc/self/ns/net)
[[ $active_user != "$parent_user" && $active_net != "$parent_net" ]] || {
  printf '%s\n' 'FAIL namespace is not distinct from parent' >&2
  exit 1
}
[[ $active_user =~ ^user:\[[0-9]+\]$ && $active_net =~ ^net:\[[0-9]+\]$ ]] || {
  printf '%s\n' 'FAIL child namespace identity' >&2
  exit 1
}
mapfile -t uid_map < /proc/self/uid_map
[[ ${#uid_map[@]} == 1 ]] || { printf '%s\n' 'FAIL uid map shape' >&2; exit 1; }
read -r uid_start uid_parent uid_count <<< "${uid_map[0]}"
[[ $uid_start == 0 && $uid_parent != 0 && $uid_count == 1 && $(id -u) == 0 ]] || {
  printf '%s\n' 'FAIL user namespace mapping' >&2
  exit 1
}

ifaces_raw=$(/usr/sbin/ip -o link show)
ifaces=()
while IFS= read -r iface_line; do
  iface_name=${iface_line#*: }
  iface_name=${iface_name%%:*}
  iface_name=${iface_name%%@*}
  ifaces+=("$iface_name")
done <<< "$ifaces_raw"
[[ ${#ifaces[@]} == 1 && ${ifaces[0]} == lo ]] || {
  printf '%s\n' 'FAIL network namespace has more than loopback' >&2
  exit 1
}
ipv4_defaults=$(/usr/sbin/ip -4 route show table all default)
ipv6_defaults=$(/usr/sbin/ip -6 route show table all default)
[[ -z $ipv4_defaults && -z $ipv6_defaults ]] || {
  printf '%s\n' 'FAIL default route present before loopback setup' >&2
  exit 1
}
/usr/sbin/ip link set lo up
after_ifaces_raw=$(/usr/sbin/ip -o link show)
after_ifaces=()
while IFS= read -r iface_line; do
  iface_name=${iface_line#*: }
  iface_name=${iface_name%%:*}
  iface_name=${iface_name%%@*}
  after_ifaces+=("$iface_name")
done <<< "$after_ifaces_raw"
after_lo=$(/usr/sbin/ip -o link show dev lo)
after_ipv4_defaults=$(/usr/sbin/ip -4 route show table all default)
after_ipv6_defaults=$(/usr/sbin/ip -6 route show table all default)
[[ ${#after_ifaces[@]} == 1 && ${after_ifaces[0]} == lo &&
   -n $after_lo && $after_lo == *UP* &&
   -z $after_ipv4_defaults && -z $after_ipv6_defaults ]] || {
  printf '%s\n' 'FAIL loopback setup or route verification' >&2
  exit 1
}

export ICESLAB_XHTTP_LIVE=1
export ICESLAB_XHTTP_PARENT_USER_NS="$parent_user"
export ICESLAB_XHTTP_PARENT_NET_NS="$parent_net"
export ICESLAB_XHTTP_XRAY_SHA256="$xray_sha"
export ICESLAB_SOCKOPT_NETNS=1
export XRAY_BIN="$xray_bin"

status=0
if (( launch )); then
  run_pattern='^TestLiveSockoptLaunchRefusal$'
else
  run_pattern='^(TestLiveSockoptBinding|TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions|TestLiveADeadConnectionClosesByTheSocketOptions)$'
fi
"$test_bin" -test.v -test.count=1 -test.timeout=120s \
  -test.run "$run_pattern" \
  >"$report" 2>&1 || status=$?

python3 -I - "$report" "$status" "$launch" <<'PY'
from collections import Counter
from decimal import Decimal
from pathlib import Path
import re
import sys

path, raw_status, raw_launch = sys.argv[1:]
status = int(raw_status)
launch = raw_launch == "1"
top = {
    "TestLiveSockoptLaunchRefusal",
}
children = {
    "TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions/tcpUserTimeout",
    "TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions/tcpKeepAliveIdle",
    "TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions/tcpKeepAliveInterval",
    "TestLiveADeadConnectionClosesByTheSocketOptions/tcpUserTimeout_closes_a_connection_with_data_in_flight",
    "TestLiveADeadConnectionClosesByTheSocketOptions/without_tcpUserTimeout_it_stays",
    "TestLiveADeadConnectionClosesByTheSocketOptions/keepalive_closes_an_idle_connection",
    "TestLiveADeadConnectionClosesByTheSocketOptions/without_keepalive_an_idle_connection_stays",
} if not launch else set()
if not launch:
    top = {
        "TestLiveSockoptBinding",
        "TestLiveXHTTPKeepsWorkingAfterRefusedSocketOptions",
        "TestLiveADeadConnectionClosesByTheSocketOptions",
    }
runs = Counter()
passes = Counter()
failed = []
locations = set()
closed_times = {}
current_test = None
bad = False
allowed_locations = {
    "sockopt_batch_linux_test.go",
    "sockopt_binding_linux_test.go",
    "sockopt_launch_linux_test.go",
    "sockopt_live_test.go",
    "xhttp_live_test.go",
}
location_re = re.compile(r"(?:[A-Za-z0-9_.-]+[/\\])*([A-Za-z0-9_.-]+\.go):([0-9]+)")
closed_re = re.compile(
    r"closed ([0-9]+(?:\.[0-9]+)?)(ns|us|µs|ms|s|m) after the peer died"
)
timed_tests = {
    "TestLiveADeadConnectionClosesByTheSocketOptions/tcpUserTimeout_closes_a_connection_with_data_in_flight":
        (1_000_000_000, 15_000_000_000, "tcpUserTimeout"),
    "TestLiveADeadConnectionClosesByTheSocketOptions/keepalive_closes_an_idle_connection":
        (0, 20_000_000_000, "keepalive"),
}
unit_ns = {
    "ns": Decimal("1"),
    "us": Decimal("1000"),
    "µs": Decimal("1000"),
    "ms": Decimal("1000000"),
    "s": Decimal("1000000000"),
    "m": Decimal("60000000000"),
}
for line in Path(path).read_text(encoding="utf-8", errors="replace").splitlines():
    if re.search(r"(?:SKIP|FAIL)", line):
        bad = True
    for match in location_re.finditer(line):
        if match.group(1) in allowed_locations:
            locations.add(f"{match.group(1)}:{match.group(2)}")
    match = re.match(r"^=== RUN\s+(\S+)$", line)
    if match:
        current_test = match.group(1)
        runs[current_test] += 1
    match = re.match(r"^\s*--- PASS:\s+(\S+)\s+\(([0-9.]+s)\)", line)
    if match:
        passes[match.group(1)] += 1
    match = re.match(r"^\s*--- FAIL:\s+(\S+)\s+\(", line)
    if match:
        failed.append(match.group(1))
    match = closed_re.search(line)
    if match and current_test in timed_tests:
        value, unit = match.groups()
        closed_times.setdefault(current_test, []).append((value + unit, int(Decimal(value) * unit_ns[unit])))
    if line.startswith("--- PASS:") or line.startswith("--- FAIL:"):
        current_test = None
expected = top | children
time_failure = False
if not launch:
    for test_name, (minimum, maximum, _) in timed_tests.items():
        values = closed_times.get(test_name, [])
        if len(values) != 1 or not (minimum <= values[0][1] < maximum):
            time_failure = True
if (status != 0 or bad or set(runs) != expected or set(passes) != expected or
        any(count != 1 for count in runs.values()) or
        any(count != 1 for count in passes.values()) or
        time_failure):
    print("FAIL N3 Xray sockopt verification", file=sys.stderr)
    print(f"status={status} run={len(runs)} pass={len(passes)} expected={len(expected)}", file=sys.stderr)
    known_failed = sorted(set(failed) & expected)
    if known_failed:
        print("failed_tests=" + ",".join(known_failed), file=sys.stderr)
    if failed and not known_failed:
        print("failed_tests=unknown", file=sys.stderr)
    if locations:
        print("locations=" + ",".join(sorted(locations)), file=sys.stderr)
    raise SystemExit(1)
if launch:
    print("PASS N3 Xray launch refusal: 1 test, 0 subtests")
else:
    rendered_times = []
    for test_name in timed_tests:
        rendered_times.append(closed_times[test_name][0][0])
    print("PASS N3 Xray sockopt: 3 tests, 7 subtests; closed_times=" + ",".join(rendered_times))
PY
INNER

if (( launch )); then
  printf '%s\n' 'PASS N3 Xray launch refusal runner'
else
  printf '%s\n' 'PASS N3 Xray sockopt runner'
fi
