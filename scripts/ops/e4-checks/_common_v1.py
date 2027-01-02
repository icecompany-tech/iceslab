#!/usr/bin/env python3
"""Offline-only helpers for the E4 v1 broker-fixture examples."""

from __future__ import annotations

import ipaddress
import json
import sys
from typing import Any


UNKNOWN_REASONS = {"timeout", "captcha", "invalid_response", "observer_unavailable"}
NETWORKS = ("network_a", "network_b")


class FixtureError(ValueError):
    pass


def emit_unknown(reason: str) -> int:
    if reason not in UNKNOWN_REASONS:
        reason = "invalid_response"
    sys.stdout.write(json.dumps({"status": "unknown", "reason": reason}, separators=(",", ":")) + "\n")
    return 0


def emit_result(status: str, value: str | None = None, reason: str | None = None, http_status: int | None = None) -> int:
    result: dict[str, Any] = {"status": status}
    if value is not None:
        result["value"] = value
    if reason is not None:
        result["reason"] = reason
    if http_status is not None:
        result["evidence"] = {"httpStatus": http_status}
    sys.stdout.write(json.dumps(result, separators=(",", ":"), ensure_ascii=True) + "\n")
    return 0


def unique_object(fields):
    decoded = dict(fields)
    if len(decoded) != len(fields):
        raise FixtureError("duplicate key")
    return decoded


def read_input(expected_check: str) -> tuple[dict[str, Any] | None, int]:
    try:
        payload = json.load(sys.stdin, object_pairs_hook=unique_object)
    except (ValueError, RecursionError):
        return None, emit_unknown("invalid_response")
    if not isinstance(payload, dict):
        return None, emit_unknown("invalid_response")
    required = {
        "schema", "check", "version", "mode", "nodeId", "addressId",
        "sourceIp", "expectedPublicIp", "params",
    }
    mode = "ingress" if expected_check == "e4.entry.v1" else "egress"
    if (set(payload) != required or type(payload["schema"]) is not int or payload["schema"] != 1
            or type(payload["version"]) is not int or not 1 <= payload["version"] <= 2**63 - 1
            or payload["mode"] != mode):
        return None, emit_unknown("invalid_response")
    if payload.get("check") != expected_check or not isinstance(payload.get("params"), dict):
        return None, emit_unknown("invalid_response")
    return payload, -1


def params(payload: dict[str, Any]) -> dict[str, Any]:
    values = payload["params"]
    if not all(isinstance(k, str) for k in values):
        raise FixtureError("params keys")
    return values


def observation_payload(values: dict[str, Any]) -> list[dict[str, Any]]:
    raw = values.get("observations")
    if not isinstance(raw, str) or not raw:
        raise FixtureError("observations must be a JSON string")
    decoded = json.loads(raw, object_pairs_hook=unique_object)
    if not isinstance(decoded, list) or len(decoded) != 2:
        raise FixtureError("exactly two observations required")
    by_network: dict[str, dict[str, Any]] = {}
    allowed = {"network", "status", "controlled", "publicIp", "country", "marker", "httpStatus"}
    for item in decoded:
        if not isinstance(item, dict) or set(item) - allowed:
            raise FixtureError("unexpected observation fields")
        network = item.get("network")
        status = item.get("status")
        if network not in NETWORKS or network in by_network or status not in {
            "ok", "timeout", "captcha", "malformed", "network_error", "unavailable",
        }:
            raise FixtureError("invalid observation identity")
        if not isinstance(item.get("controlled"), bool):
            raise FixtureError("controlled must be bool")
        by_network[network] = item
    if set(by_network) != set(NETWORKS):
        raise FixtureError("both networks required")
    return [by_network[name] for name in NETWORKS]


def unknown_for(items: list[dict[str, Any]]) -> str | None:
    for item in items:
        status = item["status"]
        if not item["controlled"] or status in {"network_error", "unavailable"}:
            return "observer_unavailable"
        if status == "timeout":
            return "timeout"
        if status == "captcha":
            return "captcha"
        if status == "malformed":
            return "invalid_response"
    return None


def valid_ip(value: Any) -> bool:
    if not isinstance(value, str) or not value:
        return False
    try:
        ipaddress.ip_address(value)
    except ValueError:
        return False
    return True
