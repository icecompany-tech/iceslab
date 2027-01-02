#!/usr/bin/env bash
# Exercise the panel scheduler and the node's IPv4 fence. Only the private
# Unix bridge connects the disposable networks. --tunnel uses real TUNs.
set -euo pipefail
set +m
umask 077
outage=0
tunnel=0
ordered=0
awg3=0
dual=0
ab=0
crash=0
joint=0
expiry=0
interrupt=0
restart=0
busy=0
paired=0
endpoint=0
if [[ $# == 1 && ( $1 == --tunnel || $1 == --tunnel-ordered || $1 == --tunnel-outage ||
                    $1 == --tunnel-awg3 || $1 == --tunnel-awg3-outage || $1 == --tunnel-dual || $1 == --tunnel-paired || $1 == --tunnel-ab || $1 == --tunnel-ab-crash || $1 == --tunnel-ab-interrupt || $1 == --tunnel-ab-restart || $1 == --tunnel-ab-busy || $1 == --tunnel-ab-joint || $1 == --tunnel-ab-expiry ||
                    $1 == --tunnel-endpoint || $1 == --tunnel-awg3-endpoint ) ]]; then
  if [[ $1 == --tunnel-endpoint || $1 == --tunnel-awg3-endpoint ]]; then endpoint=1; fi
  if [[ $1 == --tunnel-dual || $1 == --tunnel-paired ]]; then dual=1; fi
  if [[ $1 == --tunnel-ab-crash ]]; then ab=1; crash=1; fi
  if [[ $1 == --tunnel-ab-joint ]]; then ab=1; crash=1; restart=1; joint=1; fi
  if [[ $1 == --tunnel-ab-expiry ]]; then ab=1; crash=1; restart=1; joint=1; expiry=1; fi
  if [[ $1 == --tunnel-ab ]]; then ab=1; fi
  if [[ $1 == --tunnel-ab-interrupt ]]; then ab=1; interrupt=1; fi
  if [[ $1 == --tunnel-ab-restart || $1 == --tunnel-ab-busy ]]; then ab=1; interrupt=1; restart=1; fi
  if [[ $1 == --tunnel-ab-busy ]]; then busy=1; fi
  if [[ $1 == --tunnel-paired || $ab == 1 ]]; then
    paired=1
    [[ ${LOCAL_XRAY_ZIP-} == /* && -f $LOCAL_XRAY_ZIP && ! -L $LOCAL_XRAY_ZIP ]] || exit 77
  fi
  if [[ $1 == --tunnel-awg3 || $1 == --tunnel-awg3-outage || $1 == --tunnel-awg3-endpoint ]]; then awg3=1; fi
  if [[ $1 == --tunnel-outage || $1 == --tunnel-awg3-outage ]]; then outage=1; fi
  if [[ $1 != --tunnel ]]; then ordered=1; fi
  tunnel=1
  engine=${ICESLAB_AWG_TUNNEL_BINARY-}
  [[ $engine == /* && -f $engine && ! -L $engine && -c /dev/net/tun ]] || exit 77
elif [[ $# == 1 && $1 == --outage ]]; then
  outage=1
elif (( $# != 0 )); then
  exit 2
fi
(( EUID != 0 )) || exit 77
repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
cd "$repo"
for tool in pg_virtualenv createdb go python3 setsid unshare setpriv mktemp; do
  command -v "$tool" >/dev/null || { echo "Missing $tool" >&2; exit 77; }
done
unshare -Urn true || exit 77
for key in ${!PG@} ${!ICESLAB_@}; do unset "$key"; done
unset GOFLAGS
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off'
work=$(mktemp -d /tmp/iceslab-awg-scheduler.XXXXXXXX)
node=
panel=
stop_group() {
  local pid=$1
  [[ -n $pid ]] || return 0
  kill -TERM -- "-$pid" 2>/dev/null || kill -TERM "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
  for _ in {1..50}; do
    if ! kill -0 -- "-$pid" 2>/dev/null; then return 0; fi
    sleep .1
  done
  kill -KILL -- "-$pid" 2>/dev/null || true
  return 1
}
cleanup() {
  local result=$?
  trap - EXIT INT TERM
  stop_group "$panel" || result=1
  stop_group "$node" || result=1
  if (( result != 0 )); then
    # Print only source locations, fixed counters and phase names.
    for stage in active endpoint reimport renewed reduced isolated last-live expired replayed withdrawn; do
      if [[ -f "$work/bridge/lease-$stage.probed" ]]; then echo "probed $stage" >&2; fi
    done
    if (( ab )); then
      for stage in before pause interrupted restart.applying restart.joint restart.withdrawn resumed crash active refused awg-off private-off clean; do
        for suffix in '' .ready .listening .exit.listening .committed .configured .exit.configured .reopened .exit.reopened .rejected .foreign .down .offline .offline.checked .last .elapsed .elapsed.checked .killed .exit.killed .busy .busy-probed .released .scanned .drained .refreshed .replayed .recovered .closed .exit.closed .live .verified .reconciled .done .exit.done .exit.ready .exit.checked .probed .checked; do
          if [[ -f "$work/bridge/ab-$stage$suffix" ]]; then echo "ab-$stage$suffix" >&2; fi
        done
      done
    fi
    if (( dual )); then
      for stage in first both preserved triple moved reduced v3 clean; do
        for suffix in '' .configured .probed .checked; do
          if [[ -f "$work/bridge/dual-$stage$suffix" ]]; then echo "dual-$stage$suffix" >&2; fi
        done
      done
      grep -hoE 'owner (reserve|issue|revoke) status=[0-9]+ expected=[0-9]+ calls=[0-9]+ expected=[0-9]+|incorrect AWG delivery state|unexpected scope for single-input removal|wrong dual-input retirement' \
        "$work/panel.log" 2>/dev/null | head -3 >&2 || true
    fi
    grep -hoE '[[:alnum:]_]+_test\.go:[0-9]+|AB missing tuple ab_[a-z]+ [01]{8}|AB expiry drift-ms=[0-9]+|late lease probe wall-ms=-?[0-9]+ mono-ms=-?[0-9]+|replay status=[0-9]+ wanted=[0-9]+|withdrawal failed=(true|false) calls=[0-9]+ acks=[0-9]+ scope=(true|false) version=[0-9]+ nil=(true|false) devices=[0-9]+|unconfirmed deadline at attempt [0-9]+|unexpected durable device state|AWG grant GET version/status [0-9]+/[a-z]+ want [0-9]+/[a-z]+|personal route survived withdrawal|ordinary subscriber receipt changed|wrong owner receipt|native recovery (watermark|job failed (serialization|deadlock|deadline|entry|exit|list|link|other|query|proof)|job timeout)|lease changed on interrupted (apply|rollback)|interrupted lease integrity|AB (restart|busy|joint) [a-z-]+|interrupted assignment mismatch|interrupted exit inventory invalid|invalid interrupted inventory|AB rollback replay error=(true|false) stale=(true|false) unready=(true|false)|late or non-idempotent recovery|scheduler stopped unsuccessfully|unexpected entry journal|pair stage [a-zA-Z]+ status=[0-9]+ expected=[0-9]+|AWG grant assign status [0-9]+|pre-pause VLESS delivery|pre-pause receipt|paired mTLS pause|resume personal route|owner deadlines not separated|wrong withdrawal receipt|old command not rejected before expiry|owner (reserve|issue|revoke) status=[0-9]+ expected=[0-9]+ calls=[0-9]+ expected=[0-9]+|^AWG roster mismatch expected=[0-9]+ observed=[0-9]+ common=[0-9]+|^AWG cold UDP A-in/A-out/B-in/B-out=[01L]{4}$|^AWG-(TUN|DUAL|ENDPOINT) FAIL [0-9]+$|^T14Z\.2 (BLOCKED|FAIL) stage=[a-z0-9-]+|^FAIL AWG device fence: lease-[a-z-]+: [a-zA-Z0-9 .:-]+$|^AssertionError: [a-zA-Z0-9 .:-]+$' \
      "$work/panel.log" "$work/node.log" 2>/dev/null | head -24 >&2 || true
  fi
  if (( paired )) && [[ -d $work/paired && ! -L $work/paired ]]; then
    find "$work/paired" -mindepth 1 -maxdepth 1 \( -type f -o -type s \) -delete || result=1
    rmdir -- "$work/paired" || result=1
  fi
  if [[ -d $work/bridge && ! -L $work/bridge ]]; then
    find "$work/bridge" -mindepth 1 -maxdepth 1 \( -type f -o -type l -o -type s \) -delete || result=1
    rmdir -- "$work/bridge" || result=1
  fi
  if [[ -d $work/pg ]]; then rmdir -- "$work/pg" || result=1; fi
  rm -f -- "$work"/{xray,engine,tunnel.sock,iceslab,panel.test,node.log,panel.log,pg.log,topology.ready,ca.crt,server.crt,server.key,bot.crt,bot.key} || result=1
  rmdir -- "$work" || result=1
  if (( result == 0 )); then
    if (( endpoint )); then
      echo 'PASS AWG endpoint change, incompatible profile reimport, neighboring connection, withdrawal, cleanup'
    elif (( ab )); then
      echo "PASS local A/B, two owners, one AWG binding, VLESS, simulated GRE, cleanup"
    elif (( paired )); then
      echo 'PASS paired Xray + AWG TUN, shared local observer, simulated GRE, PostgreSQL, mTLS, cleanup'
    elif (( dual )); then
      echo 'PASS dual AWG TUN, three clients, local SNAT mirror, PostgreSQL, mTLS, cleanup'
    elif (( tunnel )); then
      echo 'PASS AWG first datagrams, steady traffic and withdrawal on TUN, PostgreSQL, River, mTLS, cleanup'
    else
      echo 'PASS TestE4AWGDeliveryPostgres + TestE4AWGDeviceMTLS, River, v3, nftables on veth, cleanup'
    fi
  fi
  exit "$result"
}
trap cleanup EXIT
trap 'exit 143' TERM INT
mkdir -m 0700 -- "$work/bridge" "$work/pg"
if (( paired )); then
  mkdir -m 0700 -- "$work/paired"
  python3 -I - "$LOCAL_XRAY_ZIP" "$work/xray" <<'PY'
import hashlib, os, sys, zipfile
with open(sys.argv[1], "rb") as archive:
    if hashlib.file_digest(archive, "sha256").hexdigest() != "23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae":
        sys.exit("Unexpected local Xray archive")
    with zipfile.ZipFile(archive) as z:
        data = z.read("xray")
if hashlib.sha256(data).hexdigest() != "8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed":
    sys.exit("Unexpected Xray binary")
with open(sys.argv[2], "xb") as xray:
    xray.write(data)
os.chmod(sys.argv[2], 0o700)
PY
fi
if (( tunnel )); then
  install -m 0700 -- "$engine" "$work/engine"
  engine_hash=$(sha256sum -- "$work/engine")
  expected_hash=3823e972d42841eb97689200788c3984d90bb6864500627241ae528c220af66f
  if (( ordered )); then expected_hash=6dcb26ff075ca21ef6b1c5f2d0e075b327dc2c1630b6b92d6c3508120588f687; fi
  [[ ${engine_hash%% *} == "$expected_hash" ]] || { echo 'AWG test binary mismatch' >&2; exit 1; }
fi
GOWORK="$repo/go.work" go build -mod=readonly -buildvcs=false -o "$work/iceslab" ./apps/panel/cmd/iceslab
GOWORK="$repo/go.work" go test -mod=readonly -buildvcs=false -c -o "$work/panel.test" ./apps/panel/parity

env -i HOME="$HOME" PATH="$PATH" GOENV=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off' \
  ICESLAB_E4_AWG_AB_EXPIRY="$expiry" ICESLAB_E4_AWG_AB_JOINT="$joint" ICESLAB_E4_AWG_AB_BUSY="$busy" ICESLAB_E4_AWG_AB_INTERRUPT="$interrupt" ICESLAB_E4_AWG_AB_CRASH="$crash" ICESLAB_E4_AWG_AB="$ab" ICESLAB_E4_AWG_PAIRED="$paired" ICESLAB_E4_AWG_ENDPOINT="$endpoint" ICESLAB_E4_AWG_DUAL_TUNNEL="$dual" ICESLAB_E4_AWG3_TUNNEL="$awg3" ICESLAB_AWG_ORDERED_LAB="$ordered" ICESLAB_E4_AWG_TUNNEL="$tunnel" ICESLAB_E4_AWG_OUTAGE="$outage" ICESLAB_E4_AWG_BRIDGE_DIR="$work/bridge" setsid bash scripts/ops/test-e4-awg-fence.sh --scheduler \
  >"$work/node.log" 2>&1 &
node=$!
for _ in {1..900}; do
  if [[ -f $work/topology.ready ]]; then break; fi
  if ! kill -0 "$node" 2>/dev/null; then
    rc=0
    wait "$node" || rc=$?
    if ! kill -0 -- "-$node" 2>/dev/null; then node=; fi
    if (( rc == 77 )); then exit 77; fi
    echo 'Node topology unavailable' >&2
    exit 1
  fi
  sleep .1
done
[[ -f $work/topology.ready && ! -L $work/topology.ready && -O $work/topology.ready &&
    $(stat -c %a "$work/topology.ready") == 600 ]]
origin_net=$(readlink /proc/self/ns/net)
export origin_net work outage tunnel awg3 dual endpoint paired ab crash interrupt restart busy joint expiry
setsid unshare --net --map-current-user --keep-caps -- bash -euo pipefail -c '
  [[ $(readlink /proc/self/ns/net) != "$origin_net" ]]
  [[ $(/usr/sbin/ip -o link show | wc -l) == 1 && -d /sys/class/net/lo ]]
  /usr/sbin/ip link set lo up
  for family in -4 -6; do
    routes=$(/usr/sbin/ip "$family" route show table all default)
    [[ -z $routes ]]
  done
  exec setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
    pg_virtualenv -t -v 16 -o listen_addresses=localhost -o "unix_socket_directories=$work/pg" bash -euo pipefail
' >"$work/pg.log" 2>&1 <<'PANEL' &
export PGHOST=127.0.0.1
createdb iceslab_product_access_test
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_product_access_test"
export ICESLAB_E4_AWG_GENERATION=lease ICESLAB_E4_AWG_BRIDGE_DIR="$work/bridge"
export ICESLAB_E4_AWG_AB_EXPIRY="$expiry" ICESLAB_E4_AWG_AB_JOINT="$joint" ICESLAB_E4_AWG_AB_RESTART="$restart" ICESLAB_E4_AWG_AB_BUSY="$busy"
export ICESLAB_E4_AWG_AB_INTERRUPT="$interrupt" ICESLAB_E4_AWG_AB_CRASH="$crash" ICESLAB_E4_AWG_AB="$ab" ICESLAB_E4_AWG_PAIRED="$paired" ICESLAB_E4_AWG_DUAL_TUNNEL="$dual" ICESLAB_E4_AWG_ENDPOINT="$endpoint"
if [[ $dual == 1 ]]; then export ICESLAB_E4_AWG_GENERATION=dual-lease; fi
cd apps/panel/parity
export ICESLAB_E4_AWG3_TUNNEL="$awg3" ICESLAB_E4_AWG_OUTAGE="$outage" ICESLAB_E4_AWG_TUNNEL="$tunnel"
budget=160s
if [[ $outage == 1 ]]; then budget=255s; fi
exec "$work/panel.test" -test.v -test.count=1 -test.timeout="$budget" -test.run '^TestE4AWGDeliveryPostgres$' >"$work/panel.log" 2>&1
PANEL
panel=$!
while [[ -n $node || -n $panel ]]; do
  rc=0
  wait -n -p finished || rc=$?
  [[ -n ${finished-} ]] || exit 1
  if kill -0 -- "-$finished" 2>/dev/null; then echo 'Residual process group' >&2; exit 1; fi
  if [[ $finished == "$panel" ]]; then panel=; elif [[ $finished == "$node" ]]; then node=; else exit 1; fi
  if (( rc != 0 )); then echo 'AWG scheduler pair failed' >&2; exit "$rc"; fi
done

python3 -I - "$work" "$outage" "$tunnel" "$ordered" "$awg3" "$dual" "$endpoint" "$paired" "$ab" "$crash" "$interrupt" "$restart" "$busy" "$joint" "$expiry" <<'PY'
import re
import sys
from pathlib import Path

work = Path(sys.argv[1])
panel = (work / "panel.log").read_text().splitlines()
node = (work / "node.log").read_text().splitlines()
events = [s for s in panel if s.strip().startswith(("===", "---", "PASS", "FAIL", "SKIP"))]
if (len(events) != 3 or events[0] != "=== RUN   TestE4AWGDeliveryPostgres"
        or not re.fullmatch(r"--- PASS: TestE4AWGDeliveryPostgres \([0-9.]+s\)", events[1])
        or panel[-1] != "PASS" or events[-1] != "PASS"):
    sys.exit("Incomplete panel run")
clock_lines = [s.strip() for s in panel if "AWG outage clock " in s]
if sys.argv[2] == "1":
    if len(clock_lines) != 1:
        sys.exit("Missing or duplicate outage clock measurement")
    clock = re.fullmatch(r"e4_awg_lease_outage_test\.go:[0-9]+: AWG outage clock "
                         r"remaining_ns=([0-9]+) wall_ns=([0-9]+) mono_ns=([0-9]+) peak_ns=([0-9]+)", clock_lines[0])
    if not clock:
        sys.exit("Malformed outage clock measurement")
    remaining, wall, mono, peak = map(int, clock.groups())
    if not (40_000_000_000 <= remaining <= 120_000_000_000
            and 0 <= min(wall, mono) <= 2_000_000_000
            and abs(wall-mono) <= peak <= 5_000_000_000):
        sys.exit("Invalid outage clock measurement")
    print("AWG outage clock interval only: remaining_ms=%d final_late_ms=%d peak_drift_ms=%d" %
          (remaining//1_000_000, min(wall, mono)//1_000_000, (peak+999_999)//1_000_000))
elif clock_lines:
    sys.exit("Unexpected outage clock measurement")
endpoint = sys.argv[7] == "1"
paired = sys.argv[8] == "1"
if sys.argv[9] == "1":
    if sys.argv[2:9] != ["0", "1", "1", "0", "0", "0", "1"]:
        sys.exit("Invalid single-input A/B mode")
    for marker in ("pause.connected", "paused", "paused.checked", "pair-cycle.checked"):
        p = work / "paired" / marker
        if not p.is_file() or p.is_symlink() or p.stat().st_mode & 0o777 != 0o600 or p.stat().st_size:
            sys.exit("Missing private A/B lifecycle checkpoint")
    for marker in ("before.ready", "before.listening", "before.committed", "before.configured", "before.probed", "pause", "pause.configured",
                   "pause.reopened", "pause.exit.reopened", "pause.rejected", "pause.foreign",
                   "pause.probed", "recovered", "resumed.ready", "resumed.listening", "resumed.committed", "resumed.configured", "entry.checked",
                   "before.exit.listening", "before.exit.configured", "pause.exit.configured",
                   "resumed.exit.listening", "resumed.exit.configured", "exit.checked"):
        p = work / "bridge" / ("ab-" + marker)
        if not p.is_file() or p.is_symlink() or p.stat().st_mode & 0o777 != 0o600 or p.stat().st_size:
            sys.exit("Missing private entry checkpoint")
    interrupted = sys.argv[11] == "1"
    restart = sys.argv[12] == "1"
    busy = sys.argv[13] == "1"
    joint = sys.argv[14] == "1"
    expiry = sys.argv[15] == "1"
    if expiry and not joint:
        sys.exit("Expiry requires a joint outage")
    for suffix in (".last", ".elapsed", ".elapsed.checked"):
        marker = work / "bridge" / ("ab-crash" + suffix)
        if marker.is_symlink() or marker.exists() != expiry or (expiry and (
                not marker.is_file() or marker.stat().st_mode & 0o777 != 0o600 or marker.stat().st_size)):
            sys.exit("Unexpected A/B expiry evidence")
    if joint:
        if not restart or sys.argv[10] != "1" or interrupted or busy:
            sys.exit("Invalid joint recovery mode")
        for marker in ("ab-crash.offline", "ab-crash.offline.checked"):
            m = work / "bridge" / marker
            if not m.is_file() or m.is_symlink() or m.stat().st_mode & 0o777 != 0o600 or m.stat().st_size:
                sys.exit("Missing joint stop checkpoint")
    if busy:
        if not restart:
            sys.exit("Invalid lock contention mode")
        for stage in ("busy", "busy-probed", "released", "scanned", "drained", "refreshed", "replayed"):
            m = work / "bridge" / f"ab-interrupted.{stage}"
            if not m.is_file() or m.is_symlink() or m.stat().st_mode & 0o777 != 0o600 or m.stat().st_size:
                sys.exit("Missing lock contention checkpoint")
    if restart:
        if interrupted == joint:
            sys.exit("Invalid panel restart mode")
        for phase in (("joint" if joint else "applying"), "withdrawn"):
            for stage in ("down", "verified"):
                m = work / "bridge" / f"ab-restart.{phase}.{stage}"
                if not m.is_file() or m.is_symlink() or m.stat().st_mode & 0o777 != 0o600 or m.stat().st_size:
                    sys.exit("Missing API or subscription restart checkpoint")
    if interrupted:
        if sys.argv[10] != "0":
            sys.exit("Invalid combined interruption")
        for suffix in ("ready", "listening", "exit.listening", "killed", "configured", "exit.configured",
                       "probed", "recovered", "closed", "exit.closed", "verified"):
            m = work / "bridge" / ("ab-interrupted." + suffix)
            if not m.is_file() or m.is_symlink() or m.stat().st_mode & 0o777 != 0o600 or m.stat().st_size:
                sys.exit("Missing apply interruption checkpoint")
    for rev in (("1", "2", "3") if interrupted else ("1", "2")):
        p = work / "bridge" / ("ab-closed-" + rev)
        if not p.is_file() or p.is_symlink() or p.stat().st_mode & 0o777 != 0o600 or p.stat().st_size != 64:
            sys.exit("Missing pre-exit closure witness")
        q = work / "bridge" / ("ab-exit-closed-" + rev)
        if not q.is_file() or q.is_symlink() or q.stat().st_mode & 0o777 != 0o600 or q.read_bytes() != p.read_bytes():
            sys.exit("Missing matching exit closure witness")
    expected = ["ab-snat revision=1 TCP=4 UDP=4"]
    for side in ("entry", "exit"):
        for state in ("open", "closed"):
            expected.append(f"ab-revoke {side} {state} B held=TCP+UDP fresh=TCP+UDP replies=2")
    expected.append("ab-pause peers=2 held-denied=1 new-denied=1 fallback-denied=1 survivor=1 tuples=8")
    if interrupted:
        for state in (("configured", "busy", "closed") if busy else ("configured", "closed")):
            expected.append(f"ab-interrupted {state} entry-denied=4 survivor=TCP+UDP")
    expected.append(f"ab-snat revision={3 if interrupted else 2} TCP=4 UDP=4")
    for phase, n in (("active", 2), ("refused", 2), ("awg-off", 1), ("private-off", 1), ("clean", 0)):
        for suffix in ("", ".json", ".configured", ".probed", ".checked", "-10.66.66.2.until", "-10.66.66.3.until"):
            p = work / "bridge" / ("ab-" + phase + suffix)
            if not p.is_file() or p.is_symlink() or p.stat().st_mode & 0o777 != 0o600:
                sys.exit("Missing A/B checkpoint")
        if phase in ("active", "refused", "awg-off"):
            expected.append(f"paired-{phase} VLESS=1 ordinary=1 subscriber=1 foreign=0 concurrent={int(n==2)} control-overlap=1")
        expected.append(f"ab-{phase} peers={n} UDP={n} TCP={n} held={n} denied={2-n}")
        if phase == "refused" and sys.argv[10] == "1":
            for suffix in ("", ".killed", ".exit.killed", ".live", ".closed", ".exit.closed", ".probed",
                           ".ready", ".exit.ready", ".rejected", ".checked", ".exit.checked", ".verified", ".done", ".exit.done", ".reconciled"):
                m = work / "bridge" / ("ab-crash" + suffix)
                if not m.is_file() or m.is_symlink() or m.stat().st_mode & 0o777 != 0o600 or m.stat().st_size:
                    sys.exit("Missing A/B crash checkpoint")
            if joint:
                expected.append("paired-joint VLESS=1 ordinary=1 subscriber=1 foreign=0 concurrent=1 control-overlap=1")
                if expiry:
                    expected.append("paired-expired VLESS=1 ordinary=1 subscriber=1 foreign=0 concurrent=0 control-overlap=1")
                    expected.append("ab-expiry timers=2 last-live=2 windows=2 entry-denied=12 exit-denied=4 survivor=TCP+UDP")
                expected.append("paired-isolated VLESS=1 ordinary=1 subscriber=1 foreign=0 concurrent=0 control-overlap=1")
            expected.append("ab-crash killed=2 live=2 restored-closed=2 tuples=8 replay=8 survivor=1")
            for side in ("entry", "exit"):
                expected.append(f"ab-revoke {side} recovered B held=TCP+UDP fresh=TCP+UDP replies=2")
        if phase == "awg-off":
            expected.append("paired-withdrawn VLESS=0 ordinary=1 subscriber=1 foreign=0 concurrent=0 control-overlap=1")
    expected.append("PASS two owners, one AWG input, three engines, cleanup")
    if node != expected:
        sys.exit("Incomplete A/B test")
    if expiry:
        print("PASS kernel cutoff before recovery, expired Prepare refused locally, both late revokes acknowledged")
    elif sys.argv[10] == "1":
        print("PASS reconciled route before device withdrawal, two inventory reads, two revoke receipts, both device deadlines unchanged")
    if busy:
        print("PASS River skipped one busy link, next job rolled it back, both revision-2 revokes replayed, survivor TCP+UDP")
    if joint:
        print("PASS four processes stopped together, old permit live, route closed before panel restart, VLESS and neighbor preserved")
    if restart:
        print("PASS API and sub restarted twice, original session, active CAS, anonymous RAW scopes verified")
    if interrupted:
        print("PASS interrupted after Exit ACK, scheduler rolled back both sides, stale apply denied, revision 3 active")
    print("PASS reopened both route journals, stale prepares rejected, mismatched entry receipt refused")
    if not expiry:
        print("PASS entry and exit mTLS, entry closed before exit twice, lost receipt 503, resume 409, registered recovery and stale revoke")
    print("PASS pair pause, entry and exit nft held/fresh TCP+UDP, survivor, renewal while paused, GRE journal conflict, explicit resume")
    print(*node, sep="\n")
    sys.exit(0)
if paired and (endpoint or sys.argv[6] != "1"):
    sys.exit("Invalid paired mode")
if endpoint and (sys.argv[2:5] != ["0", "1", "1"] or sys.argv[6] != "0"):
    sys.exit("Invalid endpoint test mode")
if sys.argv[6] == "1":
    if sys.argv[2:6] != ["0", "1", "1", "0"]:
        sys.exit("Invalid dual test mode")
    expected = []
    for phase, n in (("triple", 3), ("moved", 3), ("reduced", 2), ("v3", 1), ("clean", 0)):
        for suffix in ("", ".json", ".configured", ".probed", ".checked"):
            p = work / "bridge" / ("dual-" + phase + suffix)
            if not p.is_file() or p.is_symlink() or p.stat().st_mode & 0o777 != 0o600:
                sys.exit("Missing dual checkpoint")
        if paired and phase != "clean":
            expected.append(f"paired-{phase} VLESS=1 ordinary=1 subscriber=1 foreign=0 concurrent={int(phase != 'v3')}")
        expected.append(f"dual-{phase} peers={n} UDP={n} TCP={n} held={n} denied={3-n}")
        if paired and phase == "v3":
            expected.append("paired-withdrawn VLESS=0 ordinary=1 subscriber=1 foreign=0 concurrent=0")
    expected.append("PASS dual AWG 1.x+3.1 userspace, five engines, cleanup")
    if node != expected:
        sys.exit("Incomplete dual tunnel run")
    print(*node, sep="\n")
    sys.exit(0)
expected = ["before directions allowed=24 blocked=0"]
phases = [("active", 2), ("renewed", 2), ("reduced", 1)]
if endpoint:
    phases = [("active", 2), ("endpoint", 2), ("reimport", 2), ("reduced", 1)]
if sys.argv[2] == "1":
    phases.extend([("isolated", 1), ("last-live", 1), ("expired", 0), ("replayed", 0)])
phases.append(("withdrawn", 0))
for phase, count in phases:
    for suffix in ("", ".checked", ".probed"):
        p = work / "bridge" / ("lease-" + phase + suffix)
        if not p.is_file() or p.is_symlink() or p.stat().st_mode & 0o777 != 0o600:
            sys.exit("Missing phase marker")
    expected.extend((f"lease-{phase} directions allowed={8*count} blocked={24-8*count}",
                     f"lease-{phase} fresh TCP allowed={4*count} blocked={12-4*count}"))
    if sys.argv[2] == "1":
        expected.append(f"lease-{phase} fresh UDP directions allowed={4*count} blocked={12-4*count}")
        if phase == "last-live" and sys.argv[3] != "1":
            expected.append("lease-first-cutoff directions allowed=0 blocked=24")
            if len(node) <= len(expected) or node[len(expected)] not in {
                "lease-cutoff observation=between", "lease-cutoff observation=combined"
            }:
                sys.exit("Missing deadline observation")
            expected.append(node[len(expected)])
expected.append("PASS TestE4AWGDeviceMTLS scheduler v3 mTLS + nftables veth")
if sys.argv[3] == "1":
    outage, ordered, awg3 = (sys.argv[i] == "1" for i in (2, 4, 5))
    if (awg3 or outage) and not ordered:
        sys.exit("Missing ordered tunnel launcher")
    expected = ["AWG cold UDP A-in/A-out/B-in/B-out=1111"]
    if not node or node[0] != expected[0]:
        sys.exit("First UDP application datagram missed deadline")

    # Validate every measurement at its phase, without removing log lines.
    for tag, count in phases:
        if tag == "endpoint":
            expected.append("AWG endpoint changed, old route absent, credentials preserved")
        if tag == "reimport":
            expected.append("AWG incompatible key denied, neighbor live, profile reimported")
        if awg3 and count:
            expected.append(f"lease-{tag} AWG3 MTU=1376 DF delivered={4*count} oversized-rejected={2*count}")
        if outage and count:
            for client in ("AB" if count == 2 else "B"):
                if len(expected) >= len(node):
                    sys.exit("Missing UDP sample")
                line = node[len(expected)]
                sample = re.fullmatch(f"lease-{tag} {client} UDP echo=32/32 bytes=1200 "
                                      r"rtt-us p50=([1-9][0-9]*) p95=([1-9][0-9]*) max=([1-9][0-9]*)", line)
                if not sample or not int(sample[1]) <= int(sample[2]) <= int(sample[3]):
                    sys.exit("Invalid UDP sample")
                expected.append(line)
        if tag in ("expired", "replayed"):
            expected.append(f"lease-{tag} AWG peers=1 UDP=0 TCP=0 held=0 denied=2 encrypted-rx drops-both")
        else:
            expected.append(f"lease-{tag} AWG peers={count} UDP={count} TCP={count} held={count} denied={2-count}")
        if tag == "last-live":
            if len(expected) >= len(node) or node[len(expected)] not in {
                "lease-cutoff AWG encrypted-rx drops-both observation=between",
                "lease-cutoff AWG encrypted-rx drops-both observation=combined",
            }:
                sys.exit("Missing tunnel cutoff proof")
            expected.append(node[len(expected)])
    if ordered:
        expected.append(f"AWG startup offset=16 first-read={36 if awg3 else 32} engines=3")
    expected.append("PASS AmneziaWG userspace pair, handshake and peer counters, cleanup")
if node != expected:
    sys.exit("Incomplete node run")
print(*node, sep="\n")
PY
