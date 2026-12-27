#!/usr/bin/env python3
"""Offline country example. It requires controlled observations from both networks."""

from __future__ import annotations

from _common_v1 import FixtureError, emit_result, emit_unknown, observation_payload, params, read_input, unknown_for

CHECK = "e4.country.v1"


def main() -> int:
    payload, code = read_input(CHECK)
    if payload is None:
        return code
    try:
        values = params(payload)
        items = observation_payload(values)
        if reason := unknown_for(items):
            return emit_unknown(reason)
        expected = values.get("expectedCountry")
        if not isinstance(expected, str) or len(expected) != 2 or not expected.isascii() or not expected.isalpha():
            raise FixtureError("expectedCountry")
        expected = expected.upper()
        observed = [item.get("country") for item in items]
        if not all(isinstance(value, str) and len(value) == 2 and value.isascii() and value.isalpha() for value in observed):
            raise FixtureError("country")
        observed = [value.upper() for value in observed]
        if observed[0] != observed[1] or observed[0] != expected:
            return emit_result("fail", observed[0], "country_mismatch")
        return emit_result("pass", expected)
    except (FixtureError, ValueError, TypeError, KeyError):
        return emit_unknown("invalid_response")


if __name__ == "__main__":
    raise SystemExit(main())
