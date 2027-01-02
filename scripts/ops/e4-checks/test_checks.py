#!/usr/bin/env python3
"""Stdlib-only offline tests for the four v1 examples."""

from __future__ import annotations

import json
import subprocess
import sys
import unittest
from pathlib import Path


ROOT = Path(__file__).resolve().parent
OBS = [
    {"network": "network_a", "status": "ok", "controlled": True},
    {"network": "network_b", "status": "ok", "controlled": True},
]


def run(name: str, payload: dict) -> dict:
    proc = subprocess.run(
        [sys.executable, str(ROOT / name)],
        input=json.dumps(payload) + "\n",
        text=True,
        capture_output=True,
        check=False,
    )
    if proc.returncode != 0 or proc.stderr or proc.stdout.count("\n") != 1:
        raise AssertionError((proc.returncode, proc.stdout, proc.stderr))
    return json.loads(proc.stdout)


def payload(check: str, params: dict, expected: str = "") -> dict:
    return {
        "schema": 1, "check": check, "version": 1, "mode": "egress",
        "nodeId": "node-1", "addressId": "address-1", "sourceIp": "192.0.2.11",
        "expectedPublicIp": expected, "params": params,
    }


class Checks(unittest.TestCase):
    def test_nat_both_networks_and_mismatch(self) -> None:
        obs = [dict(x, publicIp="198.51.100.11") for x in OBS]
        p = payload("e4.nat_ip.v1", {"observations": json.dumps(obs)}, "198.51.100.11")
        self.assertEqual(run("check_nat_ip_v1.py", p), {"status": "pass", "value": "198.51.100.11"})
        obs[1]["publicIp"] = "198.51.100.12"
        p["params"]["observations"] = json.dumps(obs)
        self.assertEqual(run("check_nat_ip_v1.py", p), {"status": "fail", "value": "mismatch", "reason": "nat_mismatch"})

    def test_entry_observers_and_new_configuration_version(self) -> None:
        obs = [dict(x, marker="ENTRY_OK", httpStatus=200) for x in OBS]
        p = payload("e4.entry.v1", {"observations": json.dumps(obs)})
        p.update(mode="ingress", version=2)
        name = "check_entry_v1.py"
        self.assertEqual(run(name, p), {"status": "pass", "value": "both_networks"})
        obs[1]["controlled"] = False
        p["params"]["observations"] = json.dumps(obs)
        self.assertEqual(run(name, p), {"status": "unknown", "reason": "observer_unavailable"})
        obs[1].update(controlled=True, marker="different")
        p["params"]["observations"] = json.dumps(obs)
        self.assertEqual(run(name, p)["status"], "fail")
        p["params"]["observations"] = json.dumps(obs).replace('"controlled": true', '"controlled": false,"controlled": true')
        self.assertEqual(run(name, p)["status"], "unknown")
        p["mode"] = "egress"
        self.assertEqual(run(name, p)["reason"], "invalid_response")

    def test_country_both_networks(self) -> None:
        obs = [dict(x, country="de") for x in OBS]
        p = payload("e4.country.v1", {"expectedCountry": "DE", "observations": json.dumps(obs)})
        self.assertEqual(run("check_country_v1.py", p), {"status": "pass", "value": "DE"})

    def test_gemini_marker(self) -> None:
        obs = [dict(x, marker="GEMINI_OK", httpStatus=200) for x in OBS]
        p = payload("e4.gemini.v1", {"observations": json.dumps(obs)})
        self.assertEqual(run("check_gemini_v1.py", p), {"status": "pass", "value": "GEMINI_OK", "evidence": {"httpStatus": 200}})

    def test_unknown_terminal_conditions(self) -> None:
        for name, check, extra in [
            ("check_nat_ip_v1.py", "e4.nat_ip.v1", {}),
            ("check_country_v1.py", "e4.country.v1", {"expectedCountry": "DE"}),
            ("check_gemini_v1.py", "e4.gemini.v1", {}),
        ]:
            for status, reason in [("timeout", "timeout"), ("captcha", "captcha"), ("malformed", "invalid_response"), ("network_error", "observer_unavailable")]:
                obs = [dict(x, status=status) for x in OBS]
                params = {"observations": json.dumps(obs), **extra}
                p = payload(check, params, "198.51.100.11")
                self.assertEqual(run(name, p), {"status": "unknown", "reason": reason})

    def test_rejects_one_network_and_trailing_object(self) -> None:
        p = payload("e4.nat_ip.v1", {"observations": json.dumps([dict(OBS[0], publicIp="198.51.100.11")])}, "198.51.100.11")
        self.assertEqual(run("check_nat_ip_v1.py", p), {"status": "unknown", "reason": "invalid_response"})
        script = ROOT / "check_nat_ip_v1.py"
        proc = subprocess.run([sys.executable, str(script)], input=json.dumps(p) + json.dumps(p), text=True, capture_output=True)
        self.assertEqual(proc.returncode, 0)
        self.assertEqual(json.loads(proc.stdout), {"status": "unknown", "reason": "invalid_response"})


if __name__ == "__main__":
    unittest.main(verbosity=2)
