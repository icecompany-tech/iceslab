#!/usr/bin/env bash
# Replay the synthetic panel history in the node's config-only AWG adapter.
# Does not create an interface, enable a capability, or contact an agent.
set -euo pipefail
umask 077
cd "$(dirname "$0")/../.."
if (( EUID == 0 )); then echo "Run as an unprivileged Linux user" >&2; exit 77; fi
for tool in pg_virtualenv createdb dropdb go python3 mktemp setsid; do
  command -v "$tool" >/dev/null || { echo "Missing $tool" >&2; exit 77; }
done
for key in ${!PG@}; do unset "$key"; done
unset GOFLAGS ICESLAB_AWG_DEVICES_TEST_DATABASE_URL ICESLAB_AWG_RIVER_TEST_DATABASE_URL
export GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GONOPROXY=none GOPRIVATE=none GOVCS='*:off'
export GOWORK="$PWD/go.work"
work=$(mktemp -d /tmp/iceslab-awg-devices.XXXXXXXX)
export ICESLAB_E4_AWG_SNAPSHOT_FILE="$work/sets.json"
cleanup() {
  rm -f -- "$work/port-clock.jsonl" "$work/port-authority.jsonl" "$work/pair.jsonl" "$work/pair-schema.jsonl" "$work/pair-source.jsonl" "$work/device-only.jsonl" "$work/rollback.jsonl" "$work/peer-unit.jsonl" "$work/peer-compare.jsonl" "$work/peer-route.jsonl" "$work/owner-sdk.jsonl" "$work/owner-settings.jsonl" "$work/owner-command.jsonl" "$work/sets.json" "$work/startup.jsonl" "$work/panel.jsonl" "$work/node.jsonl" "$work/adapter.jsonl" "$work/pg.log" "$work/access.jsonl" "$work/transport.jsonl" "$work/wire.jsonl" "$work/reconcile.jsonl" "$work/lease.jsonl" "$work/reissue.jsonl" "$work/version.jsonl" "$work/river.jsonl" "$work/export.jsonl"
  rmdir -- "$work"
}
runner_pid=
forward_signal() {
  trap '' INT TERM
  if [[ -n "$runner_pid" ]]; then
    # Only our isolated group. Let pg_virtualenv remove its cluster before
    # deleting the test logs and snapshot directory.
    kill -TERM -- "-$runner_pid" 2>/dev/null || kill -TERM "$runner_pid" 2>/dev/null || true
    wait "$runner_pid" 2>/dev/null || true
  fi
  exit 143
}
trap cleanup EXIT
trap forward_signal INT TERM

verify() {
  python3 -I - "$@" <<'PY'
from collections import Counter
import json, re, sys
path, package, *expected = sys.argv[1:]
required = set(expected)
if expected == ["TestAWGDevicesPostgres", "TestAWGOwnerAssertionWindow"]:
    required.update(expected[0] + "/" + sub for sub in (
        "concurrent_legacy_and_device_allocation", "concurrent_device_reservations",
        "all_enabled_bindings_must_share_the_profile_pool_and_gateway", "AWG_device_limit_preserves_exact_replay", "PSK_commitment_survives_restart_and_revoke"))
    required.add("TestAWGOwnerAssertionWindow/negative_issue_revision")
if expected == ["TestDeviceOnlyAWGSubscription"]:
    required.update(expected[0] + "/" + sub for sub in ("foreign_owner", "foreign_profile", "absent_marker"))
if expected == ["TestPairedExitLeasePostgres"]:
    required.update(expected[0] + "/" + sub for sub in (
        "pair_is_atomic_and_protocol_scoped", "ttl_starts_after_node_lock",
        "pair_vs_pair_competition", "pair_vs_solo_competition", "replay_vs_occupied_ip"))
if expected == ["TestExitLeasePairSchemaPostgres"]:
    required.update(expected[0] + "/" + sub for sub in (
        "orphan_is_rejected_at_commit", "foreign_address", "same_protocol", "foreign_owner",
        "foreign_user", "foreign_node", "foreign_candidate", "operation_key_change",
        "owner_change", "user_change", "node_change", "candidate_change", "address_change",
        "single_cannot_occupy_a_paired_address", "protocol_transition_is_rejected",
        "breaking_reciprocal_link_is_rejected", "released_first_shoulder_cannot_be_sold_again"))
if expected == ["TestAWGPeerRoutePostgres"]:
    required.update(expected[0] + "/" + sub for sub in (
        "target_active", "target_applying", "target_withdrawing", "target_withdrawn",
        "legacy_allocation_precedes_device_marker", "stale_device_revision", "foreign_owner", "foreign_profile", "foreign_node", "foreign_binding", "foreign_device"))
if expected == ["TestAWGOwnerVersionPostgres"]:
    required.update(expected[0] + "/" + sub for sub in (
        "issue_requires_the_selected_revision", "revoke_while_the_agent_ACK_is_in_flight"))
if "TestDeviceLeaseReductionKeepsExactDeadline" in required:
    required.update("TestDeviceLeaseReductionKeepsExactDeadline/" + sub for sub in (
        "success", "lost_fence_reply", "failed_journal", "extension_refused", "changed_address"))
if "TestDeviceLeaseLifecycle" in required:
    required.update("TestDeviceLeaseLifecycle/" + sub for sub in (
        "restart", "stop", "retire", "account", "mutate", "invalid_replacement", "late_renewal", "lost_close", "lost_receipt",
        "rollback", "emergency_stop", "dirty_receipt"))
if "TestOwnerApprovalRefusals" in required:
    required.update("TestOwnerApprovalRefusals/" + sub for sub in (
        "expiry", "cancel", "restart", "relink", "timeout", "write-conflict", "malformed"))
if expected == ["TestAWGReconcilePostgres"]:
    required.update(expected[0] + "/" + sub for sub in (
        "explicit_issue_scope", "ack_fence", "ack_fence/access_locks", "ack_fence/shared_squad", "ack_fence/membership", "ack_fence/device"))
if "TestAWGPortInstallAuthority" in required:
    required.update("TestAWGPortInstallAuthority/" + sub for sub in (
        "installation", "id", "version", "lease", "lease-version", "short-lease", "device", "local", "peer",
        "transport", "range", "shift", "generation", "entry", "revision", "attempt", "link", "plan", "same-second"))
if "TestAWGAccountRetiredKeyRequiresExactPriorState" in required:
    required.update("TestAWGAccountRetiredKeyRequiresExactPriorState/" + sub for sub in (
        "no-change", "server", "port", "other-peer", "other-address", "shared-address", "withdrawal", "ignored-removal", "failed-sync", "read-only"))
strict_top_level = expected in (["TestAWGDeviceLeasePostgres"], ["TestAWGReissueCredentialsFencesPreviousKeyPostgres"])
runs, passes = Counter(), Counter()
package_pass = 0
bad = False
with open(path, encoding="utf-8") as stream:
    for line in stream:
        event = json.loads(line)
        name, action = event.get("Test"), event["Action"]
        if action in ("fail", "skip", "build-fail") or event.get("Package") != package:
            bad = True
        if not name:
            package_pass += action == "pass"
        elif action == "run":
            runs[name] += 1
        elif action == "pass":
            passes[name] += 1
        elif action == "output":
            source = re.search(r"([A-Za-z0-9_]+_test\.go:[0-9]+):",event["Output"])
            if source:
                print("test_location",source.group(1))
if (bad or package_pass != 1 or runs != passes or any(v != 1 for v in runs.values())
        or (strict_top_level and set(runs) != set(expected))
        or not required.issubset(runs) or {k for k in runs if "/" not in k} != set(expected)):
    sys.exit("FAIL required AWG checks")
print("PASS", *expected)
PY
}

CGO_ENABLED=1 go test -race -mod=readonly -buildvcs=false -count=1 -timeout=90s -json ./apps/panel/awgowner >"$work/owner-sdk.jsonl"
verify "$work/owner-sdk.jsonl" github.com/icecompany-tech/iceslab/apps/panel/awgowner \
  TestMiniUPnPDRouter TestRouterPortApproval TestOneOwnerClick TestOwnerApprovalClock TestOwnerApprovalRefusals TestOwnerInvalidDeviceBeforeLookup \
  TestOwnerTransportTLSAndPin TestOwnerTransportRefusesUnsafeConfiguration TestOwnerPostResponseContract \
  TestPositiveFieldIsStrict TestParseIssueGenerationAndPSK TestParseIssueRejectsMismatchesAndMalformedMaterial
go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./apps/panel/internal/platform/settings \
  -run '^TestAWG(OwnerFromEnv|PortLookupFromEnv$)' >"$work/owner-settings.jsonl"
verify "$work/owner-settings.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/platform/settings \
  TestAWGOwnerFromEnv TestAWGOwnerFromEnvRequiresEverySetting TestAWGOwnerFromEnvRejectsInvalidSettings TestAWGOwnerFromEnvUsesStandDatabaseGuard TestAWGPortLookupFromEnv
go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./apps/panel/cmd/iceslab \
  -run '^TestAWG(OwnerCommand|PortLookupCommand)$' >"$work/owner-command.jsonl"
verify "$work/owner-command.jsonl" github.com/icecompany-tech/iceslab/apps/panel/cmd/iceslab TestAWGOwnerCommand TestAWGPortLookupCommand

go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./apps/panel/internal/provisioning/awgdevices \
  -run '^TestResolveConfirmedPeerInvalidReference$' >"$work/peer-unit.jsonl"
verify "$work/peer-unit.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/awgdevices TestResolveConfirmedPeerInvalidReference
CGO_ENABLED=1 go test -race -mod=readonly -buildvcs=false -count=1 -timeout=90s -json ./apps/panel/internal/provisioning/nativegre \
  -run '^Test(NativeGREApplyAfter(OneWriter|StaleOrDenied)|NativeGREInventory(Window|AfterPrepare|Replacement)|AWGBindingGrantVersion|AWGBindingStaleProofIsSweepMarker|AWGRouteInventoryAfterRecovery)$' >"$work/peer-compare.jsonl"
verify "$work/peer-compare.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/nativegre \
  TestNativeGREApplyAfterOneWriter TestNativeGREApplyAfterStaleOrDenied TestNativeGREInventoryWindow TestNativeGREInventoryAfterPrepare TestNativeGREInventoryReplacement TestAWGBindingGrantVersion TestAWGBindingStaleProofIsSweepMarker TestAWGRouteInventoryAfterRecovery
panel=internal/provisioning/awgdevices
set +m
setsid pg_virtualenv -t -v 16 -o listen_addresses=localhost -o "unix_socket_directories=$work" bash -euo pipefail >"$work/pg.log" 2>&1 <<'RUN' &
export PGHOST=127.0.0.1
createdb iceslab_awg_devices_test
export ICESLAB_AWG_DEVICES_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_awg_devices_test?sslmode=disable"
go test -mod=readonly -buildvcs=false -count=1 -timeout=150s -json ./apps/panel/internal/provisioning/awgdevices \
  -run '^(TestAWGDevicesPostgres|TestAWGOwnerAssertionWindow)$' >"${ICESLAB_E4_AWG_SNAPSHOT_FILE%/*}/panel.jsonl"
createdb iceslab_product_admissions_test
export ICESLAB_PRODUCT_ADMISSIONS_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_product_admissions_test"
go test -mod=readonly -buildvcs=false -count=1 -timeout=90s -json ./apps/panel/internal/subscribers/contract \
  -run '^(TestAWGDevice|TestLockAWGDeviceOwnerRejectsIncompleteIdentity$)' >"${ICESLAB_E4_AWG_SNAPSHOT_FILE%/*}/access.jsonl"
logs=${ICESLAB_E4_AWG_SNAPSHOT_FILE%/*}
unset ICESLAB_E4_AWG_SNAPSHOT_FILE ICESLAB_PRODUCT_ADMISSIONS_TEST_DATABASE_URL
# Reuse the guarded name in this disposable cluster, never the fixture state.
dropdb iceslab_awg_devices_test
createdb iceslab_awg_devices_test
go test -mod=readonly -buildvcs=false -count=1 -timeout=110s -json ./apps/panel/internal/provisioning/awgdevices \
  -run '^TestAWGReconcilePostgres$' >"$logs/reconcile.jsonl"
dropdb iceslab_awg_devices_test
createdb iceslab_awg_devices_test
export ICESLAB_AWG_DEVICES_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_awg_devices_test?sslmode=disable"
go test -mod=readonly -buildvcs=false -count=1 -timeout=110s -json ./apps/panel/internal/provisioning/awgdevices \
  -run '^TestAWGDeviceLeasePostgres$' >"$logs/lease.jsonl"
dropdb iceslab_awg_devices_test
createdb iceslab_awg_devices_test
export ICESLAB_AWG_DEVICES_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_awg_devices_test?sslmode=disable"
go test -mod=readonly -buildvcs=false -count=1 -timeout=110s -json ./apps/panel/internal/provisioning/awgdevices \
  -run '^TestAWGReissueCredentialsFencesPreviousKeyPostgres$' >"$logs/reissue.jsonl"
dropdb iceslab_awg_devices_test
createdb iceslab_awg_devices_test
go test -mod=readonly -buildvcs=false -count=1 -timeout=110s -json ./apps/panel/internal/provisioning/awgdevices   -run '^TestAWGOwnerVersionPostgres$' >"$logs/version.jsonl"
dropdb iceslab_awg_devices_test
createdb iceslab_awg_devices_test
go test -mod=readonly -buildvcs=false -count=1 -timeout=110s -json ./apps/panel/internal/provisioning/awgdevices \
  -run '^TestAWGPeerRoutePostgres$' >"$logs/peer-route.jsonl"
unset ICESLAB_AWG_DEVICES_TEST_DATABASE_URL
createdb iceslab_awg_rollback_test
ICESLAB_AWG_ROLLBACK_TEST_DATABASE_URL="postgres://127.0.0.1:$PGPORT/iceslab_awg_rollback_test" \
  go test -mod=readonly -buildvcs=false -count=1 -timeout=90s -json ./apps/panel/internal/platform/schema \
  -run '^TestAWGRouteRollbackPostgres$' >"$logs/rollback.jsonl"
createdb iceslab_paired_lease_test
ICESLAB_PAIRED_LEASE_TEST_DATABASE_URL="postgres://127.0.0.1:$PGPORT/iceslab_paired_lease_test?sslmode=disable" \
  go test -mod=readonly -buildvcs=false -count=1 -timeout=90s -json ./apps/panel/internal/provisioning/exitrights \
  -run '^TestPairedExitLeasePostgres$' >"$logs/pair.jsonl"
createdb iceslab_pair_schema_test
ICESLAB_PAIR_SCHEMA_TEST_DATABASE_URL="postgres://127.0.0.1:$PGPORT/iceslab_pair_schema_test" \
  go test -mod=readonly -buildvcs=false -count=1 -timeout=90s -json ./apps/panel/internal/platform/schema \
  -run '^TestExitLeasePairSchemaPostgres$' >"$logs/pair-schema.jsonl"
createdb iceslab_product_access_test
ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL="postgres://127.0.0.1:$PGPORT/iceslab_product_access_test" \
  go test -mod=readonly -buildvcs=false -count=1 -timeout=90s -json ./apps/panel/parity \
  -run '^TestE4PairedSourcePostgres$' >"$logs/pair-source.jsonl"
createdb iceslab_awg_river_test
export ICESLAB_AWG_RIVER_TEST_DATABASE_URL="postgres://127.0.0.1:${PGPORT:?}/iceslab_awg_river_test"
go test -mod=readonly -buildvcs=false -count=1 -timeout=115s -json ./apps/panel/internal/app \
  -run '^(TestScheduledAWGRecoveryPostgres|TestAWGDevicesWorkerRegistration|TestAWGPortCleanupWorkerRegistration|TestAWGPortInstallWorkerRegistration|TestAWGPortArmWindow|TestAWGPortLookupRefusals|TestReconcileAWGDevicesRejectsMissingDependencies|TestAWGOwnerHandlerDefaultDeniesUntrustedTLS|TestParseOwnerIssueStrictVersioned|TestAWGOwnerVersionPinnedLookup|TestAWGOwnerRequestScope|TestAWGOwnerRouterRequest|TestAWGOwnerMutationsRejectUnversioned|TestTelegramOwnerEditOrigin|TestAWGPeerGrantInput|TestNativeGREPairInput|TestAWGPeerSweep.*)$' >"$logs/river.jsonl"
RUN
runner_pid=$!
if wait "$runner_pid"; then pg_status=0; else pg_status=$?; fi
runner_pid=
if (( pg_status != 0 )); then
  if [[ -s "$work/panel.jsonl" ]]; then verify "$work/panel.jsonl" "github.com/icecompany-tech/iceslab/apps/panel/$panel" TestAWGDevicesPostgres TestAWGOwnerAssertionWindow || true; fi
  for log in pair pair-schema pair-source access reconcile lease reissue version peer-route rollback river; do
    if [[ -s "$work/$log.jsonl" ]]; then grep -oE '[a-z_]+_test\.go:[0-9]+:' "$work/$log.jsonl" | sort -u >&2 || true; fi
  done
  echo "FAIL temporary PostgreSQL rehearsal" >&2
  exit 1
fi
verify "$work/panel.jsonl" "github.com/icecompany-tech/iceslab/apps/panel/$panel" TestAWGDevicesPostgres TestAWGOwnerAssertionWindow
verify "$work/reconcile.jsonl" "github.com/icecompany-tech/iceslab/apps/panel/$panel" TestAWGReconcilePostgres
verify "$work/lease.jsonl" "github.com/icecompany-tech/iceslab/apps/panel/$panel" TestAWGDeviceLeasePostgres
verify "$work/reissue.jsonl" "github.com/icecompany-tech/iceslab/apps/panel/$panel" TestAWGReissueCredentialsFencesPreviousKeyPostgres
verify "$work/version.jsonl" "github.com/icecompany-tech/iceslab/apps/panel/$panel" TestAWGOwnerVersionPostgres
verify "$work/peer-route.jsonl" "github.com/icecompany-tech/iceslab/apps/panel/$panel" TestAWGPeerRoutePostgres
verify "$work/pair.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/provisioning/exitrights TestPairedExitLeasePostgres
verify "$work/pair-schema.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema TestExitLeasePairSchemaPostgres
verify "$work/pair-source.jsonl" github.com/icecompany-tech/iceslab/apps/panel/parity TestE4PairedSourcePostgres
go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./apps/panel/internal/delivery/mirror \
  -run '^TestDeviceOnlyAWGSubscription$' >"$work/device-only.jsonl"
verify "$work/device-only.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/mirror TestDeviceOnlyAWGSubscription
verify "$work/rollback.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/platform/schema TestAWGRouteRollbackPostgres
verify "$work/river.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/app \
  TestScheduledAWGRecoveryPostgres TestAWGDevicesWorkerRegistration TestAWGPortCleanupWorkerRegistration TestAWGPortInstallWorkerRegistration TestAWGPortArmWindow TestAWGPortLookupRefusals TestReconcileAWGDevicesRejectsMissingDependencies TestAWGOwnerHandlerDefaultDeniesUntrustedTLS TestParseOwnerIssueStrictVersioned TestAWGOwnerVersionPinnedLookup TestAWGOwnerRequestScope TestAWGOwnerRouterRequest TestAWGOwnerMutationsRejectUnversioned TestTelegramOwnerEditOrigin TestAWGPeerGrantInput TestNativeGREPairInput TestAWGPeerSweepAdvancesFullPageAndResetsAfterPartialPage TestAWGPeerSweepContinuesAfterLinkErrorsAndRedactsDetails TestAWGPeerSweepStopsBeforeNextLinkOnCancellation
go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./apps/panel/internal/delivery/render -run '^(TestAWGDeviceExport|TestAWGRouterProfileUpdate$|TestAWGRouterProfilePSKChangeRequiresReimport$)' >"$work/export.jsonl"
verify "$work/export.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/render \
  TestAWGRouterProfileUpdate TestAWGRouterProfilePSKChangeRequiresReimport TestAWGDeviceExportPSKIsInLocalPeerConfigAndQR TestAWGDeviceExportRejectsPSKWithoutPairOrWithKeyCollision TestAWGDeviceExportEndpointValidation TestAWGDeviceExportMatchesWGConfAndProducesPNG TestAWGDeviceExportGeneration3MatchesWGConfAndProducesPNG TestAWGDeviceExportGeneration3Bounds TestAWGDeviceExportRejectsInvalidGeneration3Material TestAWGDeviceExportRejectsUntrustedOrInjectedMaterialWithoutPartialOutput
[[ -f "$work/sets.json" && ! -L "$work/sets.json" && -s "$work/sets.json" ]] || { echo "FAIL missing snapshots" >&2; exit 1; }

verify "$work/access.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract \
  TestAWGDeviceAccessPostgres TestAWGDeviceAccessDeadlineFailsClosed TestAWGDeviceAccessRejectsMissingTransaction TestAWGDeviceSubscriberEligibility TestAWGDeviceServingBinding TestAWGDeviceNetworksAgree TestAWGDeviceAccessLockRefusals TestLockAWGDeviceOwnerRejectsIncompleteIdentity
go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./packages/contract \
  -run '^(TestAWGDeviceSnapshot|TestAWGDeviceLease)' >"$work/wire.jsonl"
verify "$work/wire.jsonl" github.com/icecompany-tech/iceslab/packages/contract \
  TestAWGDeviceSnapshotValidation TestAWGDeviceSnapshotDigestUsesRawJSONBytes TestAWGDeviceSnapshotPSKCommitments \
  TestAWGDeviceLeaseBounds TestAWGDeviceLeaseACK TestAWGDeviceLeaseUsesEarlierAccountDeadline
go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./apps/panel/internal/fleet/contract \
  -run '^(TestAWGDevicesTransport|TestAWGDeviceLeaseTransport|TestAWG3DeviceCoreReport$)' >"$work/transport.jsonl"
verify "$work/transport.jsonl" github.com/icecompany-tech/iceslab/apps/panel/internal/fleet/contract \
  TestAWG3DeviceCoreReport TestAWGDevicesTransportUsesPinnedMTLSAndRawDigest TestAWGDevicesTransportRejectsUnsupportedStaleAndMalformedACK \
  TestAWGDeviceLeaseTransport TestAWGDeviceLeaseTransportRejectsInvalidCommand TestAWGDeviceLeaseTransportRejectsACKAtExpiry

# The cluster is already gone. The node receives no database credentials.
status=0
(cd apps/node && GOWORK=off go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./internal/awgports \
  -run '^Test(DNATActivationClaimBarrier|PortArmDeadlineAcrossRequests)$') >"$work/port-clock.jsonl" || status=$?
verify "$work/port-clock.jsonl" github.com/icecompany-tech/iceslab/apps/node/internal/awgports \
  TestDNATActivationClaimBarrier TestPortArmDeadlineAcrossRequests
if (( status )); then exit "$status"; fi

status=0
(cd apps/node && GOWORK=off go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./internal/nativegre \
  -run '^Test(AWGPortInstallAuthority|AWGPortLookupResponse|AWGPortOpenWitnessRejectsUnownedKernelState|RecoveredExecutorPrepareAWGPort(RejectsForeignControl|RejectsUnconfirmedExit|ReturnsWhileLocksHeld))$') >"$work/port-authority.jsonl" || status=$?
verify "$work/port-authority.jsonl" github.com/icecompany-tech/iceslab/apps/node/internal/nativegre \
  TestAWGPortInstallAuthority TestAWGPortLookupResponse TestAWGPortOpenWitnessRejectsUnownedKernelState TestRecoveredExecutorPrepareAWGPortRejectsForeignControl \
  TestRecoveredExecutorPrepareAWGPortRejectsUnconfirmedExit TestRecoveredExecutorPrepareAWGPortReturnsWhileLocksHeld
if (( status )); then exit "$status"; fi

(cd apps/node && GOWORK=off go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./internal/server \
  -run '^(TestAWGDevicePrivateKeyDirectory|TestAWGBindingDigestProtocolOneCompactJSON|TestAWGDevicesOptIn(Config|RoutesMTLS)|TestAWGDevicesTwoBindingScope|TestAWGDevicesReconcile(StrictBody|PSKHashStrict|BindingDigestStrict|PinnedAndBindingScoped)|TestAWGDeviceLeaseRoutesMTLS|TestAWGDualLeaseRoutesMTLS|TestAWGPortCleanupMTLS|TestAWGPortWithdrawMTLS|TestAWGPortInstallMTLS|TestAWGPortInstallRequiresGRE|TestAWGPortLookupClient|TestAWGPortLookupRelay|TestAWGPortPermitMTLS|TestAWGPortCleanupStartup|TestDecodeAWGDeviceLease(Time|StrictBody|PrivateIPv4|VersionIsolation)|TestE4AWG(DeviceSnapshots|AccessWithdrawal|IndependentDeviceRevocation|TwoDevicesOneUserDocumentsTheCurrentBoundary))$') >"$work/node.jsonl" || status=$?
verify "$work/node.jsonl" github.com/icecompany-tech/iceslab/apps/node/internal/server \
  TestE4AWGDeviceSnapshots TestE4AWGAccessWithdrawal TestE4AWGIndependentDeviceRevocation TestE4AWGTwoDevicesOneUserDocumentsTheCurrentBoundary \
  TestAWGDevicesOptInConfig TestAWGDevicesOptInRoutesMTLS TestAWGDevicesTwoBindingScope TestAWGDevicePrivateKeyDirectory TestAWGBindingDigestProtocolOneCompactJSON TestAWGDevicesReconcileStrictBody TestAWGDevicesReconcilePSKHashStrict TestAWGDevicesReconcileBindingDigestStrict TestAWGDevicesReconcilePinnedAndBindingScoped \
  TestDecodeAWGDeviceLeaseTime TestDecodeAWGDeviceLeaseStrictBody TestDecodeAWGDeviceLeasePrivateIPv4 TestDecodeAWGDeviceLeaseVersionIsolation TestAWGDeviceLeaseRoutesMTLS TestAWGDualLeaseRoutesMTLS TestAWGPortCleanupMTLS TestAWGPortWithdrawMTLS TestAWGPortInstallMTLS TestAWGPortInstallRequiresGRE TestAWGPortLookupClient TestAWGPortLookupRelay TestAWGPortPermitMTLS TestAWGPortCleanupStartup
if (( status )); then exit "$status"; fi

startup_tests=(
  TestEveryBootstrapKeyIsReadByTheAgent
  TestAWGDeviceInstallGuard
  TestAWGStartupLegacyWithoutDeviceScope
  TestAWGStartupWithoutBinaryHasNoAdapter
  TestAWGStartupDeviceScope
  TestAWGStartupLeaseRejectsInvalidScope
  TestAWGStartupRejectsIncompleteOrMalformedSettings
)
pattern=$(IFS='|'; echo "${startup_tests[*]}")
(cd apps/node && GOWORK=off go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json . \
  -run "^($pattern)$") >"$work/startup.jsonl" || status=$?
verify "$work/startup.jsonl" github.com/icecompany-tech/iceslab/apps/node "${startup_tests[@]}"
if (( status )); then exit "$status"; fi

adapter_tests=(
  TestDeviceStartupBothSlots
  TestDeviceStartupUnitPrivacy
  TestAWGStartupReconcilesPendingAccountWithdrawal
  TestAWGCommandOutputPrivacy
  TestAWGSyncPipe
  TestSyncUserDevicesConfigOnlyIsAtomicAndBillsOneUser
  TestSyncUserDevicesRevokeVersionsRestartAndStateWriteRetry
  TestRemoveUserRetainsMultiDeviceTombstoneAcrossRestart
  TestLegacyWithdrawalRemovesMultiPeersAndStaysWithdrawn
  TestApplyUserDeviceSnapshotAcceptsMonotonicRevisionGaps
  TestSyncUserDevicesReloadFailureRestoresPreviousConfig
  TestDeviceAccessFence
  TestDeviceRemoveRetriesAfterSyncFailure
  TestDeviceRevokeCannotAdoptAnotherPendingSnapshot
  TestDeviceWithdrawalBeforeFirstBinding
  TestDeviceBindingRetryAfterWriteFailure
  TestAWGAccountRotationNeedsBothReadbacks
  TestAWGAccountRetiredKeyRequiresExactPriorState
  TestAWGAccountRetirementRetry
  TestDeviceLeaseRejectsExpiredReplayAndDowngrade
  TestDeviceLeaseLifecycle
  TestDeviceLeaseReductionKeepsExactDeadline
  TestDualManagedLeaseScope
  TestNFTDeviceFencePlan
  TestNFTDeviceFenceRejectsUnowned
  TestAWGDeviceFenceNoReplayWindow
  TestDeviceFenceBatch
  TestDeviceFenceBatchRejectsInvalidInput
  TestDeviceStatsSerializeDumps
  TestDeviceBindingReuse
  TestDevicePSKValidation
  TestDevicePSKRejectsKeyReuse
  TestDevicePSKNeighborKeyLoss
  TestDevicePSKInterruptedReduction
  TestDevicePSKRenderRestoreAndRevoke
  TestDevicePSKRestoreResyncsAndRetirementNeedsNoProvider
  TestDeviceSnapshotsAreScopedToOneAWGGeneration
  TestAdapterGetStatsAggregatesMultiDeviceDeltas
  TestBindingDeviceWithdrawalSurvivesInterruptedApply
  TestBindingDeviceWithdrawalSupersededByEmptySnapshot
)
pattern=$(IFS='|'; echo "${adapter_tests[*]}")
(cd apps/node && GOWORK=off go test -mod=readonly -buildvcs=false -count=1 -timeout=60s -json ./internal/core/amneziawg \
  -run "^($pattern)$") >"$work/adapter.jsonl" || status=$?
verify "$work/adapter.jsonl" github.com/icecompany-tech/iceslab/apps/node/internal/core/amneziawg "${adapter_tests[@]}"
exit "$status"
