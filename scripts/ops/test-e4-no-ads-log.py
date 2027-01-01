#!/usr/bin/env python3
"""Bounded log diagnostics for test-e4-no-ads.sh."""

from __future__ import annotations

import re
import sys
from pathlib import Path


STAGES = frozenset(
    {
        "squad-setup",
        "queue-proof",
        "queue-scan",
        "snapshot",
        "operator",
        "live-report",
        "report",
        "markers",
    }
)
MODES = frozenset({"diagnose", "reject"})
ALLOWED_BASENAMES = frozenset(
    {
        "no_ads_chain_linux_test.go",
        "no_ads_live_linux_test.go",
        "no_ads_sessions_linux_test.go",
        "no_ads_squad_linux_test.go",
        "no_ads_transport_linux_test.go",
        "no_ads_profile_linux_test.go",
        "no_ads_dns_linux_test.go",
        "no_ads_first_linux_test.go",
        "no_ads_held_linux_test.go",
        "no_ads_queue_linux_test.go",
        "no_ads_udp_held_linux_test.go",
        "no_ads_udp_linux_test.go",
        "e4_no_ads_squad_test.go",
        "e4_no_ads_queue_test.go",
        "e4_no_ads_outage_test.go",
        "e4_no_ads_inbound_test.go",
        "no_ads_squad_test.go",
        "policy_unavailable_test.go",
        "entry_drawings_test.go",
        "queue_recovery_peak_test.go",
    }
)

LOCATION_RE = re.compile(
    r"^[ \t]*(?:[^ \t:]*[/\\])?([A-Za-z0-9_.-]+_test\.go):([0-9]+)(?::|$)"
)
SQLSTATE_RE = re.compile(r"\bSQLSTATE\s+([0-9A-Z]{5})\b")
OVERLAP_RE = re.compile(
    r"T28_OVERLAP stage=(parallel|parallel-variant|parallel-account|other) "
    r"probe=(1|2|0) "
    r"cause=(deadline|cancelled|refused|reset|eof|transport|status|body|early|missing) "
    r"arrivals=(0|1|2) expired=(true|false)"
)
CLOSURE_RE = re.compile(
    r"T28_CLOSURE mode=(river|plain) "
    r"phase=(open|restrict|reconnect|replay|restore|verify) "
    r"step=([1-9][0-9]?)"
)


def _usage_failure() -> int:
    print("FAIL stage=usage code=2", file=sys.stderr)
    return 2


def main(argv: list[str] | None = None) -> int:
    args = sys.argv[1:] if argv is None else argv
    if len(args) < 3 or args[0] not in MODES or args[1] not in STAGES:
        return _usage_failure()

    mode, stage, *names = args
    locations: set[str] = set()
    sqlstates: set[str] = set()
    markers: list[str] = []
    invalid_marker = False
    read_failed = False

    for name in names:
        try:
            with Path(name).open("r", encoding="utf-8", errors="replace") as handle:
                for raw_line in handle:
                    line = raw_line.rstrip("\r\n")
                    if line.startswith("T28_OVERLAP") or line.startswith("T28_CLOSURE"):
                        if OVERLAP_RE.fullmatch(line) or CLOSURE_RE.fullmatch(line):
                            markers.append(line)
                        else:
                            invalid_marker = True
                        continue
                    location = LOCATION_RE.match(line)
                    if location and location.group(1) in ALLOWED_BASENAMES:
                        locations.add(f"{location.group(1)}:{location.group(2)}")
                    sqlstates.update(match.group(1) for match in SQLSTATE_RE.finditer(line))
        except OSError:
            read_failed = True

    if mode == "diagnose":
        print(f"FAIL stage={stage} code=1", file=sys.stderr)
        for location in sorted(locations):
            print(location, file=sys.stderr)
        for sqlstate in sorted(sqlstates):
            print(f"SQLSTATE {sqlstate}", file=sys.stderr)
        for marker in markers:
            print(marker, file=sys.stderr)
        if invalid_marker:
            print("MARKER_INVALID", file=sys.stderr)
        if read_failed:
            print("LOG_READ_FAILED", file=sys.stderr)
        return 0

    if read_failed or invalid_marker or markers:
        print("FAIL stage=markers code=1", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
