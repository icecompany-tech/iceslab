#!/usr/bin/env python3
"""Run the real Go address-inventory contract and mTLS observer tests.

This runner is orchestration only. It does not reimplement AddressSnapshot or
assessments in Python. The mTLS test uses the panel's UserTransport and two
synthetic HTTPS agent servers; it requires a dedicated loopback PostgreSQL
database before it is allowed to run.
"""

from __future__ import annotations

import os
import json
import subprocess
import sys
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
PANEL = ROOT / "apps/panel"


def go_command() -> str:
    cached = Path.home() / "go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.3.windows-amd64/bin/go.exe"
    return str(cached) if cached.is_file() else "go"


def go_env() -> dict[str, str]:
    env = os.environ.copy()
    env.update({"GOTOOLCHAIN": "auto", "GOPROXY": "off", "GOSUMDB": "off", "GOWORK": "off"})
    return env


def run_go_test(test_name: str, pattern: str) -> int:
    completed = subprocess.run(
        [go_command(), "test", "-buildvcs=false", "-json", "-count=1", "./parity", "-run", pattern],
        cwd=PANEL,
        env=go_env(),
        text=True,
        capture_output=True,
        check=False,
    )
    events = []
    malformed = []
    for line in completed.stdout.splitlines():
        if not line.strip():
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            malformed.append(line)
            continue
        if event.get("Test") == test_name and event.get("Action") in {"run", "pass", "skip", "fail"}:
            events.append(event)
    actions = [event["Action"] for event in events]
    valid = (
        completed.returncode == 0
        and not malformed
        and actions.count("run") == 1
        and actions.count("pass") == 1
        and actions.count("skip") == 0
        and actions.count("fail") == 0
    )
    if not valid:
        print(f"FAIL {test_name}: expected exactly one run/pass and no skip/fail", file=sys.stderr)
        print(f"events={actions!r} exit={completed.returncode}", file=sys.stderr)
        if malformed:
            print("malformed JSON output was present", file=sys.stderr)
        if completed.stdout:
            print(completed.stdout, file=sys.stderr, end="")
        if completed.stderr:
            print(completed.stderr, file=sys.stderr, end="")
        return 1
    print(f"PASS {test_name}: exactly one run/pass, no skip")
    return 0


def main() -> int:
    contract = run_go_test("TestAddressInventoryContract", r"^TestAddressInventoryContract$")
    if contract != 0:
        print("FAIL T02-T03 real Go address contract", file=sys.stderr)
        return contract
    print("PASS T02-T03 real Go contract and assessment")

    if not os.environ.get("ICESLAB_ADDRESS_INVENTORY_TEST_DATABASE_URL"):
        print("BLOCKED T03-T05 real mTLS observer test: dedicated loopback PostgreSQL URL is not set")
        print("NOT RUN T03-T05: no synthetic panel database was started by this runner")
        return 2

    mtls = run_go_test("TestAddressInventoryMTLSRead", r"^TestAddressInventoryMTLSRead$")
    if mtls != 0:
        print("FAIL T03-T05 real UserTransport/mTLS observer test", file=sys.stderr)
        return mtls
    print("PASS T03-T05 real UserTransport with two synthetic mTLS observers")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
