"""Exercise the same JSON fixtures against the standalone node DTOs."""

import json
from pathlib import Path
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[3]
NODE = ROOT / "apps/node"
DTO = NODE / "internal/dto"
ROSTER = "TestRosterJSONCompatibility"
INBOUNDS = "TestApplyInboundsJSONCompatibility"


def run(directory, mapping, expected_failure=None):
    overlay = directory / "overlay.json"
    overlay.write_text(json.dumps({"Replace": mapping}), encoding="utf-8")
    result = subprocess.run(
        ["go", "test", "-overlay", overlay, "-count=1", "-v", "./internal/dto"],
        cwd=NODE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, check=False,
    )
    log = result.stdout
    if expected_failure is None:
        print(log, end="")
        result.check_returncode()
        for name in (ROSTER, INBOUNDS):
            if f"--- PASS: {name} " not in log:
                raise SystemExit(f"{name} did not run on the agent")
        return
    failures = [line.split()[2] for line in log.splitlines() if line.startswith("--- FAIL: ")]
    if (result.returncode != 1 or failures != [expected_failure]
            or "changed the JSON shape or a value" not in log):
        print(log, end="")
        raise SystemExit(f"expected a wire mismatch in {expected_failure}")


def main():
    with tempfile.TemporaryDirectory() as tmp:
        directory = Path(tmp)
        fixture = directory / "compatibility_test.go"
        src = (ROOT / "packages/contract" / fixture.name).read_text(encoding="utf-8")
        fixture.write_text(src.replace("package contract", "package dto", 1), encoding="utf-8")
        mapping = {str(DTO / fixture.name): str(fixture)}
        run(directory, mapping)

        original = DTO / "dto.go"
        source = original.read_text(encoding="utf-8")
        for model, field, test in (("AddUserRequest", "inboundIds", ROSTER),
                                   ("ChainUserCore", "tproxy3", INBOUNDS)):
            start = source.index("type " + model + " struct {")
            end = source.index("\n}", start)
            block = source[start:end]
            tag = 'json:"' + field + ',omitempty"'
            if block.count(tag) != 1:
                raise SystemExit(f"expected one {field} JSON tag in {model}")
            mutated = directory / "dto.go"
            changed = block.replace(tag, 'json:"renamed,omitempty"')
            mutated.write_text(source[:start] + changed + source[end:], encoding="utf-8")
            run(directory, {**mapping, str(original): str(mutated)}, test)
            print(f"Detected renamed {field} in {test}")


if __name__ == "__main__":
    main()
