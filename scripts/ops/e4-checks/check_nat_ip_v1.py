#!/usr/bin/env python3
"""Offline NAT-IP example. Input is one ScriptInput v1 JSON object."""

from __future__ import annotations

from _common_v1 import FixtureError, emit_result, emit_unknown, observation_payload, params, read_input, unknown_for, valid_ip

CHECK = "e4.nat_ip.v1"


def main() -> int:
    payload, code = read_input(CHECK)
    if payload is None:
        return code
    try:
        values = params(payload)
        items = observation_payload(values)
        if reason := unknown_for(items):
            return emit_unknown(reason)
        expected = payload["expectedPublicIp"]
        if not valid_ip(expected):
            raise FixtureError("expectedPublicIp")
        observed = [item.get("publicIp") for item in items]
        if not all(valid_ip(value) for value in observed):
            raise FixtureError("publicIp")
        if observed[0] != observed[1] or observed[0] != expected:
            return emit_result("fail", "mismatch", "nat_mismatch")
        return emit_result("pass", expected)
    except (FixtureError, ValueError, TypeError, KeyError):
        return emit_unknown("invalid_response")


if __name__ == "__main__":
    raise SystemExit(main())
