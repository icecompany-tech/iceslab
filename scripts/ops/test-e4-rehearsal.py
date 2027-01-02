#!/usr/bin/env python3
"""Exercise T25/T27--30 through the real offline migration-preview Go CLI."""

from __future__ import annotations

import copy
import json
import os
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path
from typing import Any


ROOT = Path(__file__).resolve().parents[2]
PANEL = ROOT / "apps/panel"
COMMAND = "./cmd/iceslab-migration-preview"
FIXTURE = ROOT / "apps/panel/cmd/iceslab-migration-preview/testdata/rehearsal.json"


def go_command() -> str:
    cached = Path.home() / "go/pkg/mod/golang.org/toolchain@v0.0.1-go1.27.3.windows-amd64/bin/go.exe"
    return str(cached) if cached.is_file() else "go"


def go_env() -> dict[str, str]:
    env = os.environ.copy()
    env.update({"GOTOOLCHAIN": "auto", "GOPROXY": "off", "GOSUMDB": "off", "GOWORK": "off"})
    return env


def build_binary(tmp: Path) -> Path:
    binary = tmp / ("iceslab-migration-preview.exe" if os.name == "nt" else "iceslab-migration-preview")
    completed = subprocess.run(
        [go_command(), "build", "-buildvcs=false", "-mod=readonly", "-o", str(binary), COMMAND],
        cwd=PANEL,
        env=go_env(),
        text=True,
        capture_output=True,
        check=False,
    )
    if completed.returncode != 0:
        if completed.stderr:
            print(completed.stderr, file=sys.stderr, end="")
        raise RuntimeError("iceslab-migration-preview build failed")
    print("PASS actual apps/panel/cmd/iceslab-migration-preview build")
    return binary


def invoke(binary: Path, document: dict[str, Any]) -> tuple[int, bytes, dict[str, Any] | None]:
    payload = (json.dumps(document, sort_keys=True) + "\n").encode("utf-8")
    completed = subprocess.run(
        [str(binary)],
        cwd=PANEL,
        env=go_env(),
        input=payload,
        capture_output=True,
        check=False,
    )
    report = None
    if completed.stdout:
        try:
            report = json.loads(completed.stdout)
        except json.JSONDecodeError as exc:
            raise AssertionError(f"preview emitted invalid JSON: {exc}") from exc
    return completed.returncode, completed.stdout, report


def run_named_checks(binary: Path, tmp: Path) -> None:
    checks = {
        "T25": lambda: t25_preview_refusal(binary),
        "T27": lambda: t27_replay_and_delta(binary),
        "T28": lambda: t28_negative_matrix(binary),
        "T29": lambda: t29_reproducible_copy(binary, tmp),
        "T30": lambda: t30_wave_gate(binary),
    }
    required = tuple(checks)
    executed: list[str] = []
    for name, check in checks.items():
        if name in executed:
            raise AssertionError(f"duplicate named check: {name}")
        check()
        executed.append(name)
    if tuple(executed) != required or len(executed) != len(set(executed)) or not executed:
        raise AssertionError(f"named check inventory mismatch: {executed!r}")
    print("PASS rehearsal named checks: T25,T27,T28,T29,T30 each ran exactly once")


def fixture() -> dict[str, Any]:
    return json.loads(FIXTURE.read_text(encoding="utf-8"))


def one_account(document: dict[str, Any]) -> dict[str, Any]:
    return copy.deepcopy(document["desired"][0])


def t25_preview_refusal(binary: Path) -> None:
    document = fixture()
    before = json.dumps(document, sort_keys=True)
    changed = copy.deepcopy(document)
    changed["desired"][0]["leases"][0]["addresses"][0]["publicIp"] = "198.51.100.8"
    code, _, report = invoke(binary, changed)
    if code != 1 or not report or report["blocked"] < 1 or "REQUIRED_IP_CHANGED" not in report["rows"][0]["issues"]:
        raise AssertionError("T25 did not fail closed on retained IP change")
    if json.dumps(document, sort_keys=True) != before:
        raise AssertionError("T25 mutated the source copy")
    print("PASS T25 real preview refuses unsafe change and leaves input unchanged")


def t27_replay_and_delta(binary: Path) -> None:
    desired = one_account(fixture())
    create = {"schema": 1, "current": [], "desired": [desired]}
    code, _, report = invoke(binary, create)
    if code != 0 or not report or report["wouldCreate"] != 1 or report["blocked"] != 0:
        raise AssertionError("T27 create preview failed")
    replay = {"schema": 1, "current": [desired], "desired": [copy.deepcopy(desired)]}
    code, _, report = invoke(binary, replay)
    if code != 0 or not report or report["unchanged"] != 1 or report["currentDigest"] != report["desiredDigest"]:
        raise AssertionError("T27 replay is not idempotent")
    delta = copy.deepcopy(desired)
    delta["remainingBytes"] = 536870912
    delta["deviceLimit"] = 4
    update = {"schema": 1, "current": [desired], "desired": [delta]}
    code, _, report = invoke(binary, update)
    if code != 0 or not report or report["wouldUpdate"] != 1 or report["blocked"] != 0:
        raise AssertionError("T27 approved delta was blocked")
    print("PASS T27 real preview create/replay/delta has no duplicate or lost account")


def t28_negative_matrix(binary: Path) -> None:
    document = fixture()
    malformed = copy.deepcopy(document)
    malformed["schema"] = 2
    code, stdout, _ = invoke(binary, malformed)
    if code != 2 or stdout:
        raise AssertionError("T28 malformed schema did not fail before report")
    duplicate = fixture()
    duplicate["desired"].append(copy.deepcopy(duplicate["desired"][0]))
    code, _, report = invoke(binary, duplicate)
    if code != 1 or not report or report["blocked"] < 1:
        raise AssertionError("T28 duplicate owner was not blocked")
    print("PASS T28 real CLI rejects malformed schema and duplicate owner")


def t29_reproducible_copy(binary: Path, tmp: Path) -> None:
    copied = tmp / "rehearsal.json"
    shutil.copyfile(FIXTURE, copied)
    document = json.loads(copied.read_text(encoding="utf-8"))
    first_code, first_stdout, first_report = invoke(binary, document)
    second_code, second_stdout, second_report = invoke(binary, document)
    if first_code != 0 or second_code != 0 or first_stdout != second_stdout or first_report != second_report:
        raise AssertionError("T29 copied rehearsal is not reproducible")
    if b"BEGIN PRIVATE KEY" in first_stdout or b"sourceIp" in first_stdout:
        raise AssertionError("T29 report exposed source material")
    print("PASS T29 copied fixture produces identical redacted report")


def t30_wave_gate(binary: Path) -> None:
    blocked = fixture()
    blocked["desired"][0]["leases"][0]["addresses"][0]["keepIp"] = True
    blocked["desired"][0]["leases"][0]["addresses"][0]["publicIp"] = "203.0.113.9"
    code, _, report = invoke(binary, blocked)
    if code != 1 or not report or report["blocked"] < 1:
        raise AssertionError("T30 did not stop a blocked preview")
    print("PASS T30 nonzero preview gate stops the wave; no apply path was invoked")


def main() -> int:
    with tempfile.TemporaryDirectory(prefix=".iceslab-e4-rehearsal-", dir=ROOT) as name:
        tmp = Path(name)
        binary = build_binary(tmp)
        run_named_checks(binary, tmp)
    print("PASS rehearsal TemporaryDirectory cleanup")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
