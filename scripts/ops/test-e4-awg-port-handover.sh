#!/usr/bin/env bash
# Two isolated networks. Only temporary test identities, dispatches, intent
# pins, stage markers and a private mTLS socket cross the boundary.
set -euo pipefail
umask 077
unset ICESLAB_E4_PORT_WAKE ICESLAB_E4_PORT_MISSED ICESLAB_E4_PORT_URGENT ICESLAB_E4_PORT_OPEN_LOSS ICESLAB_E4_PORT_LIVE_UDP ICESLAB_E4_PORT_LIVE_LAN ICESLAB_E4_PORT_SESSION_AFTER ICESLAB_E4_PORT_SESSION_LOSS ICESLAB_AWG_PORT_RECOVER_INSTALL ICESLAB_E4_PORT_SCHEDULED ICESLAB_E4_PORT_INSTALL ICESLAB_AWG_PORT_WITHDRAW NODE_AWG_PORT_WITHDRAW ICESLAB_E4_PORT_WITHDRAW ICESLAB_E4_PORT_ACTIVATE ICESLAB_E4_PORT_LOSS ICESLAB_E4_PORT_EXPORT_LOSS ICESLAB_E4_PORT_ROUTER
if [[ $# == 1 && $1 == --lost-permit ]]; then
  export ICESLAB_E4_PORT_ACTIVATE=1 ICESLAB_E4_PORT_LOSS=1
elif [[ $# == 1 && $1 == --export-loss ]]; then
  export ICESLAB_E4_PORT_ACTIVATE=1 ICESLAB_E4_PORT_EXPORT_LOSS=1
elif [[ $# == 3 && ( $1 == --router || $1 == --router-withdraw || $1 == --router-install || $1 == --router-scheduled || $1 == --router-session-loss ||
                       $1 == --router-after-lookup || $1 == --router-after-recheck || $1 == --router-after-authorization || $1 == --router-before-commit || $1 == --router-during-commit || $1 == --router-after-final-check || $1 == --router-live-lan || $1 == --router-live-udp || $1 == --router-open-loss || $1 == --router-open-loss-udp || $1 == --router-urgent-close || $1 == --router-urgent-missed || $1 == --router-urgent-queue ) ]]; then
  case "$1" in
    --router-after-lookup) export ICESLAB_E4_PORT_SESSION_AFTER=1 ;;
    --router-after-recheck) export ICESLAB_E4_PORT_SESSION_AFTER=2 ;;
    --router-after-authorization) export ICESLAB_E4_PORT_SESSION_AFTER=3 ;;
    --router-before-commit) export ICESLAB_E4_PORT_SESSION_AFTER=4 ;;
    --router-during-commit) export ICESLAB_E4_PORT_SESSION_AFTER=5 ;;
    --router-after-final-check) export ICESLAB_E4_PORT_SESSION_AFTER=6 ;;
    --router-open-loss|--router-open-loss-udp)
      export ICESLAB_E4_PORT_SESSION_AFTER=6 ICESLAB_E4_PORT_LIVE_LAN=1 ICESLAB_E4_PORT_OPEN_LOSS=1
      if [[ $1 == --router-open-loss-udp ]]; then export ICESLAB_E4_PORT_LIVE_UDP=1; fi ;;
    --router-live-udp) export ICESLAB_E4_PORT_SESSION_AFTER=6 ICESLAB_E4_PORT_LIVE_LAN=1 ICESLAB_E4_PORT_LIVE_UDP=1 ;;
    --router-urgent-close|--router-urgent-missed|--router-urgent-queue)
      export ICESLAB_E4_PORT_SESSION_AFTER=6 ICESLAB_E4_PORT_LIVE_LAN=1 ICESLAB_E4_PORT_URGENT=1
      if [[ $1 != --router-urgent-close ]]; then export ICESLAB_E4_PORT_MISSED=1; fi
      if [[ $1 == --router-urgent-queue ]]; then export ICESLAB_E4_PORT_WAKE=1; fi ;;
    --router-live-lan) export ICESLAB_E4_PORT_SESSION_AFTER=6 ICESLAB_E4_PORT_LIVE_LAN=1 ;;
  esac
  if [[ $1 == --router-session-loss || -n ${ICESLAB_E4_PORT_SESSION_AFTER:-} ]]; then
    export ICESLAB_E4_PORT_SESSION_LOSS=1
  fi
  if [[ $1 == --router-scheduled || ${ICESLAB_E4_PORT_SESSION_LOSS:-} == 1 ]]; then
    export ICESLAB_E4_PORT_SCHEDULED=1 ICESLAB_E4_PORT_INSTALL=1
  fi
  if [[ $1 == --router-install ]]; then export ICESLAB_E4_PORT_INSTALL=1; fi
  if [[ $1 != --router ]]; then export ICESLAB_E4_PORT_WITHDRAW=1; fi
  [[ $2 == /* && -f $2 && ! -L $2 && $3 == /* && -f $3 && ! -L $3 ]] || exit 2
  [[ $(sha256sum <"$2") == "e23dc9bbc1952574f66d52351391cafffb9169c5ee47ccedb3e5d8952d0423fa  -" ]] || exit 1
  export ICESLAB_E4_PORT_ROUTER=1 ICESLAB_E4_PORT_ACTIVATE=1
elif [[ $# == 1 && $1 == --activate ]]; then
  export ICESLAB_E4_PORT_ACTIVATE=1
elif [[ $# != 0 ]]; then
  exit 2
fi
[[ $EUID != 0 ]] || exit 77
cd "$(dirname "$0")/../.."
for key in ${!PG@}; do unset "$key"; done
unset ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL ICESLAB_E4_AWG_BRIDGE_DIR ICESLAB_E4_PORT_BRIDGE
export TMPDIR=/tmp GOTOOLCHAIN=local GOENV=off GOPROXY=off GOSUMDB=off GOVCS='*:off'
work=$(mktemp -d /tmp/iceslab-t15-XXXXXXXX)
bridge="$work/bridge"
mkdir -m 0700 "$bridge"
lab_pid=
panel_pid=
cleanup() {
  status=$?
  trap - EXIT INT TERM
  for pid in "$panel_pid" "$lab_pid"; do
    if [[ -n $pid ]]; then
      kill -TERM "$pid" 2>/dev/null || true
      wait "$pid" 2>/dev/null || true
    fi
  done
  if [[ -d $bridge && ! -L $bridge ]]; then
    find "$bridge" -mindepth 1 -maxdepth 1 \( -type f -o -type s \) -delete || status=1
  fi
  rm -f -- "$work/engine" "$work/miniupnpd" || status=1
  rmdir "$bridge" "$work" || status=1
  if (( status==0 )); then
    if [[ ${ICESLAB_E4_PORT_ROUTER:-} == 1 ]]; then
      if [[ ${ICESLAB_E4_PORT_SCHEDULED:-} == 1 ]]; then
        if [[ ${ICESLAB_E4_PORT_SESSION_LOSS:-} == 1 ]]; then
          case ${ICESLAB_E4_PORT_SESSION_AFTER:-0} in
            0) outcome="before lookup, ARM refused" ;;
            1) outcome="after lookup, 2 SYN blocked before AWG, old and fresh SYN denied after close" ;;
            6) outcome="six checks, no opening command, 2 SYN denied, neighbor live" ;;
            5) outcome="ARM 200 closed, commit refused, 2 SYN denied, neighbor live" ;;
            4) outcome="ARM 200 closed, no commit command, 2 SYN denied, neighbor live" ;;
            3) outcome="after authorization, closed before commit, 2 SYN denied, neighbor live" ;;
            2) outcome="after recheck, submission closed, 2 SYN blocked before AWG, old and fresh SYN denied after close" ;;
          esac
          if [[ ${ICESLAB_E4_PORT_LIVE_UDP:-} == 1 ]]; then outcome="six checks, no OPEN, 2 UDP denied, 2 held and 2 fresh denied, neighbor live"; fi
          if [[ ${ICESLAB_E4_PORT_OPEN_LOSS:-} == 1 ]]; then
            outcome="OPEN refused after session loss, 2 SYN denied, neighbor live"
            if [[ ${ICESLAB_E4_PORT_LIVE_UDP:-} == 1 ]]; then outcome="OPEN refused after session loss, 6 UDP denied, neighbor live"; fi
          fi
          if [[ ${ICESLAB_E4_PORT_LIVE_LAN:-} == 1 ]]; then outcome+=", LAN forwarding confirmed before/during/after"; fi
          if [[ ${ICESLAB_E4_PORT_MISSED:-} == 1 ]]; then
            outcome+=", first withdrawal undelivered, River closed same installation before receipt"
            if [[ ${ICESLAB_E4_PORT_WAKE:-} == 1 ]]; then outcome+=", same worker process, no periodic tick"; fi
          elif [[ ${ICESLAB_E4_PORT_URGENT:-} == 1 ]]; then
            outcome+=", OPEN and withdrawal replies lost, early closure verified before receipt"
          fi
          echo "PASS T15 lost installer session: $outcome, split locks rejected, River cleanup (simulated GRE)"
          exit 0
        fi
        echo 'PASS T15 River install and withdrawal: PG16 + 48 CLI relay attempts (1 offline) and 49 reference checks + AWG TUN + miniupnpd + exit DNAT (simulated GRE)'
        exit 0
      fi
      if [[ ${ICESLAB_E4_PORT_INSTALL:-} == 1 ]]; then
        echo 'PASS T15 pinned installation and withdrawal: PG16 + mTLS + AWG TUN + miniupnpd + exit DNAT (simulated GRE)'
        exit 0
      fi
      if [[ ${ICESLAB_E4_PORT_WITHDRAW:-} == 1 ]]; then
        echo 'PASS T15 scheduled withdrawal: PG16 + mTLS + AWG TUN + miniupnpd + exit DNAT (simulated GRE)'
        exit 0
      fi
      echo 'PASS T15 PG16 + owner + mTLS + local AWG TUN + miniupnpd + DNAT cleanup (simulated GRE)'
      exit 0
    fi
    echo 'PASS T15 operator + PG16 + mTLS + veth TCP/UDP cleanup and reuse (simulated GRE, no AWG tunnel)'
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 143' INT TERM
if [[ ${ICESLAB_E4_PORT_ROUTER:-} == 1 ]]; then
  [[ -c /dev/net/tun ]] || exit 77
  dpkg-deb --fsys-tarfile "$2" | tar -xOf - ./usr/sbin/miniupnpd >"$work/miniupnpd"
  chmod 0700 "$work/miniupnpd"
  install -m 0700 -- "$3" "$work/engine"
  [[ $(sha256sum <"$work/miniupnpd") == "fafda40eb41b290d7934ce7249a2f42606f896247e340a913d15e9d7902202f2  -" &&
     $(sha256sum <"$work/engine") == "6dcb26ff075ca21ef6b1c5f2d0e075b327dc2c1630b6b92d6c3508120588f687  -" ]] || exit 1
fi
GOFLAGS=-race bash scripts/ops/test-e4-awg-dnat-lab.sh --panel "$bridge" &
lab_pid=$!
bash scripts/ops/test-e4-awg-mtls.sh --ports "$bridge" &
panel_pid=$!
if wait "$panel_pid"; then
  panel_pid=
else
  status=$?
  panel_pid=
  # Let the isolated lab unwind its own sockets and child processes.
  (set -C; : > "$bridge/panel.failed")
  exit "$status"
fi
wait "$lab_pid"
lab_pid=
stages=(issued live revoked empty empty.checked closed.checked clean released observed race-closed)
if [[ ${ICESLAB_E4_PORT_INSTALL:-} == 1 ]]; then
  stages+=(tcp.disabled tcp.checked tcp.armed udp.disabled udp.checked udp.armed prepare.lost prepare.retired arm.lost arm.retired)
  if [[ ${ICESLAB_E4_PORT_SCHEDULED:-} == 1 ]]; then
    if [[ ${ICESLAB_E4_PORT_URGENT:-} == 1 ]]; then
      stages+=(urgent.open urgent.observed urgent.closed urgent.denied urgent.pending)
      if [[ ${ICESLAB_E4_PORT_MISSED:-} == 1 ]]; then
        stages+=(urgent.missed urgent.live urgent.withdraw.checked urgent.receipt.checked urgent.recovered)
        if [[ ${ICESLAB_E4_PORT_WAKE:-} == 1 ]]; then stages+=(urgent.dispatch.checked); fi
      else
        [[ ! -e "$bridge/urgent.missed" && ! -e "$bridge/urgent.recovered" ]] || exit 1
      fi
    fi
    stages+=(installer.checked recovery.checked lookup.checked lookup-cli.checked
      outage.staged outage.disabled outage.denied outage.withdraw.checked outage.receipt.checked outage.clean outage.retired)
    if [[ ${ICESLAB_E4_PORT_SESSION_LOSS:-} == 1 ]]; then
      stages+=(session.prepared session.arm session.split session.gone session.returned session.sealed session.withdrawn)
      if [[ ${ICESLAB_E4_PORT_OPEN_LOSS:-} == 1 ]]; then
        stages+=(session.open-arrived session.refused)
        [[ ! -e "$bridge/session.open" && ! -e "$bridge/session.ready-closed" ]] || exit 1
      elif [[ ${ICESLAB_E4_PORT_SESSION_AFTER:-} == [46] ]]; then stages+=(session.ready-closed); else stages+=(session.refused); fi
      if [[ -n ${ICESLAB_E4_PORT_SESSION_AFTER:-} ]]; then
        stages+=(session.verified)
        if [[ ${ICESLAB_E4_PORT_LIVE_UDP:-} == 1 ]]; then
          stages+=(session.udp.checked)
          [[ ! -e "$bridge/session.syn.checked" ]] || exit 1
        else
          stages+=(session.syn.checked)
        fi
      fi
      if [[ ${ICESLAB_E4_PORT_SESSION_AFTER:-} == 1 ]]; then stages+=(session.before-submit session.blocked); fi
      if [[ ${ICESLAB_E4_PORT_SESSION_AFTER:-} == [23456] ]]; then stages+=(session.submitted session.pending-closed); fi
    else
      stages+=(outage.offline outage.restarted)
    fi
  else
    stages+=(arm.dispatched arm.locked)
  fi
fi
if [[ ${ICESLAB_E4_PORT_WITHDRAW:-} == 1 ]]; then
  stages+=(withdraw.ready withdraw.closed withdraw.idle withdraw.drained close-tcp.checked close-udp.checked drain-tcp.checked drain-udp.checked)
else
  stages+=(forged.checked)
fi
if [[ ${ICESLAB_E4_PORT_ACTIVATE:-} == 1 ]]; then
  stages+=(tcp.observed udp.observed activation.checked)
fi
if [[ ${ICESLAB_E4_PORT_LOSS:-} == 1 ]]; then
  stages+=(permit.ready permit.lost permit.denied permit.pending)
fi
if [[ ${ICESLAB_E4_PORT_EXPORT_LOSS:-} == 1 ]]; then
  stages+=(permit.ready permit.lost)
fi
if [[ ${ICESLAB_E4_PORT_ROUTER:-} == 1 ]]; then
  if [[ ${ICESLAB_E4_PORT_LIVE_LAN:-} == 1 ]]; then stages+=(router.lan-before router.lan-during router.lan-after); fi
  stages+=(profiles.ready tunnel.live owner.ready router.isolated router.probed router.denied receipt-tcp.checked receipt-udp.checked periodic.checked)
  if [[ ${ICESLAB_E4_PORT_WITHDRAW:-} != 1 ]]; then stages+=(partial.checked receipt-pending.checked); fi
fi
for name in "${stages[@]}"; do
  [[ -f "$bridge/$name" && ! -L "$bridge/$name" && ! -s "$bridge/$name" ]] || exit 1
done
