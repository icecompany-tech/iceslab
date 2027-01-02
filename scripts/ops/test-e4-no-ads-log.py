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
L1_EXPECTED = {
    "background": (88, 264),
    "peak": (527, 6324),
    "recovery": (88, 440),
}
L1_ORDER = ("background", "peak", "recovery")
L1_MAX = 10**12
L1_RE = re.compile(
    r"^L1 (?P<stage>background|peak|recovery) "
    r"(?P<rate>[0-9]{1,6}) (?P<count>[0-9]{1,6}) "
    r"p50_us=(?P<p50>[0-9]{1,13}) p95_us=(?P<p95>[0-9]{1,13}) "
    r"p99_us=(?P<p99>[0-9]{1,13}) max_us=(?P<max>[0-9]{1,13}) "
    r"dispatch_us=(?P<dispatch>[0-9]{1,13}) errors=(?P<errors>[0-9]{1,6})$"
)
PEAK_DETAIL_RE = re.compile(
    r"^peak (background|peak|recovery) "
    r"(errors|transport_request|status_non200|body_read_oversize|"
    r"roster_invalid|skipped_slot|unknown_state|p99_ms|dispatch_ms)="
    r"([0-9]{1,13})$"
)
PEAK_FAILURE_CATEGORIES = frozenset(
    {
        "transport_request",
        "status_non200",
        "body_read_oversize",
        "roster_invalid",
        "skipped_slot",
        "unknown_state",
    }
)


def _peak_tail(
    line: str, operator_log: bool, complete_line: bool
) -> tuple[bool, tuple[str, str, int] | None, str | None]:
    location = LOCATION_RE.match(line)
    if not operator_log or not location or location.group(1) != "queue_recovery_peak_test.go":
        return False, None, None
    tail = line[location.end():].strip()
    prefix = re.match(r"^peak (background|peak|recovery)\b", tail)
    if not complete_line:
        return prefix is not None, None, prefix.group(1) if prefix else None
    detail = PEAK_DETAIL_RE.fullmatch(tail)
    if detail:
        stage, category, value = detail.groups()
        return True, (stage, category, int(value)), None
    return prefix is not None, None, prefix.group(1) if prefix else None


def _record_peak_detail(
    detail: tuple[str, str, int],
    failure_totals: dict[str, list[int]],
    failure_categories: dict[str, dict[str, list[int]]],
    invalid_stages: set[str],
) -> None:
    stage, category, number = detail
    if category == "errors":
        totals = failure_totals.setdefault(stage, [])
        if len(totals) < 2 and number <= L1_MAX:
            totals.append(number)
        else:
            invalid_stages.add(stage)
    elif category in PEAK_FAILURE_CATEGORIES:
        if number <= 0 or number > L1_MAX:
            invalid_stages.add(stage)
        else:
            categories = failure_categories.setdefault(stage, {}).setdefault(category, [])
            if len(categories) < 2:
                categories.append(number)
            else:
                invalid_stages.add(stage)


def _emit_l1_diagnostics(
    read_failed: bool,
    rows_by_stage: dict[str, list[dict[str, int]]],
    invalid_stages: set[str],
    invalid_l1: bool,
    failure_totals: dict[str, list[int]],
    failure_categories: dict[str, dict[str, list[int]]],
    failure_invalid_stages: set[str],
) -> None:
    if read_failed:
        return
    for peak_stage in L1_ORDER:
        rows = rows_by_stage.get(peak_stage, [])
        if len(rows) != 1 or peak_stage in invalid_stages:
            if len(rows) > 1:
                invalid_stages.add(peak_stage)
            continue
        row = rows[0]
        print(
            f"L1_SUMMARY stage={peak_stage} rate={row['rate']} count={row['count']} "
            f"p50_us={row['p50']} p95_us={row['p95']} p99_us={row['p99']} "
            f"max_us={row['max']} dispatch_us={row['dispatch']} errors={row['errors']}",
            file=sys.stderr,
        )
        if peak_stage in failure_invalid_stages:
            continue
        total = failure_totals.get(peak_stage, [])
        categories = failure_categories.get(peak_stage, {})
        if (
            len(total) == 1
            and total[0] == row["errors"]
            and total[0] > 0
            and total[0] <= row["count"]
            and all(len(values) == 1 for values in categories.values())
            and sum(values[0] for values in categories.values()) == row["errors"]
        ):
            for category in sorted(categories):
                print(f"L1_FAILURE stage={peak_stage} {category}={categories[category][0]}", file=sys.stderr)
    if invalid_l1 or invalid_stages or failure_invalid_stages or any(len(rows) > 1 for rows in rows_by_stage.values()):
        print("L1_INVALID", file=sys.stderr)


def _usage_failure() -> int:
    print("FAIL stage=usage code=2", file=sys.stderr)
    return 2


def main(argv: list[str] | None = None) -> int:
    args = sys.argv[1:] if argv is None else argv
    if len(args) < 3 or args[0] not in MODES or args[1] not in STAGES:
        return _usage_failure()

    mode, scan_stage, *names = args
    locations: set[str] = set()
    sqlstates: set[str] = set()
    markers: list[str] = []
    invalid_marker = False
    read_failed = False
    l1_rows: dict[str, list[dict[str, int]]] = {}
    l1_invalid_stages: set[str] = set()
    l1_invalid = False
    failure_totals: dict[str, list[int]] = {}
    failure_categories: dict[str, dict[str, list[int]]] = {}
    failure_invalid_stages: set[str] = set()

    for name in names:
        operator_log = mode == "diagnose" and Path(name).name == "operator.log"
        try:
            with Path(name).open("r", encoding="utf-8", errors="replace", newline="") as handle:
                for raw_line in handle:
                    line = raw_line.rstrip("\r\n")
                    if line.startswith("T28_OVERLAP") or line.startswith("T28_CLOSURE"):
                        if OVERLAP_RE.fullmatch(line) or CLOSURE_RE.fullmatch(line):
                            markers.append(line)
                        else:
                            invalid_marker = True
                        continue
                    if operator_log and line.startswith("L1 "):
                        if line.startswith("L1 verified "):
                            continue
                        if not raw_line.endswith("\n"):
                            stage_match = re.match(r"^L1 (background|peak|recovery)\b", line)
                            if stage_match:
                                l1_invalid_stages.add(stage_match.group(1))
                            else:
                                l1_invalid = True
                            continue
                        match = L1_RE.fullmatch(line)
                        if not match:
                            stage_match = re.match(r"^L1 (background|peak|recovery)\b", line)
                            if stage_match:
                                l1_invalid_stages.add(stage_match.group(1))
                            else:
                                l1_invalid = True
                            continue
                        peak_stage = match.group("stage")
                        values = {key: int(match.group(key)) for key in ("rate", "count", "p50", "p95", "p99", "max", "dispatch", "errors")}
                        rate, count = L1_EXPECTED[peak_stage]
                        if (
                            (values["rate"], values["count"]) != (rate, count)
                            or any(values[key] > L1_MAX for key in ("p50", "p95", "p99", "max", "dispatch"))
                            or not values["p50"] <= values["p95"] <= values["p99"] <= values["max"]
                            or values["errors"] > count
                        ):
                            l1_invalid_stages.add(peak_stage)
                            continue
                        rows = l1_rows.setdefault(peak_stage, [])
                        if len(rows) < 2:
                            rows.append(values)
                        else:
                            l1_invalid_stages.add(peak_stage)
                        continue
                    location = LOCATION_RE.match(line)
                    if location and location.group(1) in ALLOWED_BASENAMES:
                        locations.add(f"{location.group(1)}:{location.group(2)}")
                    suppress_sqlstate, detail, invalid_peak_stage = _peak_tail(
                        line, operator_log, raw_line.endswith("\n")
                    )
                    if detail:
                        _record_peak_detail(detail, failure_totals, failure_categories, failure_invalid_stages)
                    if invalid_peak_stage:
                        failure_invalid_stages.add(invalid_peak_stage)
                    if not suppress_sqlstate:
                        sqlstates.update(match.group(1) for match in SQLSTATE_RE.finditer(line))
        except OSError:
            read_failed = True

    if mode == "diagnose":
        print(f"FAIL stage={scan_stage} code=1", file=sys.stderr)
        for location in sorted(locations):
            print(location, file=sys.stderr)
        for sqlstate in sorted(sqlstates):
            print(f"SQLSTATE {sqlstate}", file=sys.stderr)
        _emit_l1_diagnostics(
            read_failed,
            l1_rows,
            l1_invalid_stages,
            l1_invalid,
            failure_totals,
            failure_categories,
            failure_invalid_stages,
        )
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
