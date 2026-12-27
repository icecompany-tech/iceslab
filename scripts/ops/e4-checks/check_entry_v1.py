"""Evaluate a synthetic ingress marker observed independently from two networks."""
from _common_v1 import emit_result, emit_unknown, observation_payload, params, read_input, unknown_for


def main() -> int:
    payload, code = read_input("e4.entry.v1")
    if payload is None:
        return code
    try:
        items = observation_payload(params(payload))
        if reason := unknown_for(items):
            return emit_unknown(reason)
        if any(type(item.get("httpStatus")) is not int or not 100 <= item["httpStatus"] <= 599
               or not isinstance(item.get("marker"), str) for item in items):
            return emit_unknown("invalid_response")
        if all(item["httpStatus"] == 200 and item["marker"] == "ENTRY_OK" for item in items):
            return emit_result("pass", "both_networks")
        return emit_result("fail", "marker_mismatch", "entry_mismatch")
    except (ValueError, TypeError, KeyError):
        return emit_unknown("invalid_response")


if __name__ == "__main__":
    raise SystemExit(main())
