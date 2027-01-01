#!/usr/bin/env bash
# Replay synthetic /sub responses and desired grants on one or two Xray adapters.
# The PG cluster stops before Xray starts. Only the synthetic VLESS fixture crosses over.
set -euo pipefail
umask 077
[[ $EUID != 0 ]] || { echo 'Run as a non-root user' >&2; exit 77; }
cd "$(dirname -- "$0")/../.."
dedicated_operator=0
case "$#" in
  0) ;;
  1) [[ $1 == --dedicated-operator ]] || { echo 'Only --dedicated-operator is supported' >&2; exit 2; }; dedicated_operator=1 ;;
  *) echo 'Only --dedicated-operator is supported' >&2; exit 2 ;;
esac
for tool in ip unshare setpriv pg_virtualenv createdb python3 go sha256sum setsid; do
  command -v "$tool" >/dev/null || { echo "Missing $tool" >&2; exit 77; }
done
for key in "${!PG@}" "${!ICESLAB_@}"; do unset "$key"; done
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
unset GOFLAGS
zip=${LOCAL_XRAY_ZIP:?set LOCAL_XRAY_ZIP to the pinned Linux amd64 Xray 26.3.27 archive}
[[ $zip == /* && -f $zip ]]
dir=$(mktemp -d /tmp/iceslab-u2.XXXXXXXX)
child=
cleanup() {
  local status=$?
  trap - EXIT
  trap '' INT TERM
  if [[ -n $child ]]; then
    # Each private stand starts its own session. Reap it before removing
    # the handoff, including on cancellation of only the top-level runner.
    kill -TERM -- "-$child" 2>/dev/null || kill -TERM "$child" 2>/dev/null || true
    wait "$child" 2>/dev/null || true
    if kill -0 -- "-$child" 2>/dev/null; then
      kill -KILL -- "-$child" 2>/dev/null || true
    fi
  fi
  rm -f -- "$dir"/{panel.test,node.test,xray,selection.json,panel.log,node.log,pg.log}
  rmdir -- "$dir" || status=1
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Read and verify the same bytes before extracting a single member.
python3 -I - "$zip" "$dir/xray" <<'PY'
import hashlib
import io
from pathlib import Path
import sys
import zipfile
data = Path(sys.argv[1]).read_bytes()
if hashlib.sha256(data).hexdigest() != "23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae":
    raise SystemExit("unexpected Xray archive")
with zipfile.ZipFile(io.BytesIO(data)) as archive:
    Path(sys.argv[2]).write_bytes(archive.read("xray"))
PY
chmod 700 "$dir/xray"
echo 'U2 building offline panel and node tests'
GOWORK="$PWD/go.work" go test -mod=readonly -buildvcs=false -c -o "$dir/panel.test" ./apps/panel/parity
(cd apps/node && GOWORK=off go test -mod=readonly -buildvcs=false -c -o "$dir/node.test" ./internal/server)

# Never print raw test logs. A failure may contain a synthetic client URI.
verify() {
  python3 -I - "$@" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys
file, status, *names = sys.argv[1:]
path = Path(file)
out = path.read_text(errors="replace") if path.exists() else ""
expected = Counter(names)
runs = Counter(re.findall(r"(?m)^[ \t]*=== RUN +(\S+)", out))
passes = Counter(re.findall(r"(?m)^[ \t]*--- PASS: +(\S+)", out))
if (status != "0" or runs != expected or passes != expected or out.splitlines()[-1:] != ["PASS"]
        or re.search(r"(?m)^[ \t]*(?:--- (?:FAIL|SKIP):|FAIL$)", out)):
    lines = sorted(set(re.findall(r"[\w-]+\.go:\d+", out)))[:8]
    raise SystemExit(f"FAIL {names[0]} status={status} run={sum(runs.values())} pass={sum(passes.values())} {lines}")
print("PASS", *names)
PY
}

rc=0
if (( dedicated_operator )); then
  panel_run='^(TestU2HandoffIsPrivateAndWriteOnce|TestE4DedicatedOperatorPostgres)$'
else
  panel_run='^(TestU2HandoffIsPrivateAndWriteOnce|TestE4HostSelectionPostgres)$/^narrow_legacy_squad_on_one_profile$'
fi
(
  cd apps/panel/parity
  exec setsid unshare --map-current-user --net --keep-caps -- /bin/bash -euc '
    ip link set lo up
    [[ $(ip -o link show | wc -l) == 1 ]]
    [[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
    exec setpriv --no-new-privs --inh-caps=-all --ambient-caps=-all --bounding-set=-all \
      env -i HOME="$HOME" PATH="$PATH" U2="$1" PANEL_RUN="$2" DEDICATED_OPERATOR="$3" pg_virtualenv -t -v 16 \
      -o listen_addresses=localhost -o "unix_socket_directories=$1" /bin/bash -euo pipefail
  ' u2-pg "$dir" "$panel_run" "$dedicated_operator" <<'PG'
export PGHOST=127.0.0.1
createdb iceslab_product_access_test
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://$PGUSER:$PGPASSWORD@127.0.0.1:$PGPORT/iceslab_product_access_test"
if [[ "$DEDICATED_OPERATOR" == 1 ]]; then
  export ICESLAB_DEDICATED_HANDOFF="$U2/selection.json"
else
  export ICESLAB_U2_HANDOFF="$U2/selection.json"
fi
"$U2/panel.test" -test.v -test.count=1 -test.timeout=90s \
  -test.run "$PANEL_RUN" \
  >"$U2/panel.log" 2>&1
PG
) >"$dir/pg.log" 2>&1 &
child=$!
wait "$child" || rc=$?
child=
if (( dedicated_operator )); then
  verify "$dir/panel.log" "$rc" TestU2HandoffIsPrivateAndWriteOnce TestE4DedicatedOperatorPostgres
else
  verify "$dir/panel.log" "$rc" TestU2HandoffIsPrivateAndWriteOnce TestE4HostSelectionPostgres \
    TestE4HostSelectionPostgres/narrow_legacy_squad_on_one_profile
fi
[[ -s $dir/selection.json && ! -L $dir/selection.json && $(stat -c %a "$dir/selection.json") == 600 ]]

rc=0
node_test=TestLiveU2HostSelection
handoff_name=ICESLAB_U2_HANDOFF
if (( dedicated_operator )); then
  node_test=TestLiveDedicatedOperatorScope
  handoff_name=ICESLAB_DEDICATED_HANDOFF
fi
(
  cd apps/node/internal/server
  exec setsid env -i HOME="$dir" PATH="$PATH" XRAY_BIN="$dir/xray" \
    ICESLAB_DIRECT_PRODUCT_PARENT_NET_NS="$(readlink /proc/self/ns/net)" \
    ICESLAB_DIRECT_PRODUCT_PARENT_USER_NS="$(readlink /proc/self/ns/user)" \
    ICESLAB_DIRECT_PRODUCT_LIVE=1 "$handoff_name=$dir/selection.json" \
    unshare -Urn --pid --fork --kill-child /bin/bash -euc '
      [[ $(ip -o link show | wc -l) == 1 ]]
      [[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
      ip link set lo up
      ip address add 192.0.2.48/32 dev lo
      ip address add 192.0.2.49/32 dev lo
      exec "$1/node.test" -test.v -test.count=1 -test.timeout=120s -test.run "^$2$"
    ' u2-node "$dir" "$node_test"
) >"$dir/node.log" 2>&1 &
child=$!
wait "$child" || rc=$?
child=
verify "$dir/node.log" "$rc" "$node_test"
if (( dedicated_operator )); then
  echo 'PASS dedicated operator scope: 1 node, 6 phases initial/reserved/expired/withdrawing/released/resold, 2 users, 2 ports, 4 attempts per user and port per phase, independent control'
else
  echo 'PASS U2 local replay: 2 users, 3 bindings, 4 stages'
fi
