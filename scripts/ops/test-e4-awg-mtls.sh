#!/usr/bin/env bash
# Run the isolated E4 AWG panel/node bridge tests as two precompiled binaries.
# The panel owns a fresh PostgreSQL database; the node receives only the
# private bridge directory and never receives a database URL.
set -euo pipefail
umask 077

repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
cd "$repo"
if (( EUID == 0 )); then
  echo "Run as an unprivileged Linux user" >&2
  exit 77
fi
for tool in pg_virtualenv createdb go python3 mktemp setsid ip; do
  command -v "$tool" >/dev/null || { echo "Missing $tool" >&2; exit 77; }
done
# The real scheduler also registers unrelated network jobs. No test
# program runs until the only link is loopback, with no default routes.
if [[ $(ip -o link show | wc -l) != 1 || ! -d /sys/class/net/lo ]]; then
  if [[ $# != 0 ]]; then echo "Loopback isolation required" >&2; exit 77; fi
  exec unshare --net --map-current-user --keep-caps -- bash -euc '
    ip link set lo up
    exec setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all bash "$1" isolated
  ' awg-netns "$repo/scripts/ops/test-e4-awg-mtls.sh"
fi
if ! ip -o link show dev lo | grep '<[^>]*UP' >/dev/null ||
    [[ -n $(ip -4 route show default) || -n $(ip -6 route show default) ]]; then
  echo "Loopback isolation incomplete" >&2
  exit 77
fi
for key in ${!PG@}; do unset "$key"; done
unset GOFLAGS ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL ICESLAB_E4_AWG_BRIDGE_DIR
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off'

work=$(mktemp -d /tmp/iceslab-e4-awg-mtls.XXXXXXXX)
chmod 0700 "$work"
panel_bin="$work/panel.test"
node_bin="$work/node.test"
panel_log="$work/panel.log"
node_log="$work/node.log"
status_file="$work/status"
pg_log="$work/pg.log"
runner_pid=
generations=(1 3 dual)

cleanup() {
  status=$?
  trap - EXIT INT TERM
  rm -f -- "$work/bot.crt" "$work/bot.key" "$work/ca.crt" "$work/server.crt" "$work/server.key" "$work/iceslab" "$panel_bin" "$node_bin" "$panel_log" "$node_log" "$status_file" "$pg_log"
  for generation in "${generations[@]}"; do
    if [[ -d "$work/pg-$generation" ]]; then rmdir -- "$work/pg-$generation" || status=1; fi
    bridge="$work/bridge$generation"
    if [[ -d "$bridge" && ! -L "$bridge" ]]; then
      find "$bridge" -mindepth 1 -maxdepth 1 \( -type f -o -type l -o -type s \) -delete
      if ! rmdir -- "$bridge"; then
        echo "FAIL temporary AWG bridge cleanup" >&2
        if (( status == 0 )); then status=1; fi
      fi
    fi
  done
  if ! rmdir -- "$work" 2>/dev/null; then
    echo "FAIL temporary AWG directory cleanup" >&2
    if (( status == 0 )); then status=1; fi
  fi
  if (( status == 0 )); then
    echo "PASS TestE4AWGDeliveryPostgres TestE4AWGDeviceMTLS generations=1,3,dual owner-process=1,3 bot-client=1,3 peer-route=simulated withdrawal=automatic+retry paired-source=synthetic"
  fi
  exit "$status"
}
# A panic or -test.timeout bypasses Go defers. After reaping pg_virtualenv,
# stop only children still in this run's private setsid process group.
reap_group() {
  local group=$1 attempt
  if ! kill -0 -- "-$group" 2>/dev/null; then return 0; fi
  kill -TERM -- "-$group" 2>/dev/null || true
  for ((attempt=0;attempt<50;attempt++)); do
    if ! kill -0 -- "-$group" 2>/dev/null; then return 0; fi
    sleep 0.1
  done
  kill -KILL -- "-$group" 2>/dev/null || true
  return 1
}
forward_signal() {
  trap - INT TERM
  if [[ -n "$runner_pid" ]]; then
    # Only our own isolated process group, including the inner shell and
    # both test executables. Wait for pg_virtualenv to drop its cluster.
    kill -TERM -- "-$runner_pid" 2>/dev/null || kill -TERM "$runner_pid" 2>/dev/null || true
    wait "$runner_pid" 2>/dev/null || true
    reap_group "$runner_pid" || true
  fi
  exit 143
}
trap cleanup EXIT
trap forward_signal INT TERM

# Compile before starting PostgreSQL.  The binaries are private to this run.
GOWORK="$repo/go.work" go build -mod=readonly -buildvcs=false -o "$work/iceslab" ./apps/panel/cmd/iceslab
GOWORK="$repo/go.work" go test -mod=readonly -buildvcs=false -c ./apps/panel/parity -o "$panel_bin"
(cd apps/node && GOWORK=off go test -mod=readonly -buildvcs=false -c ./internal/server -o "$node_bin")

verify_plain_test_log() {
  python3 -I - "$@" <<'PY'
import re
import sys
from collections import Counter

path, expected = sys.argv[1], sys.argv[2]
runs = Counter()
passes = Counter()
bad = []
locations = set()
unexpected = 0
run_re = re.compile(r"^=== RUN\s+(.+?)\s*$")
pass_re = re.compile(r"^--- PASS:\s+(.+?)\s+\(")
bad_re = re.compile(r"^--- (FAIL|SKIP):\s+(.+?)\s+\(")
location_re = re.compile(r"(?:^|[\\/ ])([A-Za-z0-9_.-]+_test\.go:[0-9]+):")
with open(path, encoding="utf-8", errors="replace") as stream:
    for line in stream:
        stripped = line.rstrip("\n")
        if match := run_re.match(line):
            runs[match.group(1)] += 1
        elif match := pass_re.match(line):
            passes[match.group(1)] += 1
        elif match := bad_re.match(line):
            bad.append(match.group(1))
        elif stripped not in ("PASS",) and not stripped.startswith("ok "):
            unexpected += 1
        if match := location_re.search(line):
            locations.add(match.group(1))
            if summary := re.fullmatch(r": (AWG grant (?:assign|revoke|GET) status [0-9]{3}|native GRE pair (?:approve|revoke|rotate) status [0-9]{3}|paired (?:product|grant|attach|operator catalog) status [0-9]{3}|timed out waiting for fresh subscription snapshot: bytes=[0-9]+ status=[0-9]{3} a=(?:true|false) b=(?:true|false)|reserve protocol pair: (?:no permitted exit|invalid exit request)|paired Xray delivery missing|paired admin login|owner (?:adapter action (?:issue|reserve|revoke) failed conflict=(?:true|false) unavailable=(?:true|false) response=(?:true|false) unknown=(?:true|false)|process status=[0-9]{3} expected=[0-9]{3}|(?:issue|reserve|revoke) status=[0-9]{3} expected=[0-9]{3} calls=[0-9]+ expected=[0-9]+ bytes=[0-9]+ acks=[0-9]+ empty=[0-9]+ age=-?[0-9]+)|withdrawal operation was not recorded|unexpected durable device state|invalid bot confirmation|read scheduler receipt|invalid or failed scheduler job|unexpected scheduler health report|scheduler health write failed|missing module passed generation gate|synthetic installed module refused|unexpected scheduler receipt revision|neighbor missing after scheduled withdrawal snapshot=(?:true|false) active=(?:true|false) digest=(?:true|false) access=(?:true|false) core=(?:true|false) live=(?:true|false) configured=(?:true|false) same_report=(?:true|false) device=(?:true|false)|final scheduled withdrawal not confirmed|timed out waiting for scheduled AWG withdrawal|missing issue revision fence|stale issue changed delivery|(?:anonymous|foreign) relink status [0-9]{3}|operator relink failed with status [0-9]{3}|owner mTLS request failed|missing AWG parameters|unexpected owner response shape|router profile rejected before export|client profile does not match the acknowledged device)", stripped[match.end(1):]):
                print("diagnostic", summary.group(1), file=sys.stderr)
top_runs = {name for name in runs if "/" not in name}
top_passes = {name for name in passes if "/" not in name}
if (bad or unexpected or runs != passes or any(value != 1 for value in runs.values()) or
        top_runs != {expected} or top_passes != {expected} or runs[expected] != 1 or passes[expected] != 1):
    if bad:
        print("FAIL failed=", bad.count("FAIL"), "skipped=", bad.count("SKIP"), file=sys.stderr)
    if unexpected:
        print(f"FAIL unexpected output lines={unexpected}", file=sys.stderr)
    if (runs != passes or any(value != 1 for value in runs.values()) or
            top_runs != {expected} or top_passes != {expected} or
            runs[expected] != 1 or passes[expected] != 1):
        print(f"FAIL parent structure {expected} run={runs[expected]} pass={passes[expected]}", file=sys.stderr)
    for location in sorted(locations):
        print("diagnostic", location, file=sys.stderr)
    sys.exit(1)
print("PASS", expected)
PY
}

pair_pids=()
pair_cleanup() {
  status=$?
  trap - EXIT INT TERM
  for pid in "${pair_pids[@]}"; do
    if kill -0 "$pid" 2>/dev/null; then kill -TERM "$pid" 2>/dev/null || true; fi
  done
  for pid in "${pair_pids[@]}"; do wait "$pid" 2>/dev/null || true; done
  pair_pids=()
  exit "$status"
}

run_pair() {
  local panel_status node_status
  pair_pids=()
  trap pair_cleanup EXIT
  trap 'exit 143' INT TERM
  : >"$panel_log"
  : >"$node_log"
  : >"$status_file"
  (
    cd apps/panel/parity
    export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_product_access_test" \
      ICESLAB_E4_AWG_BRIDGE_DIR="$bridge"
    exec "$panel_bin" -test.v -test.count=1 -test.timeout=160s -test.run '^TestE4AWGDeliveryPostgres$' >"$panel_log" 2>&1
  ) &
  pair_pids+=("$!")
  (
    cd apps/node/internal/server
    for key in ${!PG@}; do unset "$key"; done
    unset ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL
    exec env \
      ICESLAB_E4_AWG_BRIDGE_DIR="$bridge" \
      "$node_bin" -test.v -test.count=1 -test.timeout=160s -test.run '^TestE4AWGDeviceMTLS$' >"$node_log" 2>&1
  ) &
  pair_pids+=("$!")
  if wait "${pair_pids[0]}"; then panel_status=0; else panel_status=$?; fi
  if wait "${pair_pids[1]}"; then node_status=0; else node_status=$?; fi
  printf 'panel=%s node=%s\n' "$panel_status" "$node_status" >"$status_file"
  pair_pids=()
  trap - EXIT INT TERM
  local panel_verify=0 node_verify=0
  if ! verify_plain_test_log "$panel_log" TestE4AWGDeliveryPostgres; then panel_verify=1; fi
  if ! verify_plain_test_log "$node_log" TestE4AWGDeviceMTLS; then node_verify=1; fi
  (( panel_status == 0 && node_status == 0 && panel_verify == 0 && node_verify == 0 ))
}

export -f verify_plain_test_log pair_cleanup run_pair
export panel_bin node_bin panel_log node_log status_file
set +m
# Keep independent clusters and private handoff directories for each generation.
for generation in "${generations[@]}"; do
  bridge="$work/bridge$generation"
  mkdir -m 0700 -- "$bridge"
  export bridge ICESLAB_E4_AWG_GENERATION="$generation"
  socket_dir="$work/pg-$generation"
  mkdir -m 0700 -- "$socket_dir"
  setsid pg_virtualenv -t -v 16 -o "unix_socket_directories=$socket_dir" -o listen_addresses=localhost bash -euo pipefail >"$pg_log" 2>&1 <<'RUN' &
export PGHOST=127.0.0.1
createdb iceslab_product_access_test
run_pair
RUN
runner_pid=$!
if wait "$runner_pid"; then pg_status=0; else pg_status=$?; fi
reap_group "$runner_pid" || pg_status=1
runner_pid=
if (( pg_status != 0 )); then
  if [[ -f "$panel_log" ]]; then verify_plain_test_log "$panel_log" TestE4AWGDeliveryPostgres || true; fi
  if [[ -f "$node_log" ]]; then verify_plain_test_log "$node_log" TestE4AWGDeviceMTLS || true; fi
  echo "FAIL isolated E4 AWG mTLS rehearsal generation=$generation" >&2
  exit 1
fi
if [[ "$generation" == dual ]]; then
  for expected in server3.pub dual-first.checked dual-both.checked dual-preserved.checked dual-v3.checked; do
    [[ -f "$bridge/$expected" && ! -L "$bridge/$expected" ]] || exit 1
  done
else
  for expected in relink-empty.checked linked-active.checked unlinked-empty.checked service-active.checked service-pair.checked service-preserved.checked service-empty.checked sdk.checked peer-route.checked peer-withdrawal.checked peer-pair.checked; do
    [[ -f "$bridge/$expected" && ! -L "$bridge/$expected" ]] || exit 1
  done
  python3 -I - "$bridge/withdrawal-ms.json" "$generation" <<'PY'
import json, pathlib, sys
source = pathlib.Path(sys.argv[1])
if not source.is_file() or source.is_symlink() or source.stat().st_size > 32:
    raise SystemExit("missing scheduler measurements")
samples = json.loads(source.read_text(encoding="ascii"))
if type(samples) is not list or len(samples) != 2 or any(type(v) is not int or v < 1 or v > 60000 for v in samples):
    raise SystemExit("invalid scheduler measurements")
print("AWG generation=%s scheduler startup_ms=%d periodic_ms=%d" % (sys.argv[2], *samples))
PY
fi
if [[ "$generation" == 3 || "$generation" == dual ]]; then
  [[ -s "$bridge/geometry.json" && ! -L "$bridge/geometry.json" ]] || exit 1
else
  [[ ! -e "$bridge/geometry.json" ]] || exit 1
fi
[[ -f "$bridge/empty.checked" && ! -L "$bridge/empty.checked" ]] || exit 1
done
