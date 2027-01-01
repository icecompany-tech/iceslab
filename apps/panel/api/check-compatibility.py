"""Check the three independent HTTP contracts against a trusted Git revision."""

import argparse
import copy
import hashlib
import json
from pathlib import Path
import re
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[3]
# First blackhole revision with all three contracts. PRs into the old stack
# and the first push of a new document have no corresponding base blob.
INITIAL = "ef5f23b849965b56d3dedc5ffdc37a1adc4cc096"
FILES = ("openapi.json", "operator-openapi.json", "subscription-v1-openapi.json")
A2_OPERATOR_BASELINE_SHA256 = "34cc6be3752875fa675e05890039bd0dcc439b43cb67e4877670e6a06e87c867"
A2_OPERATOR_CHECKED_REVISION = "62e0eb5f68a56cce936d76479242579ca89c7c89"
A2_OPERATOR_REQUEST = ("/api/api-tokens", "post", "requestBody", "content", "application/json", "schema")


def git(*args):
    return subprocess.check_output(["git", *args], cwd=ROOT)


def compare(tool, directory, before, after):
    # A private cwd prevents an unreviewed .oasdiff config in the checkout
    # from silently disabling rules. All documents must be self-contained.
    return subprocess.run(
        [tool, "breaking", "--allow-external-refs=false", "--fail-on", "WARN",
         "--severity-levels", ROOT / "apps/panel/api/oasdiff-levels.txt", before, after],
        cwd=directory, capture_output=True, text=True, encoding="utf-8", check=False,
    )


def _operator_token_schema(document):
    value = document["paths"][A2_OPERATOR_REQUEST[0]]
    for part in A2_OPERATOR_REQUEST[1:]:
        value = value[part]
    return value


def normalize_a2_operator_baseline(filename, revision, baseline, candidate):
    """Normalize only the reviewed A2 required-field delta in a baseline copy."""
    if filename != "operator-openapi.json" or hashlib.sha256(baseline).hexdigest() != A2_OPERATOR_BASELINE_SHA256:
        return baseline
    if revision != INITIAL:
        raise SystemExit("unexpected operator baseline for the A2 compatibility exception")
    try:
        before = json.loads(baseline)
        after = json.loads(candidate)
        before_schema = _operator_token_schema(before)
        after_schema = _operator_token_schema(after)
    except (KeyError, TypeError, json.JSONDecodeError) as error:
        raise SystemExit("invalid operator baseline for the A2 compatibility exception") from error

    before_required = before_schema.get("required")
    after_required = after_schema.get("required")
    if before_required != ["name"] or after_required != ["name", "scopes"]:
        raise SystemExit("A2 compatibility exception requires only name -> name,scopes")
    before_scopes = before_schema.get("properties", {}).get("scopes")
    after_scopes = after_schema.get("properties", {}).get("scopes")
    if before_scopes != after_scopes or not isinstance(before_scopes, dict):
        raise SystemExit("A2 compatibility exception requires an unchanged scopes schema")
    for field in ("operations", "scopes"):
        if "default" in before_schema.get("properties", {}).get(field, {}):
            raise SystemExit("A2 compatibility exception cannot introduce default rights")
        if "default" in after_schema.get("properties", {}).get(field, {}):
            raise SystemExit("A2 compatibility exception cannot introduce default rights")

    normalized = copy.deepcopy(before)
    _operator_token_schema(normalized)["required"] = ["name", "scopes"]
    return json.dumps(normalized, ensure_ascii=False, indent=2).encode("utf-8")


def check(tool, directory, base, filename):
    path = "apps/panel/api/" + filename
    # ls-tree errors (including missing commits) must not select the fallback.
    revision = base if git("ls-tree", "--name-only", base, "--", path).strip() else INITIAL
    before, after = directory / "base.json", directory / "candidate.json"
    baseline = git("show", revision + ":" + path)
    candidate = (ROOT / path).read_bytes()
    before.write_bytes(normalize_a2_operator_baseline(filename, revision, baseline, candidate))
    after.write_bytes(candidate)
    print(f"{path} against {revision}", flush=True)
    result = compare(tool, directory, before, after)
    print(result.stdout, end="")
    if result.returncode:
        raise SystemExit(result.stderr or f"{filename} failed compatibility checks")


def verify_detector(tool, directory):
    original = ROOT / "apps/panel/api/subscription-v1-openapi.json"
    spec = json.loads(original.read_bytes())
    route = spec["paths"]["/v1/subscriptions/{token}"]
    responses = route["get"]["responses"]
    user = spec["components"]["schemas"]["User"]
    trial = directory / "probe.json"

    # An additive change must remain possible, even with stricter levels.
    route["parameters"].append({"in": "query", "name": "probe", "schema": {"type": "string"}})
    trial.write_text(json.dumps(spec), encoding="utf-8")
    if compare(tool, directory, original, trial).returncode:
        raise SystemExit("oasdiff rejected a new optional query parameter")

    # Exercise independent rules together, without masking a missing field
    # by removing its parent operation or the entire response.
    for code in ("403", "404"):
        del route["head"]["responses"][code]
    del responses["200"]["headers"]["Referrer-Policy"]
    next(p for p in route["parameters"] if p["name"] == "topN")["schema"]["maximum"] = 12
    del responses["200"]["content"]["application/json"]["schema"]["properties"]["appIds"]
    responses["200"]["content"]["application/json"]["schema"]["required"].remove("subUrl")
    responses["403"]["content"]["application/json"]["schema"]["oneOf"].pop()
    user["required"].remove("trafficUsedBytes")
    del user["properties"]["trafficUsedBytes"]
    user["required"].remove("expireAt")
    user["properties"]["trafficLimitBytes"]["type"] = "integer"
    user["properties"]["username"]["type"] = ["string", "null"]
    trial.write_text(json.dumps(spec), encoding="utf-8")
    result = compare(tool, directory, original, trial)
    expected = (
        "response-non-success-status-removed", "required-response-header-removed",
        "request-parameter-max-decreased", "response-optional-property-removed",
        "response-property-became-optional", "response-body-one-of-removed",
        "response-required-property-removed", "response-property-became-not-nullable",
        "response-property-became-nullable",
    )
    if result.returncode != 1:
        raise SystemExit("unexpected oasdiff result for incompatible subscription changes")
    for rule in expected:
        if f"[{rule}]" not in result.stdout:
            raise SystemExit(f"oasdiff failed to report {rule}")
    for field in ("403", "404", "subUrl", "expireAt", "trafficUsedBytes"):
        if field not in result.stdout:
            raise SystemExit(f"oasdiff missed the change to {field}")


def verify_a2_normalizer():
    baseline = git("show", INITIAL + ":apps/panel/api/operator-openapi.json")
    candidate = git("show", A2_OPERATOR_CHECKED_REVISION + ":apps/panel/api/operator-openapi.json")
    normalized = normalize_a2_operator_baseline("operator-openapi.json", INITIAL, baseline, candidate)
    original = json.loads(baseline)
    checked = json.loads(normalized)
    if _operator_token_schema(checked)["required"] != ["name", "scopes"]:
        raise SystemExit("A2 normalizer did not require scopes")
    original_schema = _operator_token_schema(original)
    original_schema["required"] = ["name", "scopes"]
    if original != checked:
        raise SystemExit("A2 normalizer changed more than the reviewed required field")

    ordinary = json.loads(candidate)
    ordinary_schema = _operator_token_schema(ordinary)
    ordinary_schema["properties"]["scopes"]["maxItems"] += 1
    ordinary_bytes = json.dumps(ordinary).encode("utf-8")
    if normalize_a2_operator_baseline(
        "operator-openapi.json", A2_OPERATOR_CHECKED_REVISION, candidate, ordinary_bytes
    ) != candidate:
        raise SystemExit("A2 normalizer blocked an ordinary scopes schema extension")

    def must_reject(mutator, message):
        probe = json.loads(candidate)
        mutator(_operator_token_schema(probe))
        try:
            normalize_a2_operator_baseline("operator-openapi.json", INITIAL, baseline, json.dumps(probe).encode("utf-8"))
        except SystemExit:
            return
        raise SystemExit(message)

    must_reject(lambda schema: schema.__setitem__("required", ["name"]), "A2 guard accepted a candidate without required scopes")
    must_reject(lambda schema: schema["required"].append("operations"), "A2 guard masked another required-field change")
    must_reject(lambda schema: schema["properties"]["scopes"].__setitem__("default", ["*"]), "A2 guard accepted default rights")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="")
    parser.add_argument("--oasdiff", default="oasdiff")
    args = parser.parse_args()
    base = args.base
    if not base or base == "0" * 40:
        base = git("rev-parse", "--verify", "HEAD^1").decode().strip()
    if not re.fullmatch("[0-9a-f]{40}", base):
        raise SystemExit("expected a full base commit SHA")
    with tempfile.TemporaryDirectory() as temp:
        directory = Path(temp)
        verify_a2_normalizer()
        for filename in FILES:
            check(args.oasdiff, directory, base, filename)
        verify_detector(args.oasdiff, directory)
    print("OpenAPI compatibility and removal detection passed")


if __name__ == "__main__":
    main()
