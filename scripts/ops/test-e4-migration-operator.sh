#!/usr/bin/env bash
# T27.1: synthetic product-access migration operator fixture.
set -euo pipefail
umask 077

[[ ${EUID:-1} != 0 ]] || { printf '%s\n' 'FAIL run as a non-root user' >&2; exit 2; }

mode=operator
test_name=TestE4MigrationOperatorPostgres
final_message='PASS T27 migration operator PostgreSQL'
case $# in
  0)
    ;;
  1)
    case $1 in
      --usage)
        mode=usage
        test_name=TestE4MigrationUsagePostgres
        final_message='PASS T27 migration usage PostgreSQL'
        ;;
      --hwid)
        mode=hwid
        test_name=TestE4MigrationHWIDPostgres
        final_message='PASS T27 migration HWID PostgreSQL'
        ;;
      --reset)
        mode=reset
        test_name=TestE4MigrationResetPostgres
        final_message='PASS T27 migration reset PostgreSQL'
        ;;
      --hwid-restore)
        mode=hwid_restore
        test_name=TestE4MigrationHWIDRestorePostgres
        final_message='PASS T27 migration HWID restore PostgreSQL'
        ;;
      *)
        printf '%s\n' 'FAIL expected --usage, --hwid, --reset, --hwid-restore or no arguments' >&2
        exit 2
        ;;
    esac
    ;;
  *)
    printf '%s\n' 'FAIL expected one optional mode: --usage, --hwid, --reset or --hwid-restore' >&2
    exit 2
    ;;
esac

root=$(cd "$(dirname "$0")/../.." && pwd -P)
cd "$root/apps/panel"
for tool in go pg_virtualenv createdb python3 unshare setpriv mktemp; do
  command -v "$tool" >/dev/null || { printf 'FAIL missing %s\n' "$tool" >&2; exit 77; }
done
for key in ${!PG@}; do unset "$key"; done
unset GOFLAGS
export GOENV=off GOWORK="$root/go.work" GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off'

tmp=$(mktemp -d /tmp/iceslab-t27-migration-operator.XXXXXXXX)
chmod 700 "$tmp"
mkdir -m 700 -- "$tmp/home" "$tmp/pg"
test_bin="$tmp/$mode.test"
report="$tmp/$mode.report"
compile_log="$tmp/compile.log"
pg_log="$tmp/pg.log"
pg_error="$tmp/pg.error"
cleanup() {
  local original_rc=$?
  local cleanup_rc=0
  local op_rc
  local safe_tree=1
  trap - EXIT
  for dir in "$tmp" "$tmp/home" "$tmp/pg"; do
    if [[ -L "$dir" ]]; then
      printf '%s\n' 'CLEANUP_DIR_SYMLINK rc=1' >&2
      cleanup_rc=1
      safe_tree=0
    fi
  done
  if (( safe_tree )); then
    for file in "$test_bin" "$compile_log" "$report" "$pg_log" "$pg_error" "$tmp/home/.pgpass"; do
      if [[ -e "$file" || -L "$file" ]]; then
        if [[ -L "$file" ]]; then
          printf '%s\n' 'CLEANUP_FILE_SYMLINK rc=1' >&2
          cleanup_rc=1
        elif rm -f -- "$file"; then
          [[ ! -e "$file" && ! -L "$file" ]] || { printf '%s\n' 'CLEANUP_FILE_REMAINS rc=1' >&2; cleanup_rc=1; }
        else
          op_rc=$?
          printf 'CLEANUP_FILE_FAILED rc=%d\n' "$op_rc" >&2
          cleanup_rc=1
        fi
      fi
    done
    for dir in "$tmp/home" "$tmp/pg" "$tmp"; do
      if [[ -e "$dir" || -L "$dir" ]]; then
        if [[ -L "$dir" ]]; then
          printf '%s\n' 'CLEANUP_DIR_SYMLINK rc=1' >&2
          cleanup_rc=1
        elif rmdir -- "$dir"; then
          [[ ! -e "$dir" && ! -L "$dir" ]] || { printf '%s\n' 'CLEANUP_DIR_REMAINS rc=1' >&2; cleanup_rc=1; }
        else
          op_rc=$?
          printf 'CLEANUP_DIR_FAILED rc=%d\n' "$op_rc" >&2
          cleanup_rc=1
        fi
      fi
    done
  fi
  if (( original_rc != 0 )); then exit "$original_rc"; fi
  if (( cleanup_rc != 0 )); then exit "$cleanup_rc"; fi
  printf '%s\n' "$final_message"
  exit 0
}
trap cleanup EXIT

if ! go test -race -mod=readonly -buildvcs=false -c -o "$test_bin" ./parity >"$compile_log" 2>&1; then
  grep -oE '[A-Za-z0-9_.-]+\.go:[0-9]+' "$compile_log" | sort -u | head -20 >&2 || true
  exit 1
fi
[[ -x "$test_bin" && ! -L "$test_bin" ]] || { printf 'FAIL missing %s test binary\n' "$mode" >&2; exit 1; }

parent_net=$(readlink /proc/self/ns/net)
parent_uid=$(id -u)
[[ $parent_net =~ ^net:\[[0-9]+\]$ ]] || { printf '%s\n' 'FAIL parent network namespace' >&2; exit 1; }

env -i PATH="$PATH" HOME="$tmp/home" TMPDIR="$tmp" \
  GOENV=off GOWORK="$root/go.work" GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off' \
  ICESLAB_T27_PARENT_NET="$parent_net" ICESLAB_T27_PARENT_UID="$parent_uid" \
  unshare --net --map-current-user --keep-caps --mount --propagation private --pid --fork --kill-child --mount-proc \
  /bin/bash -euo pipefail -s -- "$root" "$test_bin" "$report" "$tmp/pg" "$pg_log" "$pg_error" "$test_name" "$mode" <<'INNER'
root=$1
test_bin=$2
report=$3
pg_socket_dir=$4
pg_log=$5
pg_error=$6
test_name=$7
mode=$8
export root test_bin report pg_error test_name mode
parent_net=${ICESLAB_T27_PARENT_NET:?}
parent_uid=${ICESLAB_T27_PARENT_UID:?}
active_net=$(readlink /proc/self/ns/net)
[[ $active_net != "$parent_net" && $active_net =~ ^net:\[[0-9]+\]$ ]] || { printf '%s\n' 'FAIL isolated network namespace' >&2; exit 1; }
mapfile -t uid_map < /proc/self/uid_map
[[ ${#uid_map[@]} == 1 ]] || { printf '%s\n' 'FAIL uid map shape' >&2; exit 1; }
read -r uid_start uid_parent uid_count <<< "${uid_map[0]}"
uid_now=$(id -u)
[[ $uid_now != 0 && $uid_start == "$uid_now" && $uid_parent == "$uid_now" && $uid_now == "$parent_uid" && $uid_count == 1 ]] || {
  printf '%s\n' 'FAIL uid mapping' >&2
  exit 1
}
mapfile -t ifaces < <(/usr/sbin/ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//')
[[ ${#ifaces[@]} == 1 && ${ifaces[0]} == lo ]] || { printf '%s\n' 'FAIL non-loopback interface' >&2; exit 1; }
[[ -z $(/usr/sbin/ip -4 route show table all default) && -z $(/usr/sbin/ip -6 route show table all default) ]] || {
  printf '%s\n' 'FAIL default route' >&2
  exit 1
}
/usr/sbin/ip link set lo up

status=0
setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
  pg_virtualenv -t -v 16 -o listen_addresses=localhost -o "unix_socket_directories=$pg_socket_dir" \
  /bin/bash -euo pipefail <<'RUN' >"$pg_log" 2>&1 || status=$?
export PGHOST=127.0.0.1 PGSSLMODE=disable PGUSER="$(id -un)"
[[ $(id -u) != 0 && -n $PGUSER ]] || { printf '%s\n' 'PG_USER_INVALID' >"$pg_error"; exit 1; }
if [[ "$mode" == hwid_restore ]]; then
  export ICESLAB_T27_HWID_RESTORE=1
  : "${ICESLAB_T27_PARENT_NET:?}"
  : "${mode:?}"
  command -v pg_dump >/dev/null || { printf '%s\n' 'PG_DUMP_MISSING' >"$pg_error"; exit 1; }
  command -v pg_restore >/dev/null || { printf '%s\n' 'PG_RESTORE_MISSING' >"$pg_error"; exit 1; }
  if ! createdb iceslab_t27_before; then
    printf '%s\n' 'PG_CREATE_BEFORE_FAILED' >"$pg_error"
    exit 1
  fi
  if ! createdb iceslab_t27_after; then
    printf '%s\n' 'PG_CREATE_AFTER_FAILED' >"$pg_error"
    exit 1
  fi
else
  unset ICESLAB_T27_HWID_RESTORE
fi
if ! createdb iceslab_product_access_test; then
  printf '%s\n' 'PG_CREATE_DB_FAILED' >"$pg_error"
  exit 1
fi
if ! [[ ${PGPORT:-} =~ ^[0-9]+$ ]]; then
  printf '%s\n' 'PG_PORT_INVALID' >"$pg_error"
  exit 1
fi
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_product_access_test"
cd "$root/apps/panel/parity"
"$test_bin" -test.v -test.count=1 -test.timeout=150s -test.run "^${test_name}$" >"$report" 2>&1
RUN

if (( status != 0 )) && [[ -s "$pg_error" ]]; then
  head -1 "$pg_error" >&2
elif (( status != 0 )) && [[ ! -s "$report" ]]; then
  if grep -qiE 'could not bind|address already in use|permission denied|initdb:|pg_ctl:|postgres:|no such file' "$pg_log"; then
    printf 'PG_VIRTUALENV_START_FAILED status=%d\n' "$status" >&2
  else
    printf 'PG_VIRTUALENV_FAILED status=%d\n' "$status" >&2
  fi
fi
python3 -I - "$report" "$status" "$test_name" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys

path, raw_status, expected_name = sys.argv[1:]
status = int(raw_status)
expected = {expected_name}
runs, passes = Counter(), Counter()
failed, locations = [], set()
bad = False
if not Path(path).is_file():
    print(f"FAIL T27 migration verifier {expected_name}: missing report status={status}", file=sys.stderr)
    raise SystemExit(1)
for line in Path(path).read_text(encoding="utf-8", errors="replace").splitlines():
    if re.search(r"(?:SKIP|FAIL)", line): bad = True
    locations.update(re.findall(r"(?:[A-Za-z0-9_.-]+/)*[A-Za-z0-9_.-]+\.go:[0-9]+", line))
    match = re.match(r"^\s*=== RUN\s+(\S+)$", line)
    if match: runs[match.group(1)] += 1
    match = re.match(r"^\s*--- PASS:\s+(\S+)\s+\([0-9.]+s\)", line)
    if match: passes[match.group(1)] += 1
    match = re.match(r"^\s*--- FAIL:\s+(\S+)\s+\(", line)
    if match: failed.append(match.group(1))
if status != 0 or bad or set(runs) != expected or set(passes) != expected or runs != passes or any(v != 1 for v in runs.values()) or any(v != 1 for v in passes.values()):
    print(f"FAIL T27 migration verifier {expected_name}", file=sys.stderr)
    print(f"status={status} run={len(runs)} pass={len(passes)} expected=1", file=sys.stderr)
    if failed: print("failed_tests=" + ",".join(sorted(set(failed))), file=sys.stderr)
    if locations: print("locations=" + ",".join(sorted(locations)), file=sys.stderr)
    raise SystemExit(1)
print("PASS " + expected_name)
PY
INNER
