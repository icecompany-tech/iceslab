#!/usr/bin/env python3
"""Offline Gemini response-marker example; it never contacts Gemini or a network."""

from __future__ import annotations

from _common_v1 import FixtureError, emit_result, emit_unknown, observation_payload, params, read_input, unknown_for

CHECK = "e4.gemini.v1"


def main() -> int:
    payload, code = read_input(CHECK)
    if payload is None:
        return code
    try:
        values = params(payload)
        items = observation_payload(values)
        if reason := unknown_for(items):
            return emit_unknown(reason)
        expected = values.get("expectedMarker", "GEMINI_OK")
        if not isinstance(expected, str) or not expected or len(expected) > 256:
            raise FixtureError("expectedMarker")
        for item in items:
            http_status = item.get("httpStatus")
            if isinstance(http_status, bool) or not isinstance(http_status, int) or not 100 <= http_status <= 599:
                raise FixtureError("httpStatus")
            if http_status != 200 or item.get("marker") != expected:
                return emit_result("fail", "marker_mismatch", "gemini_mismatch", http_status)
        return emit_result("pass", expected, http_status=200)
    except (FixtureError, ValueError, TypeError, KeyError):
        return emit_unknown("invalid_response")


if __name__ == "__main__":
    raise SystemExit(main())
