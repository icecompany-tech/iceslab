#!/usr/bin/env bash
# T25.1: core-install journal recovery in a disposable namespace.
set -euo pipefail
umask 077

[[ ${EUID:-1} != 0 ]] || { printf '%s\n' 'FAIL run as a non-root user' >&2; exit 2; }
[[ $# == 0 ]] || { printf '%s\n' 'FAIL this runner accepts no arguments' >&2; exit 2; }

root=$(cd "$(dirname "$0")/../.." && pwd -P)
cd "$root/apps/node"
tmp=$(mktemp -d /tmp/iceslab-t25-install-recovery.XXXXXXXX)
chmod 700 "$tmp"
cleanup() {
  local rc=$?
  trap - EXIT
  rm -f -- "$tmp/coreinstall.test" "$tmp/compile.log" "$tmp/report"
  rmdir -- "$tmp" || rc=1
  exit "$rc"
}
trap cleanup EXIT

if ! GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go test -race -mod=readonly -buildvcs=false -c -o "$tmp/coreinstall.test" ./internal/coreinstall \
  >"$tmp/compile.log" 2>&1; then
  printf '%s\n' 'FAIL compile apps/node/internal/coreinstall' >&2
  exit 1
fi
[[ -x "$tmp/coreinstall.test" && ! -L "$tmp/coreinstall.test" ]] || {
  printf '%s\n' 'FAIL missing compiled coreinstall test binary' >&2
  exit 1
}

parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
[[ $parent_user =~ ^user:\[[0-9]+\]$ && $parent_net =~ ^net:\[[0-9]+\]$ ]] || {
  printf '%s\n' 'FAIL cannot identify parent namespaces' >&2
  exit 1
}

env -i PATH="$PATH" HOME="$tmp" \
  ICESLAB_T25_JOURNAL=1 \
  ICESLAB_T25_PARENT_USER="$parent_user" \
  ICESLAB_T25_PARENT_NET="$parent_net" \
  unshare --user --map-root-user --net --mount --propagation private --pid --fork --kill-child --mount-proc \
  /bin/bash -euo pipefail -s -- "$tmp/coreinstall.test" "$tmp/report" <<'INNER'
test_bin=$1
report=$2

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

status=0
"$test_bin" -test.v -test.count=1 -test.timeout=120s \
  -test.run '^TestCoreInstallJournalRecovery$' \
  >"$report" 2>&1 || status=$?

python3 -I - "$report" "$status" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys

path, raw_status = sys.argv[1:]
status = int(raw_status)
expected = {"TestCoreInstallJournalRecovery"}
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
if (status != 0 or bad or set(runs) != expected or set(passes) != expected or
        any(count != 1 for count in runs.values()) or
        any(count != 1 for count in passes.values())):
    print("FAIL T25 core-install journal verifier", file=sys.stderr)
    print(f"status={status} run={len(runs)} pass={len(passes)} expected=1", file=sys.stderr)
    if failed:
        print("failed_tests=" + ",".join(sorted(set(failed))), file=sys.stderr)
    if locations:
        print("locations=" + ",".join(sorted(locations)), file=sys.stderr)
    raise SystemExit(1)
print("PASS T25 core-install journal recovery")
PY
INNER

printf '%s\n' 'PASS T25 core-install journal runner'
