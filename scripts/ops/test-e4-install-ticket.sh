#!/usr/bin/env bash
# T25.2: panel-to-node core-install ticket exchange in a disposable namespace.
set -euo pipefail
umask 077

[[ ${EUID:-1} != 0 ]] || { printf '%s\n' 'FAIL run as a non-root user' >&2; exit 2; }
[[ $# == 0 ]] || { printf '%s\n' 'FAIL this runner accepts no arguments' >&2; exit 2; }

root=$(cd "$(dirname "$0")/../.." && pwd -P)
tmp=$(mktemp -d /tmp/iceslab-t25-install-ticket.XXXXXXXX)
chmod 700 "$tmp"
bridge="$tmp/bridge"
mkdir -m 700 -- "$bridge"
cleanup() {
  local rc=$?
  trap - EXIT
  rm -f -- "$bridge/tickets.json" "$tmp/panel.test" "$tmp/node.test" \
    "$tmp/panel.compile.log" "$tmp/node.compile.log" "$tmp/producer.report" "$tmp/consumer.report"
  rmdir -- "$bridge" || rc=1
  rmdir -- "$tmp" || rc=1
  exit "$rc"
}
trap cleanup EXIT

if ! (cd "$root/apps/panel" && GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go test -race -mod=readonly -buildvcs=false -c -o "$tmp/panel.test" ./internal/fleet/coreinstall \
  >"$tmp/panel.compile.log" 2>&1); then
  printf '%s\n' 'FAIL compile apps/panel/internal/fleet/coreinstall' >&2
  exit 1
fi
if ! (cd "$root/apps/node" && GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go test -race -mod=readonly -buildvcs=false -c -o "$tmp/node.test" ./internal/coreinstall \
  >"$tmp/node.compile.log" 2>&1); then
  printf '%s\n' 'FAIL compile apps/node/internal/coreinstall' >&2
  exit 1
fi
for binary in "$tmp/panel.test" "$tmp/node.test"; do
  [[ -x "$binary" && ! -L "$binary" ]] || { printf '%s\n' 'FAIL missing compiled coreinstall binary' >&2; exit 1; }
done

parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
[[ $parent_user =~ ^user:\[[0-9]+\]$ && $parent_net =~ ^net:\[[0-9]+\]$ ]] || {
  printf '%s\n' 'FAIL cannot identify parent namespaces' >&2
  exit 1
}

env -i PATH="$PATH" HOME="$tmp" TMPDIR="$tmp" \
  ICESLAB_T25_TICKET=1 ICESLAB_T25_TICKET_DIR="$bridge" \
  ICESLAB_T25_PARENT_USER="$parent_user" ICESLAB_T25_PARENT_NET="$parent_net" \
  unshare --user --map-root-user --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  /bin/bash -euo pipefail -s -- "$tmp/panel.test" "$tmp/node.test" "$tmp/producer.report" "$tmp/consumer.report" "$root" <<'INNER'
panel_test=$1
node_test=$2
producer_report=$3
consumer_report=$4
root=$5
parent_user=${ICESLAB_T25_PARENT_USER:?}
parent_net=${ICESLAB_T25_PARENT_NET:?}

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
mapfile -t ifaces < <(/usr/sbin/ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//')
[[ ${#ifaces[@]} == 1 && ${ifaces[0]} == lo ]] || {
  printf '%s\n' 'FAIL network namespace has more than loopback' >&2
  exit 1
}
[[ -z $(/usr/sbin/ip -4 route show table all default) &&
   -z $(/usr/sbin/ip -6 route show table all default) ]] || {
  printf '%s\n' 'FAIL default route present before loopback setup' >&2
  exit 1
}

verify_report() {
  python3 -I - "$1" "$2" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys

path, expected_name = sys.argv[1:]
expected = {expected_name}
runs = Counter()
passes = Counter()
failed = []
locations = set()
bad = False
for line in Path(path).read_text(encoding="utf-8", errors="replace").splitlines():
    if re.search(r"(?:SKIP|FAIL)", line):
        bad = True
    locations.update(re.findall(r"(?:[A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]+\.go:[0-9]+", line))
    match = re.match(r"^\s*=== RUN\s+(\S+)$", line)
    if match:
        runs[match.group(1)] += 1
    match = re.match(r"^\s*--- PASS:\s+(\S+)\s+\([0-9.]+s\)", line)
    if match:
        passes[match.group(1)] += 1
    match = re.match(r"^\s*--- FAIL:\s+(\S+)\s+\(", line)
    if match:
        failed.append(match.group(1))
if (bad or set(runs) != expected or set(passes) != expected or
        any(count != 1 for count in runs.values()) or
        any(count != 1 for count in passes.values())):
    print("FAIL T25 ticket verifier", file=sys.stderr)
    print(f"run={len(runs)} pass={len(passes)} expected=1", file=sys.stderr)
    if failed:
        print("failed_tests=" + ",".join(sorted(set(failed))), file=sys.stderr)
    if locations:
        print("locations=" + ",".join(sorted(locations)), file=sys.stderr)
    raise SystemExit(1)
print("PASS", expected_name)
PY
}

status=0
cd "$root/apps/panel"
"$panel_test" -test.v -test.count=1 -test.timeout=120s \
  -test.run '^TestCoreInstallTicketProducer$' >"$producer_report" 2>&1 || status=$?
(( status == 0 )) || { verify_report "$producer_report" TestCoreInstallTicketProducer; exit "$status"; }
verify_report "$producer_report" TestCoreInstallTicketProducer

[[ -d "$ICESLAB_T25_TICKET_DIR" && ! -L "$ICESLAB_T25_TICKET_DIR" ]] || {
  printf '%s\n' 'FAIL ticket directory' >&2
  exit 1
}
[[ $(stat -c '%a' "$ICESLAB_T25_TICKET_DIR") == 700 ]] || {
  printf '%s\n' 'FAIL ticket directory mode' >&2
  exit 1
}
[[ $(stat -c '%u' "$ICESLAB_T25_TICKET_DIR") == $(id -u) ]] || {
  printf '%s\n' 'FAIL ticket directory owner' >&2
  exit 1
}
mapfile -t entries < <(find "$ICESLAB_T25_TICKET_DIR" -mindepth 1 -maxdepth 1 -printf '%f\n' | sort)
[[ ${#entries[@]} == 1 && ${entries[0]} == tickets.json ]] || {
  printf '%s\n' 'FAIL ticket directory contents' >&2
  exit 1
}
[[ -f "$ICESLAB_T25_TICKET_DIR/tickets.json" && ! -L "$ICESLAB_T25_TICKET_DIR/tickets.json" ]] || {
  printf '%s\n' 'FAIL ticket file type' >&2
  exit 1
}
[[ $(stat -c '%a' "$ICESLAB_T25_TICKET_DIR/tickets.json") == 600 ]] || {
  printf '%s\n' 'FAIL ticket file mode' >&2
  exit 1
}
[[ $(stat -c '%u' "$ICESLAB_T25_TICKET_DIR/tickets.json") == $(id -u) ]] || {
  printf '%s\n' 'FAIL ticket file owner' >&2
  exit 1
}

status=0
cd "$root/apps/node"
"$node_test" -test.v -test.count=1 -test.timeout=120s \
  -test.run '^TestCoreInstallTicketConsumer$' >"$consumer_report" 2>&1 || status=$?
(( status == 0 )) || { verify_report "$consumer_report" TestCoreInstallTicketConsumer; exit "$status"; }
verify_report "$consumer_report" TestCoreInstallTicketConsumer
INNER

printf '%s\n' 'PASS T25 core-install ticket exchange'
