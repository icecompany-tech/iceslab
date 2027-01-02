#!/usr/bin/env bash
# Real Xray routing, synthetic DNS and source addresses, no external route.
set -euo pipefail
umask 077
[[ $EUID != 0 ]]
squad=0
queue=0
recovery=0
outage=0
stalled=0
peak=0
if (( $# )); then
  [[ $# == 1 && ( $1 == --squad || $1 == --queue || $1 == --queue-recovery || $1 == --queue-outage || $1 == --queue-stalled || $1 == --queue-peak ) ]] || exit 2
  squad=1
  if [[ $1 == --queue-peak ]]; then queue=1; peak=1; fi
  if [[ $1 == --queue || $1 == --queue-recovery ]]; then queue=1; fi
  if [[ $1 == --queue-recovery ]]; then recovery=1; fi
  if [[ $1 == --queue-outage || $1 == --queue-stalled ]]; then queue=1; outage=1; fi
  if [[ $1 == --queue-stalled ]]; then stalled=1; fi
fi
root=$(cd "$(dirname "$0")/../.." && pwd -P)
cd "$root/apps/node"
zip=${LOCAL_XRAY_ZIP:?set LOCAL_XRAY_ZIP to the local Xray 26.3.27 archive}
[[ $zip == /* && -f $zip && ! -L $zip ]]
d=$(mktemp -d /tmp/iceslab-routes.XXXXXXXX)
queue_pid=
cleanup() {
  local rc=$?
  trap - EXIT
  if [[ -n "$queue_pid" ]]; then
    (set -o noclobber; : > "$d/queue/abort") || true
    wait "$queue_pid" || true
  fi
  if [[ -d "$d/queue" ]]; then
    rm -f -- "$d/queue"/{ca.crt,client.crt,server.crt,server.key,setup,ready,agent.sock,clients,dns,resolver.crt,listening,received,refuse,done,push.sha,roster.sha,roster.waiting,roster.release,roster.denied,abort,stall,held,restarted}
    rm -f -- "$d/queue"/{fresh,first-cut,first-back,initial,granted,pending,pending-late,restricted,offline,offline-again,revoked,final,owned}{,.checked}
    rmdir -- "$d/queue/tmp" "$d/queue" || rc=1
  fi
  rm -f -- "$d/queue.log"
  if ((peak)) && [[ -d "$d/peak-history" && ! -L "$d/peak-history" ]]; then
    rm -f -- "$d/peak-history/"{*.fetch,*.writing,.fetch-pending,.fetch-pending-*}
    rmdir -- "$d/peak-history" || rc=1
  fi
  if [[ -d "$d/operator-tmp" ]]; then rmdir -- "$d/operator-tmp" || rc=1; fi
  if [[ -d "$d/pair" ]]; then
    rm -f -- "$d/pair"/{ca.crt,server.crt,server.key,client.crt,setup,port,ready,done}
    rmdir -- "$d/pair" || rc=1
  fi
  rm -f -- "$d"/{agent.test,fleet.test,xray,routes.test,render.test,report,panel,iceslab,snapshot.test,pg.log,migrate.log,snapshot.log,drawings,operator.test,operator.log}
  rmdir -- "$d" || rc=1
  exit "$rc"
}
trap cleanup EXIT
scan_t28_logs() {
  local mode=$1
  local stage=$2
  shift 2
  python3 -I "$root/scripts/ops/test-e4-no-ads-log.py" "$mode" "$stage" "$@"
}
python3 -I - "$zip" "$d/xray" <<'PY'
from hashlib import sha256
from io import BytesIO
from pathlib import Path
from sys import argv
from zipfile import ZipFile
data = Path(argv[1]).read_bytes()
if sha256(data).hexdigest() != "23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae":
    raise SystemExit("unexpected Xray archive")
with ZipFile(BytesIO(data)) as z:
    binary = z.read("xray")
if sha256(binary).hexdigest() != "8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed":
    raise SystemExit("unexpected Xray binary")
Path(argv[2]).write_bytes(binary)
PY
chmod 700 "$d/xray"
GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go test -mod=readonly -buildvcs=false -c -o "$d/routes.test" ./internal/core/xray
GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off \
  go -C "$root/apps/panel" test -mod=readonly -buildvcs=false -c -o "$d/render.test" ./internal/provisioning/render
parent=$(readlink /proc/self/ns/net)
if [[ $squad == 1 ]]; then
  # A disposable PostgreSQL lives only in the panel namespace. Its DSN,
  # credentials and files are never passed to the separate Xray namespace.
  export GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
  go -C "$root/apps/panel" build -mod=readonly -buildvcs=false -o "$d/iceslab" ./cmd/iceslab
  go -C "$root/apps/panel" test -mod=readonly -buildvcs=false -c -o "$d/snapshot.test" ./internal/provisioning/contract
  go -C "$root/apps/panel" test -mod=readonly -buildvcs=false -c -o "$d/operator.test" ./parity
  go -C "$root/apps/panel" test -mod=readonly -buildvcs=false -c -o "$d/fleet.test" ./internal/fleet/contract
  go test -mod=readonly -buildvcs=false -c -o "$d/agent.test" ./internal/server
  if [[ $queue == 1 ]]; then
    mkdir -m 700 "$d/queue" "$d/queue/tmp"
    # Separate namespace and clean environment. Only mTLS crosses the socket.
    env -i PATH="$PATH" HOME="$d/queue" TMPDIR="$d/queue/tmp" work="$d" XRAY_BIN="$d/xray" \
      ICESLAB_NO_ADS_PARENT="$parent" ICESLAB_NO_ADS_QUEUE=1 ICESLAB_NO_ADS_STALL="$stalled" ICESLAB_NO_ADS_OUTAGE="$outage" ICESLAB_NO_ADS_RECOVERY="$recovery" \
      unshare --net --mount --propagation private --map-current-user --keep-caps --pid --fork --kill-child /bin/bash -euo pipefail -c '
        [[ $(readlink /proc/self/ns/net) != "$ICESLAB_NO_ADS_PARENT" ]]
        [[ $(/usr/sbin/ip -o link show | wc -l) == 1 && -d /sys/class/net/lo ]]
        /usr/sbin/ip link set lo up
        for family in -4 -6; do
          routes=$(/usr/sbin/ip "$family" route show table all default)
          [[ -z $routes ]]
        done
        # Only this disposable network namespace needs an unprivileged
        # loopback receiver on the actual QUIC port.
        if (( $(cat /proc/sys/net/ipv4/ip_unprivileged_port_start) > 443 )); then
          echo 443 > /proc/sys/net/ipv4/ip_unprivileged_port_start
        fi
        mount -t tmpfs -o mode=0700,uid=$(id -u),gid=$(id -g),size=32M,nosuid,nodev tmpfs "$TMPDIR"
        until [[ -f "$HOME/setup" ]]; do
          [[ ! -e "$HOME/abort" ]] || exit 1
          (( SECONDS < 100 )) || exit 1
          sleep 0.1
        done
        drop=(setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all)
        "${drop[@]}" "$work/agent.test" -test.v -test.timeout=165s -test.run "^TestNoAdsProfileAgent$" &
        child=$!
        rc=0
        "${drop[@]}" "$work/fleet.test" -test.v -test.timeout=165s -test.run "^TestNoAdsQueueClients$" || rc=$?
        wait "$child" || rc=1
        exit "$rc"
      ' >"$d/queue.log" 2>&1 &
    queue_pid=$!
  fi
  rc=0
  mkdir -m 700 "$d/operator-tmp"
  if ((peak)); then
    mkdir -m 700 "$d/peak-history"
    case $(stat -f -c %T "$d/peak-history") in
      tmpfs|ramfs|'') echo "peak requires a disk-backed work directory" >&2; exit 77 ;;
    esac
  fi
  env -i PATH="$PATH" HOME="$d" work="$d" parent="$parent" root="$root" queue="$queue" ICESLAB_NO_ADS_PEAK="$peak" ICESLAB_NO_ADS_STALL="$stalled" ICESLAB_NO_ADS_OUTAGE="$outage" ICESLAB_NO_ADS_RECOVERY="$recovery" \
    unshare --net --mount --propagation private --map-current-user --keep-caps /bin/bash -euo pipefail -c '
      [[ $(readlink /proc/self/ns/net) != "$parent" ]]
      [[ $(/usr/sbin/ip -o link show | wc -l) == 1 && -d /sys/class/net/lo ]]
      /usr/sbin/ip link set lo up
      for family in -4 -6; do
        routes=$(/usr/sbin/ip "$family" route show table all default)
        [[ -z $routes ]]
      done
      # The operator test generates ephemeral TLS material. Even a Go
      # timeout must discard it when this private mount namespace exits.
      mount -t tmpfs -o mode=0700,uid=$(id -u),gid=$(id -g),size=32M,nosuid,nodev tmpfs "$work/operator-tmp"
      exec setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
        pg_virtualenv -t -v 16 -o listen_addresses=localhost -o "unix_socket_directories=$work" /bin/bash -euo pipefail
    ' >"$d/pg.log" 2>&1 <<'PANEL' || rc=$?
export PGHOST=127.0.0.1
createdb iceslab_no_ads_test
export PANEL_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_no_ads_test?sslmode=disable"
cd "$root"
ICESLAB_STAND_DATABASE_URL="$PANEL_TEST_DATABASE_URL" "$work/iceslab" api migrate apps/panel/db/migrations >"$work/migrate.log" 2>&1
cd apps/panel/internal/provisioning/contract
ICESLAB_NO_ADS_SQUAD_LAB=1 "$work/snapshot.test" -test.v -test.timeout=60s -test.run '^TestEntryDrawingSharedSnapshot$' >"$work/snapshot.log" 2>&1
unset PANEL_TEST_DATABASE_URL
createdb iceslab_product_access_test
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_product_access_test"
cd "$root/apps/panel/parity"
budget=90s
if [[ $queue == 1 ]]; then export ICESLAB_NO_ADS_QUEUE_DIR="$work/queue"; budget=180s; fi
TMPDIR="$work/operator-tmp" ICESLAB_NO_ADS_SQUAD_DIR="$work" "$work/operator.test" -test.v -test.timeout="$budget" -test.run '^TestE4NoAdsSquadPostgres$' >"$work/operator.log" 2>&1
PANEL
  if ((rc != 0)); then
    scan_t28_logs diagnose squad-setup "$d/"*.log || true
    exit "$rc"
  fi
  if [[ $queue == 1 ]]; then
    wait "$queue_pid" || rc=1
    queue_pid=
    for test in TestNoAdsQueueClients TestNoAdsProfileAgent; do
      [[ $(grep -c "^=== RUN   ${test}$" "$d/queue.log") == 1 && $(grep -c "^--- PASS: ${test} " "$d/queue.log") == 1 ]] || rc=1
    done
    [[ $(grep -c "^FIRST_RIVER_CHECKED" "$d/queue.log") == 1 ]] || rc=1
    grep -Fxq "FIRST_RIVER_CHECKED tcp=3 udp=3 reconnect=2 restored=live domain=moved" "$d/queue.log" || rc=1
    # A successful client test without the datagram probes is incomplete.
    expected_udp=(granted restricted)
    if ((outage)); then expected_udp+=(offline); fi
    expected_udp+=(revoked)
    mapfile -t observed_udp < <(grep "^UDP_CHECKED" "$d/queue.log")
    if (( ${#expected_udp[@]} != ${#observed_udp[@]} )); then rc=1; fi
    for i in "${!expected_udp[@]}"; do
      [[ ${observed_udp[i]-} == "UDP_CHECKED ${expected_udp[i]}" ]] || rc=1
    done
    expected_held=("granted 10 0")
    if ((outage)); then
      expected_held+=("restricted 5 2")
      if ((stalled)); then expected_held+=("offline 4 4"); else expected_held+=("offline 2 2"); fi
      expected_held+=("offline-again 2 0" "revoked 2 0")
    else
      expected_held+=("pending 1 4" "pending-late 1 0" "restricted 7 0" "revoked 2 2")
    fi
    mapfile -t observed_held < <(grep "^HELD_UDP_CHECKED" "$d/queue.log")
    if (( ${#expected_held[@]} != ${#observed_held[@]} )); then rc=1; fi
    for i in "${!expected_held[@]}"; do
      [[ ${observed_held[i]-} == "HELD_UDP_CHECKED ${expected_held[i]}" ]] || rc=1
    done
    if ((rc)); then
      scan_t28_logs diagnose queue-proof "$d/queue.log" || true
      exit 1
    fi
    fail_scan=0
    grep -E "FAIL|SKIP" "$d/queue.log" >/dev/null || fail_scan=$?
    if ((fail_scan != 1)); then
      scan_t28_logs diagnose queue-scan "$d/queue.log" || true
      exit 1
    fi
  fi
  [[ $(grep -c '^=== RUN   TestEntryDrawingSharedSnapshot$' "$d/snapshot.log") == 1 ]]
  [[ $(grep -c '^--- PASS: TestEntryDrawingSharedSnapshot ' "$d/snapshot.log") == 1 ]]
  if grep -Eq 'FAIL|SKIP' "$d/snapshot.log"; then
    scan_t28_logs diagnose snapshot "$d/snapshot.log" || true
    exit 1
  fi
  [[ $(grep -c '^SQUAD_CHECKED$' "$d/snapshot.log") == 1 ]]
  [[ $(grep -c '^=== RUN   TestE4NoAdsSquadPostgres$' "$d/operator.log") == 1 ]]
  [[ $(grep -c '^--- PASS: TestE4NoAdsSquadPostgres ' "$d/operator.log") == 1 ]]
  if grep -Eq 'FAIL|SKIP' "$d/operator.log"; then
    scan_t28_logs diagnose operator "$d/operator.log" || true
    exit 1
  fi
  if ((peak)); then
    [[ $(grep -c '^L1 ' "$d/operator.log") == 4 ]]
    for spec in 'background 88 264' 'peak 527 6324' 'recovery 88 440'; do
      [[ $(grep -Ec "^L1 $spec p50_us=[0-9]+ p95_us=[0-9]+ p99_us=[0-9]+ max_us=[0-9]+ dispatch_us=[0-9]+ errors=0$" "$d/operator.log") == 1 ]]
    done
    grep -Eq '^L1 verified history=7028 users=2 pending_max=[0-9]+ touch_max=[0-9]+ revoke_ms=[0-9]+ drain_ms=[0-9]+ overlap=[0-9]+$' "$d/operator.log"
    grep '^L1 ' "$d/operator.log"
  fi
  [[ -s "$d/drawings" && $(stat -c %a "$d/drawings") == 600 ]]
  echo "PASS PostgreSQL 16 squad grant, revoke and regrant"
  if ((queue)); then echo "PASS River first p0 restriction and live restoration"; echo "PASS held VLESS UDP: five phases with exact live and closed counts"; echo "PASS fresh VLESS UDP: port 443 denied, unfiltered UDP and TCP 443 controls, Direct DNS and both SOCKS directions"; fi
  if [[ $stalled == 1 ]]; then
    for marker in stall held restarted; do
      [[ -f "$d/queue/$marker" && ! -L "$d/queue/$marker" && $(stat -c %a "$d/queue/$marker") == 600 ]]
    done
    echo "PASS push lock held through Xray stop, ordinary listener restored before retry"
  fi
  if [[ $outage == 1 ]]; then echo "PASS River outage: stale p23 denied, independent controls, two failed attempts and retry ACK"
  elif [[ $queue == 1 ]]; then echo "PASS River to Profiled mTLS and Xray: DNS push, roster barrier, grant, 503, scoped removal, scheduled retry, revoke, restored direction and entry ownership refusal"; fi
  if [[ $recovery == 1 ]]; then echo "PASS roster recovery during scheduled retry: exact epoch and restricted access"; fi
fi
env -i PATH="$PATH" HOME="$d" TMPDIR="$d" SQUAD="$squad" XRAY_BIN="$d/xray" ICESLAB_NO_ADS_PARENT="$parent" \
  unshare --net --map-current-user --keep-caps --pid --fork --kill-child /bin/bash -euc '
    [[ $(readlink /proc/self/ns/net) != "$ICESLAB_NO_ADS_PARENT" ]]
    [[ $(/usr/sbin/ip -o link show | wc -l) == 1 ]]
    /usr/sbin/ip link set lo up
    for family in -4 -6; do
      routes=$(/usr/sbin/ip "$family" route show table all default)
      [[ -z $routes ]]
    done
    export ICESLAB_NO_ADS_LAB=1
    setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
      "$HOME/render.test" -test.v -test.timeout=15s -test.run "^(TestNoAdsPanelPolicy|TestUndialledDirectionPreservesOnlyItsEntryUsers)$" >"$HOME/panel" 2>&1
    for test in TestNoAdsPanelPolicy TestUndialledDirectionPreservesOnlyItsEntryUsers; do
      [[ $(grep -c "^=== RUN   ${test}$" "$HOME/panel") == 1 ]]
      [[ $(grep -c "^--- PASS: ${test} " "$HOME/panel") == 1 ]]
    done
    if grep -Eq "FAIL|SKIP" "$HOME/panel"; then exit 1; fi
    [[ $(grep -c "^SYNTHETIC_POLICY " "$HOME/panel") == 1 ]]
    ICESLAB_NO_ADS_POLICY=$(sed -n "s/^SYNTHETIC_POLICY //p" "$HOME/panel")
    [[ $(grep -c "^REDUCED_POLICY " "$HOME/panel") == 1 ]]
    ICESLAB_NO_ADS_REDUCED=$(sed -n "s/^REDUCED_POLICY //p" "$HOME/panel")
    export ICESLAB_NO_ADS_POLICY ICESLAB_NO_ADS_REDUCED
    if [[ $SQUAD == 1 ]]; then
      mkdir -m 700 "$HOME/pair"
      ICESLAB_NO_ADS_PAIR=1 setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
        "$HOME/agent.test" -test.v -test.timeout=65s -test.run "^TestNoAdsProfileAgent$" &
      pid=$!
      pair_rc=0
      ICESLAB_NO_ADS_PAIR=1 setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
        "$HOME/fleet.test" -test.v -test.timeout=65s -test.run "^TestNoAdsProfileTransport$" || pair_rc=$?
      if ((pair_rc)); then
        # Give the agent time to close its test cores and remove private files.
        if [[ -e "$HOME/pair/ready" && ! -e "$HOME/pair/done" ]]; then
          (set -o noclobber; : > "$HOME/pair/done") || true
        fi
        wait "$pid" || true
        exit "$pair_rc"
      fi
      wait "$pid"
      export ICESLAB_NO_ADS_SQUAD_FILE="$HOME/drawings"
      setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
        "$HOME/routes.test" -test.v -test.timeout=160s -test.run "^(TestNoAdsLiveSquad|TestNoAdsLiveHandover)$"
    fi
    exec setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
      "$HOME/routes.test" -test.v -test.timeout=110s -test.run "^(TestNoAdsParallelRoutes|TestNoAdsLiveExitLoss)$"
  ' >"$d/report" 2>&1 || {
    scan_t28_logs diagnose live-report "$d/report" || true
    exit 1
  }
tests=(TestNoAdsParallelRoutes TestNoAdsLiveExitLoss)
if [[ $squad == 1 ]]; then tests+=(TestNoAdsLiveSquad TestNoAdsLiveHandover TestNoAdsProfileAgent TestNoAdsProfileTransport); fi
for test in "${tests[@]}"; do
  [[ $(grep -c "^=== RUN   ${test}$" "$d/report") == 1 ]]
  [[ $(grep -c "^--- PASS: ${test} " "$d/report") == 1 ]]
done
if grep -Eq 'FAIL|SKIP' "$d/report"; then
  scan_t28_logs diagnose report "$d/report" || true
  exit 1
fi
marker_logs=("$d/report")
if ((queue == 1)); then
  [[ -f "$d/queue.log" ]]
  marker_logs+=("$d/queue.log")
fi
scan_t28_logs reject markers "${marker_logs[@]}"
if [[ $squad == 1 ]]; then
  [[ $(grep -c "^FIRST_PLAIN_CHECKED" "$d/report") == 1 ]]
  grep -Fxq "FIRST_PLAIN_CHECKED tcp=3 udp=3 reconnect=2 replay=denied restored=live domain=moved" "$d/report"
  echo "PASS first p0 ACL: Xray restart, three held TCP and UDP pairs closed, neighbor and second direction reconnected, stale grant denied"
  echo "PASS panel transport to node handlers over Profiled mTLS: full push, entry, stale refusal, withdrawal, roster restore and Direct DNS control"
  echo "PASS squad policy from operator to RAW and Xray, both variant tags and stale profiles"
  echo "PASS Xray to loopback SOCKS witnesses: exact profile, restricted direction, exit loss, withdrawal"
fi
echo "PASS Xray local sources: parallel, missing special, missing base, restored"
echo "PASS panel policy to Xray live VLESS links: scoped denial and DNS, IP override, each exit stopped and restored, Direct control, live removal, lingering TCP, explicit full reset, reduced VLESS roster"
