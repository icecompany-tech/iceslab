#!/usr/bin/env bash
# Isolated AWG port preparation only. No forwarding, NAT or host sockets.
set -euo pipefail
umask 077

blocked() { echo "BLOCKED: $1" >&2; exit 77; }
[[ $(id -u) != 0 ]] || blocked "run as an unprivileged user"
for tool in go python3 unshare stat; do
  command -v "$tool" >/dev/null || blocked "$tool is required"
done

cd "$(dirname "$0")/../../apps/node"
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
tmp=$(mktemp -d)
trap 'rm -f -- "$tmp/prepare.test" "$tmp/report"; rmdir -- "$tmp"' EXIT

go test -buildvcs=false -mod=readonly -c -o "$tmp/prepare.test" ./internal/awgports
unshare -Urn true || blocked "user and network namespaces unavailable"
ICESLAB_AWGPORTS_PARENT_NET=$(stat -Lc %i /proc/self/ns/net)
ICESLAB_AWGPORTS_PARENT_USER=$(stat -Lc %i /proc/self/ns/user)
export ICESLAB_AWGPORTS_PARENT_NET ICESLAB_AWGPORTS_PARENT_USER
export ICESLAB_AWGPORTS_PREPARE_SMOKE=1

unshare -Urn -- "$tmp/prepare.test" -test.v -test.count=1 -test.timeout=25s \
  -test.run '^TestPrepareAWGPortIsolatedSockets$' >"$tmp/report" 2>&1 || {
  echo "FAIL AWG isolated preparation process" >&2
  grep -Eo '[[:alnum:]_]+\.go:[0-9]+' "$tmp/report" | sort -u | head -8 >&2 || true
  exit 1
}

python3 -I - "$tmp/report" <<'PY'
import collections
import pathlib
import re
import sys

parent = "TestPrepareAWGPortIsolatedSockets"
children = (
    "UDP_matching_IP", "UDP_other_IP", "UDP_wildcard",
    "TCP_LISTEN", "TCP_bound_inactive", "UDP_same_binding_after_close",
)
expected = collections.Counter([parent, *(parent + "/" + name for name in children)])
report = pathlib.Path(sys.argv[1]).read_text()
ran = collections.Counter(re.findall(r"^=== RUN +([^\s]+)$", report, re.M))
ended = re.findall(r"^ *--- (PASS|SKIP|FAIL): (\S+) ", report, re.M)
if ran != expected or collections.Counter(name for _, name in ended) != expected or not report.endswith("PASS\n"):
    raise SystemExit("FAIL incomplete or repeated AWG prepare probe")
missing = [(result, name) for result, name in ended if result != "PASS"]
if missing:
    for result, name in missing:
        print(result, name, file=sys.stderr)
    if "BLOCKED: kernel TCP_BOUND_INACTIVE support is unavailable" in report:
        print("BLOCKED: kernel TCP_BOUND_INACTIVE support is unavailable", file=sys.stderr)
    raise SystemExit(f"FAIL AWG prepare: {len(children) - len(missing)}/{len(children)} subtests passed")
print(f"PASS all {len(children)} isolated AWG preparation subtests")
PY
