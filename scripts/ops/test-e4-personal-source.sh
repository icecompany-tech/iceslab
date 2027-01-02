#!/usr/bin/env bash
set -euo pipefail

# T08 is intentionally opt-in.  It owns only one temporary PostgreSQL cluster,
# one Xray fixture, and a private handoff or bridge; it never touches a host service.
die() {
  printf '%s\n' "T08 FAIL stage=$1 code=1" >&2
  exit 1
}
show_refs() {
  local refs
  refs=$(sed -nE 's@^[[:space:]]*([^[:space:]]*/)?([[:alnum:]_.-]+\.go:[0-9]+)([[:space:]:].*|$)@\2@p' "$1" 2>/dev/null \
    | sort -u | head -n 8 || true)
  if [[ -n "$refs" ]]; then
    printf '%s\n' "$refs" >&2
  fi
}
fail_test() {
  local stage=$1 code=$2 name=$3 log=$4
  if [[ "$code" = 0 ]]; then
    code=1
  fi
  printf '%s\n' "T08 FAIL stage=$stage code=$code test=$name" >&2
  show_refs "$log"
  if [[ "$log" = "$tmp/node.log" ]]; then
    printf '%s\n' 'T08 stage=panel-diagnostics' >&2
    show_refs "$tmp/panel.log"
  fi
  exit "$code"
}

unset ICESLAB_E4_BRIDGE_DIR ICESLAB_E4_SHARED_BRIDGE_DIR ICESLAB_E4_SHARED_TEAM ICESLAB_E4_HANDOFF_FILE ICESLAB_E4_DEDICATED_RECOVERY ICESLAB_E4_MIGRATION_LEASES ICESLAB_E4_MIGRATION_OWNER ICESLAB_E4_MIGRATION_REGISTRY
if (( $# == 0 )); then
  mode=handoff
  panel_test=TestE4SubscriptionSourcePostgres
  node_test=TestLivePersonalSourceSubscription
  test_timeout=120s
elif (( $# == 1 )) && [[ "$1" = --bridge || "$1" = --shared-bridge ]]; then
  mode=bridge
  panel_test=TestE4PersonalDeliveryPostgres
  if [[ "$1" = --shared-bridge ]]; then
    panel_test=TestE4SharedDeliveryPostgres
  fi
  node_test=TestLivePersonalDeliveryBridge
  test_timeout=180s
elif (( $# == 1 )) && [[ "$1" = --shared-team ]]; then
  mode=shared-team
  panel_test=TestE4SharedTeamPostgres
  node_test=TestLiveSharedTeamBridge
  test_timeout=180s
elif (( $# == 1 )) && [[ "$1" = --dedicated-recovery ]]; then
  mode=dedicated-recovery
  panel_test=TestE4DedicatedCascadePostgres
  node_test=TestLivePersonalDeliveryBridge
  test_timeout=180s
elif (( $# == 1 )) && [[ "$1" = --migration-leases ]]; then
  mode=migration-leases
  panel_test=TestE4MigrationLeasesPostgres
  node_test=TestLivePersonalDeliveryBridge
  test_timeout=180s
elif (( $# == 1 )) && [[ "$1" = --migration-registry ]]; then
  mode=migration-registry
  panel_test=TestE4MigrationRegistryPostgres
  node_test=TestLivePersonalDeliveryBridge
  test_timeout=180s
else
  die 'arguments'
fi

repo_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
cd "$repo_root"
pg_bin_override=${PG_BIN-}
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
for inherited_pg_var in ${!PG@}; do
  unset "$inherited_pg_var"
done
unset GOFLAGS
export GOENV=off
test "$(id -u)" != 0 || die 'host-root-guard'

: "${LOCAL_XRAY_ZIP:?set LOCAL_XRAY_ZIP to an existing local Xray-linux-64.zip}"
case "$LOCAL_XRAY_ZIP" in
  /*) ;;
  *) die 'xray-zip-absolute' ;;
esac
test -f "$LOCAL_XRAY_ZIP" || die 'xray-zip-file'

readonly EXPECTED_XRAY_ZIP_SHA=23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae
readonly EXPECTED_XRAY_BINARY_SHA=8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed
test "$(sha256sum "$LOCAL_XRAY_ZIP" | awk '{print $1}')" = "$EXPECTED_XRAY_ZIP_SHA" \
  || die 'xray-zip-sha'

tmp=$(mktemp -d "${TMPDIR:-/tmp}/iceslab-e4-personal-source.XXXXXX")
pg_started=0
panel_pid=''
node_pid=''
cleanup() {
  rc=$?
  trap - EXIT INT TERM
  cleanup_ok=1
  stop_child() {
    local label=$1 pid=$2
    [[ -n "$pid" ]] || return 0
    if kill -0 "$pid" 2>/dev/null; then
      kill "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
      if kill -0 "$pid" 2>/dev/null; then
        printf '%s\n' "T08 FAIL stage=cleanup-child code=1 child=$label" >&2
        return 1
      fi
    fi
  }
  stop_child panel "$panel_pid" || cleanup_ok=0
  stop_child node "$node_pid" || cleanup_ok=0
  if [[ "$pg_started" = 1 ]]; then
    if ! "$pg_bin/pg_ctl" -D "$pgdata" -m fast -w stop >"$tmp/pg-stop.log" 2>&1; then
      cleanup_ok=0
    fi
    if [[ -e "$pgdata/postmaster.pid" ]]; then
      cleanup_ok=0
    fi
  fi
  if [[ "$cleanup_ok" = 1 ]]; then
    rm -rf -- "$tmp"
  else
    printf '%s\n' 'T08 FAIL stage=cleanup code=1' >&2
    rc=1
  fi
  exit "$rc"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# An interrupted Go test does not run t.Cleanup. Keep all test-created
# files under the directory owned and removed by this runner.
mkdir -m 0700 -- "$tmp/test-tmp"
export TMPDIR="$tmp/test-tmp"

pg_bin=${pg_bin_override:-/usr/lib/postgresql/16/bin}
for tool in initdb pg_ctl createdb pg_isready; do
  test -x "$pg_bin/$tool" || die "postgres-$tool"
done

PGUSER=iceslab_e4
PGPASSWORD=$(python3 -I -c 'import secrets; print(secrets.token_hex(24))')
PGHOST=127.0.0.1
PGPORT=$(python3 -I -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
export PGUSER PGPASSWORD PGHOST PGPORT
pgdata=$tmp/pgdata
pg_pass=$tmp/pg.pass
printf '%s\n' "$PGPASSWORD" >"$pg_pass"
chmod 0600 "$pg_pass"

"$pg_bin/initdb" -D "$pgdata" --username="$PGUSER" --pwfile="$pg_pass" \
  --auth-local=scram-sha-256 --auth-host=scram-sha-256 \
  >"$tmp/pg-init.log" 2>&1 || die 'postgres-initdb'
pg_started=1
"$pg_bin/pg_ctl" -D "$pgdata" -l "$tmp/pg.log" \
  -o "-h 127.0.0.1 -p $PGPORT -k $tmp" -w start \
  >"$tmp/pg-start.log" 2>&1 || die 'postgres-start'
for _ in {1..30}; do
  if "$pg_bin/pg_isready" -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" >/dev/null 2>&1; then
    break
  fi
  sleep 1
done
"$pg_bin/pg_isready" -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" >/dev/null 2>&1 \
  || die 'postgres-ready'

for db in iceslab_personal_source_test iceslab_product_access_test; do
  "$pg_bin/createdb" -h "$PGHOST" -p "$PGPORT" -U "$PGUSER" "$db" \
    >"$tmp/createdb-$db.log" 2>&1 || die 'postgres-createdb'
done
personal_dsn="postgres://${PGUSER}:${PGPASSWORD}@${PGHOST}:${PGPORT}/iceslab_personal_source_test"
product_dsn="postgres://${PGUSER}:${PGPASSWORD}@${PGHOST}:${PGPORT}/iceslab_product_access_test"
export ICESLAB_PERSONAL_SOURCE_TEST_DATABASE_URL="$personal_dsn"
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="$product_dsn"
if [[ "$mode" != handoff ]]; then
  bridge=$tmp/bridge
  mkdir -m 0700 -- "$bridge" || die 'bridge-directory'
  if [[ "$mode" = shared-team ]]; then
    export ICESLAB_E4_SHARED_BRIDGE_DIR="$bridge" ICESLAB_E4_SHARED_TEAM=1
    unset ICESLAB_E4_BRIDGE_DIR
  else
    export ICESLAB_E4_BRIDGE_DIR="$bridge"
  fi
  if [[ "$panel_test" = TestE4SharedDeliveryPostgres ]]; then
    export ICESLAB_E4_SHARED_BRIDGE_DIR="$bridge"
  fi
  if [[ "$mode" = dedicated-recovery ]]; then
    # The panel and the node inherit this only in the dedicated recovery mode.
    export ICESLAB_E4_DEDICATED_RECOVERY=1
  fi
else
  handoff=$tmp/transfer.json
  export ICESLAB_E4_HANDOFF_FILE="$handoff"
fi

zip_binary_sha=$(python3 -I - "$LOCAL_XRAY_ZIP" "$tmp/xray" <<'PY'
import hashlib
import pathlib
import sys
import zipfile

archive, output = map(pathlib.Path, sys.argv[1:])
with zipfile.ZipFile(archive) as zf:
    info = zf.getinfo("xray")
    if info.is_dir() or info.filename != "xray":
        raise SystemExit("ZIP member xray is not a regular file")
    data = zf.read(info)
output.write_bytes(data)
print(hashlib.sha256(data).hexdigest())
PY
)
chmod 0755 "$tmp/xray"
test -x "$tmp/xray"
test "$(sha256sum "$tmp/xray" | awk '{print $1}')" = "$zip_binary_sha" \
  || die 'xray-binary-sha'
test "$zip_binary_sha" = "$EXPECTED_XRAY_BINARY_SHA" \
  || die 'xray-binary-pinned-sha'

build_log=$tmp/build.log
(
  cd apps/node
  GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
    go test -mod=readonly -count=1 -c -o "$tmp/node.test" ./internal/server
) >"$build_log" 2>&1 || die 'node-test-binary-build'
(
  cd apps/panel
  GOWORK="$repo_root/go.work" GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
    go test -mod=readonly -count=1 -c -o "$tmp/panel-parity.test" ./parity || exit 1
  GOWORK="$repo_root/go.work" GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
    go test -mod=readonly -count=1 -c -o "$tmp/exitrights.test" ./internal/provisioning/exitrights
) >>"$build_log" 2>&1 || die 'panel-test-binary-build'

test_status=0
(cd apps/panel/internal/provisioning/exitrights && \
  "$tmp/exitrights.test" -test.v -test.run '^TestResolvePersonalSourcePostgres$' \
    -test.timeout=90s) >"$tmp/exitrights.log" 2>&1 \
  || test_status=$?
if [[ "$test_status" != 0 ]]; then
  fail_test 'run-exitrights' "$test_status" TestResolvePersonalSourcePostgres "$tmp/exitrights.log"
fi

if [[ "$mode" = migration-leases ]]; then
  (cd apps/panel/parity && \
    ICESLAB_E4_MIGRATION_LEASES=1 "$tmp/panel-parity.test" -test.v -test.run "^${panel_test}$" \
      -test.timeout="$test_timeout") >"$tmp/panel.log" 2>&1 &
elif [[ "$mode" = migration-registry ]]; then
  (cd apps/panel/parity && \
    ICESLAB_E4_MIGRATION_REGISTRY=1 "$tmp/panel-parity.test" -test.v -test.run "^${panel_test}$" \
      -test.timeout="$test_timeout") >"$tmp/panel.log" 2>&1 &
else
  (cd apps/panel/parity && \
    "$tmp/panel-parity.test" -test.v -test.run "^${panel_test}$" \
      -test.timeout="$test_timeout") >"$tmp/panel.log" 2>&1 &
fi
panel_pid=$!

panel_ready() {
  if [[ "$mode" != handoff ]]; then
    test -f "$bridge/setup"
  else
    test -s "$handoff"
  fi
}
for _ in {1..240}; do
  if panel_ready; then
    break
  fi
  if ! kill -0 "$panel_pid" 2>/dev/null; then
    panel_status=0
    wait "$panel_pid" || panel_status=$?
    fail_test "$mode-panel" "$panel_status" "$panel_test" "$tmp/panel.log"
  fi
  sleep 0.25
done
panel_ready || fail_test "$mode-setup-timeout" 1 "$panel_test" "$tmp/panel.log"
kill -0 "$panel_pid" 2>/dev/null || fail_test "$mode-panel-dead" 1 "$panel_test" "$tmp/panel.log"

unset PGPASSWORD PGUSER PGHOST PGPORT
unset ICESLAB_PERSONAL_SOURCE_TEST_DATABASE_URL ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL

parent_user=$(readlink /proc/self/ns/user)
parent_net=$(readlink /proc/self/ns/net)
test -n "$parent_user" -a -n "$parent_net" || die 'parent-ns-read'
cd apps/node/internal/server

node_status=0
unshare -Urn --mount --propagation private --pid --fork --kill-child --mount-proc \
  bash -eu -s -- "$parent_user" "$parent_net" "$tmp/node.test" "$node_test" "$tmp/xray" "$zip_binary_sha" "$test_timeout" "$mode" "${bridge-}" \
  >"$tmp/node.log" 2>&1 <<'INNER' &
parent_user=$1 parent_net=$2 test_bin=$3 node_test=$4 xray_bin=$5 xray_sha=$6 test_timeout=$7 mode=$8 bridge_dir=$9
active_user=$(readlink /proc/self/ns/user)
active_net=$(readlink /proc/self/ns/net)
proc_self_pid=''
while IFS= read -r line; do
  case "$line" in
    Pid:*) proc_self_pid=${line#Pid:}; proc_self_pid=${proc_self_pid//[[:space:]]/}; break ;;
  esac
done </proc/self/status
test "$proc_self_pid" = "$$"
test "$active_user" != "$parent_user" -a "$active_net" != "$parent_net"
test "$(id -u)" = 0
set -- $(cat /proc/self/uid_map)
test "$#" = 3 -a "$1" = 0 -a "$2" != 0 -a "$3" = 1
test "$(ip -o link show | awk -F': ' '{print $2}' | sed 's/@.*//' | sort | paste -sd, -)" = lo
test -z "$(ip -4 route show default)"
test -z "$(ip -6 route show default)"
ip link set lo up
unset ICESLAB_E4_MIGRATION_LEASES ICESLAB_E4_MIGRATION_REGISTRY ICESLAB_E4_MIGRATION_OWNER
if [[ "$mode" = migration-registry ]]; then
  export ICESLAB_E4_MIGRATION_OWNER=1
fi
if [[ "$mode" = shared-team ]]; then
  unset ICESLAB_E4_SHARED_BRIDGE_DIR
  export ICESLAB_E4_BRIDGE_DIR="$bridge_dir" ICESLAB_E4_SHARED_TEAM=1
fi
ip addr add 10.77.0.11/32 dev lo
if [[ "$mode" = dedicated-recovery ]]; then
  ip addr add 10.77.0.12/32 dev lo
fi
expected_ipv4='127.0.0.1/8
10.77.0.11/32'
if [[ "$mode" = dedicated-recovery ]]; then
  expected_ipv4+=$'\n10.77.0.12/32'
fi
test "$(printf '%s\n' "$expected_ipv4" | sort | paste -sd, -)" = "$(ip -o -4 addr show dev lo | awk '{print $4}' | sort | paste -sd, -)"
test -x "$xray_bin"
export ICESLAB_DIRECT_PRODUCT_LIVE=1
export ICESLAB_DIRECT_PRODUCT_PARENT_USER_NS="$parent_user"
export ICESLAB_DIRECT_PRODUCT_PARENT_NET_NS="$parent_net"
export XRAY_BIN="$xray_bin"
export ICESLAB_DIRECT_PRODUCT_XRAY_SHA256="$xray_sha"
"$test_bin" -test.v -test.run "^${node_test}$" -test.timeout="$test_timeout"
if [[ "$node_test" = TestLivePersonalDeliveryBridge || "$node_test" = TestLiveSharedTeamBridge ]]; then
  unset ICESLAB_E4_BRIDGE_DIR ICESLAB_E4_SHARED_BRIDGE_DIR
  unset ICESLAB_E4_SHARED_TEAM
  if [[ "$mode" = dedicated-recovery ]]; then
    # The bridge is finished. Use a fresh node store and ordinary client
    # to prove that an empty push stops the last listener across restart.
    "$test_bin" -test.v -test.run '^TestLiveDedicatedOrdinaryRetirement$' -test.timeout=45s
  fi
  unset ICESLAB_E4_DEDICATED_RECOVERY
  # Expiry uses an independent grant and must stop its own live stream.
  ICESLAB_E4_LIVE_EXPIRY=1 "$test_bin" -test.v -test.run '^TestLivePersonalExpiryDuringPush$' -test.timeout=45s
fi
INNER
node_pid=$!
wait "$node_pid" || node_status=$?
node_pid=''
test "$node_status" = 0 || fail_test 'run-node' "$node_status" "$node_test" "$tmp/node.log"

panel_status=0
for _ in {1..240}; do
  if ! kill -0 "$panel_pid" 2>/dev/null; then
    wait "$panel_pid" || panel_status=$?
    break
  fi
  sleep 0.25
done
if kill -0 "$panel_pid" 2>/dev/null; then
  fail_test 'panel-timeout' 1 "$panel_test" "$tmp/panel.log"
fi
test "$panel_status" = 0 || fail_test 'run-panel' "$panel_status" "$panel_test" "$tmp/panel.log"
if [[ "$mode" != handoff ]]; then
  if [[ "$mode" = dedicated-recovery ]]; then
    for marker in ready client.uri connected isolated isolated.checked recovered recovered.checked revoked done; do
      test -f "$bridge/$marker" || fail_test "bridge-marker-$marker" 1 "$node_test" "$tmp/node.log"
    done
  elif [[ "$mode" = migration-leases ]]; then
    for marker in ready client.uri connected migration.checked revoked done; do
      test -f "$bridge/$marker" || fail_test "bridge-marker-$marker" 1 "$node_test" "$tmp/node.log"
    done
  elif [[ "$mode" = migration-registry ]]; then
    for marker in ready client.uri connected migration.checked migration.owner migration.foreign migration.identity.checked migration.aborted migration.abort.checked revoked done; do
      test -f "$bridge/$marker" || fail_test "bridge-marker-$marker" 1 "$node_test" "$tmp/node.log"
    done
    test ! -L "$bridge/migration.owner" || fail_test 'migration-owner-symlink' 1 "$node_test" "$tmp/node.log"
    test -f "$bridge/migration.owner" || fail_test 'migration-owner-file' 1 "$node_test" "$tmp/node.log"
    test "$(stat -c '%a' "$bridge/migration.owner")" = 600 || fail_test 'migration-owner-mode' 1 "$node_test" "$tmp/node.log"
    test "$(stat -c '%s' "$bridge/migration.owner")" = 36 || fail_test 'migration-owner-size' 1 "$node_test" "$tmp/node.log"
    test ! -L "$bridge/migration.foreign" || fail_test 'migration-foreign-symlink' 1 "$node_test" "$tmp/node.log"
    test -f "$bridge/migration.foreign" || fail_test 'migration-foreign-file' 1 "$node_test" "$tmp/node.log"
    test "$(stat -c '%a' "$bridge/migration.foreign")" = 600 || fail_test 'migration-foreign-mode' 1 "$node_test" "$tmp/node.log"
    test "$(stat -c '%s' "$bridge/migration.foreign")" = 36 || fail_test 'migration-foreign-size' 1 "$node_test" "$tmp/node.log"
  elif [[ "$mode" = shared-team ]]; then
    for marker in ready client.uri team-b.uri connected revoked done; do
      test -f "$bridge/$marker" || fail_test "bridge-marker-$marker" 1 "$node_test" "$tmp/node.log"
    done
    for uri in client.uri team-b.uri; do
      test ! -L "$bridge/$uri" || fail_test "shared-team-uri-symlink-$uri" 1 "$node_test" "$tmp/node.log"
      test -f "$bridge/$uri" || fail_test "shared-team-uri-file-$uri" 1 "$node_test" "$tmp/node.log"
      test "$(stat -c '%a' "$bridge/$uri")" = 600 || fail_test "shared-team-uri-mode-$uri" 1 "$node_test" "$tmp/node.log"
    done
  else
    for marker in ready client.uri connected revoked done; do
      test -f "$bridge/$marker" || fail_test "bridge-marker-$marker" 1 "$node_test" "$tmp/node.log"
    done
  fi
else
  test -s "$handoff.applied" || die 'handoff-applied-marker'
  test -s "$handoff.withdraw" || die 'handoff-withdraw-marker'
fi

assert_exact_pass() {
  local log=$1 name=$2 count
  if grep -Eq '^[[:space:]]*--- (SKIP|FAIL):' "$log"; then
    fail_test 'assert-no-skip-fail' 1 "$name" "$log"
  fi
  count=$(awk -v needle="--- PASS: $name (" 'index($0, needle) == 1 { n++ } END { print n + 0 }' "$log")
  test "$count" = 1 || fail_test 'assert-exact-pass' 1 "$name" "$log"
}
assert_exact_pass "$tmp/exitrights.log" TestResolvePersonalSourcePostgres
assert_exact_pass "$tmp/panel.log" "$panel_test"
assert_exact_pass "$tmp/node.log" "$node_test"
if [[ "$mode" = dedicated-recovery ]]; then
  assert_exact_pass "$tmp/node.log" TestLiveDedicatedOrdinaryRetirement
  echo 'PASS: T09 ordinary listener and live stream retired across restart'
fi
if [[ "$mode" = handoff && ( -n ${ICESLAB_E4_CADDY_BIN:-} || -n ${ICESLAB_E4_CADDY_SHA256:-} ) ]]; then
  count=$(awk -v needle="--- PASS: $panel_test/legacy_edge (" 'index($0, needle) { n++ } END { print n + 0 }' "$tmp/panel.log")
  test "$count" = 1 || fail_test 'legacy-edge' 1 "$panel_test" "$tmp/panel.log"
  echo 'PASS: T20 Caddy legacy paths, owners and query handling'
fi
if [[ "$mode" != handoff ]]; then
  assert_exact_pass "$tmp/node.log" TestLivePersonalExpiryDuringPush
  echo "PASS: T08 live expiry under push lock"
fi
printf '%s\n' "PASS $panel_test $mode, source bind, withdrawal and exact tests"
