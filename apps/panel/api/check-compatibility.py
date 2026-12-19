"""Check the three independent HTTP contracts against a trusted Git revision."""

import argparse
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


def check(tool, directory, base, filename):
    path = "apps/panel/api/" + filename
    # ls-tree errors (including missing commits) must not select the fallback.
    revision = base if git("ls-tree", "--name-only", base, "--", path).strip() else INITIAL
    before, after = directory / "base.json", directory / "candidate.json"
    before.write_bytes(git("show", revision + ":" + path))
    after.write_bytes((ROOT / path).read_bytes())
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
        for filename in FILES:
            check(args.oasdiff, directory, base, filename)
        verify_detector(args.oasdiff, directory)
    print("OpenAPI compatibility and removal detection passed")


if __name__ == "__main__":
    main()
