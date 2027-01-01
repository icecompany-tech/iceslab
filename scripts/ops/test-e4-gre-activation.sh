#!/usr/bin/env bash
# Run the panel parity binary in the preconfigured private netns from CI.
set -euo pipefail
umask 077
[[ $EUID != 0 && $# == 1 && $1 == /* && -x $1 ]]
[[ $(ip -o link show | wc -l) == 1 ]]
ip -o link show dev lo | grep -E '<[^>]*UP' >/dev/null
[[ -z $(ip -4 route show default) && -z $(ip -6 route show default) ]]
for octet in 11 12 13 14 15 16 17; do
  ip -4 -o addr show dev lo | awk '{print $4}' | grep -Fx "192.0.2.$octet/32" >/dev/null
done
[[ $(ip -4 -o addr show dev lo | wc -l) == 8 ]]
for key in "${!PG@}" "${!ICESLAB_@}"; do unset "$key"; done

cd "$(dirname -- "$0")/../../apps/panel/parity"
tmp=$(mktemp -d /tmp/iceslab-gre.XXXXXXXX)
trap 'rm -f -- "$tmp"/{activation,r2,pg}.log; rmdir -- "$tmp"' EXIT
export GRE_TEST_BINARY="$1" GRE_TEST_TMP="$tmp"
code=0
pg_virtualenv -t -v 16 -o "unix_socket_directories=$tmp" -o listen_addresses=localhost \
  /bin/bash -euo pipefail >"$tmp/pg.log" 2>&1 <<'PG' || code=$?
export PGHOST=127.0.0.1
createdb iceslab_gre_activation_test
createdb iceslab_gre_r2_test
base="postgres://$PGUSER:$PGPASSWORD@$PGHOST:$PGPORT"
ICESLAB_GRE_ACTIVATION_TEST_DATABASE_URL="$base/iceslab_gre_activation_test" \
  "$GRE_TEST_BINARY" -test.v -test.count=1 -test.timeout=2m \
  -test.run '^TestGREActivationStandGateAndMTLSReadiness$' >"$GRE_TEST_TMP/activation.log" 2>&1
ICESLAB_GRE_R2_TEST_DATABASE_URL="$base/iceslab_gre_r2_test" \
  "$GRE_TEST_BINARY" -test.v -test.count=1 -test.timeout=2m \
  -test.run '^TestGREP2APIStandRejectsUnappliedGRE$' >"$GRE_TEST_TMP/r2.log" 2>&1
PG

# Raw logs can contain test credentials. Report only counters and source locations.
python3 -I - "$tmp" "$code" <<'PY'
from collections import Counter
from pathlib import Path
import re
import sys

def verify(filename, parent, children):
    path = Path(sys.argv[1]) / filename
    log = path.read_text(errors="replace") if path.exists() else ""
    expected = Counter([parent] + [parent + "/" + name for name in children])
    runs = Counter(re.findall(r"(?m)^[ \t]*=== RUN +(\S+)", log))
    passed = Counter(re.findall(r"(?m)^[ \t]*--- PASS: +(\S+)", log))
    rejected = re.search(r"(?m)^[ \t]*(?:--- (?:FAIL|SKIP):|FAIL$)", log)
    if runs != expected or passed != expected or rejected or log.splitlines()[-1:] != ["PASS"]:
        where = sorted(set(re.findall(r"[\w-]+\.go:\d+", log)))[:8]
        raise SystemExit(f"FAIL {parent} runs={sum(runs.values())} passes={sum(passed.values())} {where}")
    print(f"PASS {parent} ({len(children)} subtests)")

verify("activation.log", "TestGREActivationStandGateAndMTLSReadiness", [
    "two_endpoints_are_independently_ready_over_verified_mTLS",
    "wrong_readiness_is_rejected_before_intent",
    "legacy_node_with_tunnel_and_apply_but_no_renewal_is_ineligible",
    "released_agent_refuses_traffic_intent",
    "operator_GRE_activation_follows_the_production_admission_gate",
    "VLESS_hy2_and_TUIC_require_the_multi-protocol_capability",
    "mixed_multi-protocol_versions_fail_closed_before_any_effect",
    "hysteria_entry_uses_the_bound_GRE_listener",
    "second_squad_token_cannot_write_cascades",
    "operator_stand_subscription_path_never_exposes_internals",
])
verify("r2.log", "TestGREP2APIStandRejectsUnappliedGRE", [
    "GET_nodes_ready", "GET_nodes_ready-peer", "GET_nodes_legacy",
])
if int(sys.argv[2]) != 0:
    raise SystemExit("GRE private PostgreSQL process failed")
PY
