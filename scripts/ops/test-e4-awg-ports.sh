#!/usr/bin/env bash
# Socket visibility only. No forwarding, NAT or host sockets.
set -euo pipefail
umask 077
blocked() { echo "BLOCKED: $1" >&2; exit 77; }
[[ $(id -u) != 0 ]] || blocked "run as an unprivileged user"
for tool in go python3 unshare stat; do
  command -v "$tool" >/dev/null || blocked "$tool is required"
done
cd "$(dirname "$0")/../../apps/node"
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off
tmp=$(mktemp -d)
trap 'rm -f -- "$tmp/ports.test" "$tmp/report"; rmdir -- "$tmp"' EXIT
go test -buildvcs=false -mod=readonly -c -o "$tmp/ports.test" ./internal/awgports
unshare -Urn true || blocked "user and network namespaces unavailable"
ICESLAB_AWGPORTS_PARENT_NET=$(stat -Lc %i /proc/self/ns/net)
ICESLAB_AWGPORTS_PARENT_USER=$(stat -Lc %i /proc/self/ns/user)
export ICESLAB_AWGPORTS_PARENT_NET ICESLAB_AWGPORTS_PARENT_USER
export ICESLAB_AWGPORTS_SMOKE=1
unshare -Urn -- "$tmp/ports.test" -test.v -test.count=1 -test.timeout=25s \
  -test.run '^TestAWGPortsIsolatedSmoke$' >"$tmp/report" || { cat "$tmp/report" >&2; exit 1; }
# A passing parent in the Go log does not mean the kernel supported every probe.
python3 -I - "$tmp/report" <<'PY'
import collections
import pathlib
import re
import sys

parent = "TestAWGPortsIsolatedSmoke"
children = (
    "UDP_matching_IPv4", "UDP_other_IPv4", "UDP_IPv4_wildcard",
    "UDP_dual-stack_wildcard", "UDP_IPv6-only_wildcard",
    "TCP_bound_before_listen", "TCP_listening",
)
expected = collections.Counter([parent, *(parent + "/" + name for name in children)])
report = pathlib.Path(sys.argv[1]).read_text()
ran = collections.Counter(re.findall(r"^=== RUN +([^\s]+)$", report, re.M))
ended = re.findall(r"^ *--- (PASS|SKIP|FAIL): (\S+) ", report, re.M)
if ran != expected or collections.Counter(name for _, name in ended) != expected or not report.endswith("PASS\n"):
    raise SystemExit("FAIL incomplete or repeated socket probe")
missing = [(result, name) for result, name in ended if result != "PASS"]
if missing == [("SKIP", parent + "/TCP_bound_before_listen")] and "BLOCKED: kernel TCP_BOUND_INACTIVE" in report:
    print("BLOCKED incomplete TCP visibility, six other probes passed", file=sys.stderr)
    raise SystemExit(77)
if missing:
    raise SystemExit("FAIL socket probe failed or skipped")
print("PASS all seven isolated socket probes")
PY
