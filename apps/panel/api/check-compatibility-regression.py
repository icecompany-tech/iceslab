"""Regression checks for the narrowly scoped A2 OpenAPI baseline exception."""

import importlib.util
import json
from pathlib import Path


ROOT = Path(__file__).resolve().parents[3]
CHECKER_PATH = Path(__file__).with_name("check-compatibility.py")
spec = importlib.util.spec_from_file_location("compatibility_checker", CHECKER_PATH)
checker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(checker)


def expect_rejection(mutator, message):
    baseline = checker.git("show", checker.INITIAL + ":apps/panel/api/operator-openapi.json")
    candidate = json.loads(
        checker.git("show", checker.A2_OPERATOR_CHECKED_REVISION + ":apps/panel/api/operator-openapi.json")
    )
    mutator(checker._operator_token_schema(candidate))
    try:
        checker.normalize_a2_operator_baseline(
            "operator-openapi.json", checker.INITIAL, baseline, json.dumps(candidate).encode("utf-8")
        )
    except SystemExit:
        return
    raise AssertionError(message)


def main():
    baseline = checker.git("show", checker.INITIAL + ":apps/panel/api/operator-openapi.json")
    candidate = checker.git("show", checker.A2_OPERATOR_CHECKED_REVISION + ":apps/panel/api/operator-openapi.json")
    normalized = checker.normalize_a2_operator_baseline(
        "operator-openapi.json", checker.INITIAL, baseline, candidate
    )
    schema = checker._operator_token_schema(json.loads(normalized))
    if schema["required"] != ["name", "scopes"]:
        raise AssertionError("scopes is not required after normalization")
    ordinary = json.loads(candidate)
    ordinary_schema = checker._operator_token_schema(ordinary)
    ordinary_schema["properties"]["scopes"]["maxItems"] += 1
    ordinary_bytes = json.dumps(ordinary).encode("utf-8")
    if checker.normalize_a2_operator_baseline(
        "operator-openapi.json", checker.A2_OPERATOR_CHECKED_REVISION, candidate, ordinary_bytes
    ) != candidate:
        raise AssertionError("ordinary scopes schema extension was blocked")
    expect_rejection(lambda value: value.__setitem__("required", ["name"]), "scopes became optional")
    expect_rejection(lambda value: value["required"].append("operations"), "another required-field change was masked")
    expect_rejection(lambda value: value["properties"]["scopes"].__setitem__("default", ["*"]), "default rights were accepted")
    print("A2 compatibility regression checks passed")


if __name__ == "__main__":
    main()
