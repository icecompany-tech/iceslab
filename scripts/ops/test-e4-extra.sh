#!/usr/bin/env bash
# Additional E4 integration checks. No deployment or externally supplied DSNs.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
if (( EUID == 0 )); then echo "Run as an unprivileged Linux user" >&2; exit 77; fi
for tool in pg_virtualenv createdb go python3; do
  command -v "$tool" >/dev/null || { echo "Missing $tool" >&2; exit 77; }
done
for key in ${!PG@}; do unset "$key"; done
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off'
unset GOFLAGS
export GOWORK="$PWD/go.work"
unset ICESLAB_E4_BRIDGE_DIR ICESLAB_E4_SHARED_BRIDGE_DIR ICESLAB_E4_HANDOFF_FILE
# Each operator fixture requires a fresh database with this exact name.
for suite in catalog recovery; do
export suite
pg_virtualenv -t -v 16 -o listen_addresses=localhost bash -euo pipefail <<'RUN'
export PGHOST=127.0.0.1
base="postgres://127.0.0.1:${PGPORT:?}"
createdb iceslab_product_access_test
export ICESLAB_NATIVEGRE_RIVER_TEST_DATABASE_URL="$base/iceslab_nativegre_river_test?sslmode=disable"
export ICESLAB_NATIVEGRE_TEST_DATABASE_URL="$base/iceslab_nativegre_test?sslmode=disable"
export ICESLAB_IP_CHECKS_TEST_DATABASE_URL="$base/iceslab_ip_checks_test"
export ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="$base/iceslab_product_access_test"
export ICESLAB_E4_OFFLINE_CHECKS=1

check() {
  local package="$1" name="$2"
  go test -buildvcs=false -count=1 -timeout=150s -json "./apps/panel/$package" -run "^$name$" |
    python3 -I -c '
import collections,json,re,sys
root = sys.argv[1]
required = {root}
if root == "TestIsolatedExamples":
    required.update(root + "/" + part for part in ("entry", "entry_mismatch", "nat", "region", "region_mismatch", "marker", "captcha", "observer_timeout"))
if root == "TestNativeGREConcurrentAdmissionPostgres":
    required.update(root + "/" + part for part in ("same_pair", "reversed_roles_on_shared_nodes", "same_pair_with_disjoint_replacement_nodes"))
if root == "TestE4IPCheckOperatorPostgres":
    required.update(root + "/" + part for part in ("session_required", "create_all_observe_checks", "country_cas_update_and_history", "origin_and_strict_payload_rejections", "audit_failure_rolls_back_definition", "detached_and_unknown_address_errors"))
runs, passes = collections.Counter(), collections.Counter()
bad = False
for line in sys.stdin:
    event = json.loads(line)
    name, action = event.get("Test"), event["Action"]
    if action in ("skip", "fail", "build-fail"):
        print(action, name or root)
        bad = True
    if not name:
        continue
    if action == "run":
        runs[name] += 1
    if action == "pass":
        passes[name] += 1
    if action == "output":
        # Keep credentials, full API responses and subscriber data out of logs.
        location = re.search(r"\b([a-zA-Z0-9_]+_test\.go:[0-9]+):",event["Output"])
        if location and not re.search(r"_duration=|database_cooldown_wait=",event["Output"]):
            print("test_location",location.group(1))
        if "deadline exceeded" in event["Output"] or "Client.Timeout" in event["Output"]:
            print("deadline_exceeded",root)
        failed = re.search(r"\b(e4_shared_recovery_load_test\.go:[0-9]+): (load recovery (?:preview|commit): HTTP|second batch after cooldown:) ([1-5][0-9]{2}) \(([A-Z_]{0,64})\)", event["Output"])
        if failed:
            print("recovery_error", *failed.groups())
        match = re.search(r"\b(?:(?:preview|next_preview|commit)_http_duration|database_cooldown_wait)=[0-9.]+(?:ms|s)", event["Output"])
        if match:
            print(match.group(0))
if bad or not required.issubset(runs) or runs != passes or any(n!=1 for n in runs.values()):
    sys.exit("Missing, skipped or unsuccessful test in " + root)
print("PASS",root)
' "$name"
}
if [[ "$suite" == recovery ]]; then
  check parity TestE4SharedRecoveryLoadPostgres
  exit 0
fi
createdb iceslab_nativegre_river_test
createdb iceslab_nativegre_test
createdb iceslab_ip_checks_test
check internal/app TestIPCheckStrictInput
check internal/provisioning/ipchecks TestIsolatedExamples
check internal/provisioning/ipchecks TestIPChecksPostgres
check internal/provisioning/nativegre TestNativeGREConcurrentAdmissionPostgres
check internal/app TestNativeGRERecoveryRiverPostgres
check parity TestE4IPCheckOperatorPostgres
RUN
done
