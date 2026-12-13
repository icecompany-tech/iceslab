"""Run the same Gherkin suite on isolated copies of one Fastify backup."""

import concurrent.futures
import os
from pathlib import Path
import re
import runpy
import secrets
import shutil
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
support = runpy.run_path(str(ROOT / "scripts/ops/test-go-legacy-upgrade.py"))
check = support["check"]


def prepare(root):
    fixtures = root / "cases"
    fixtures.mkdir()
    for path in (ROOT / "apps/panel/features").rglob("*.feature"):
        check(not (fixtures / path.name).exists(), "duplicate feature filename")
        shutil.copyfile(path, fixtures / path.name)
    env = dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0")
    subprocess.run(["go", "test", "-c", "-o", str(fixtures / "features"), "./features"],
                   cwd=ROOT / "apps/panel", env=env, check=True)
    subprocess.run(["go", "build", "-o", str(fixtures / "synth-agent"), "./cmd/synth-agent"],
                   cwd=ROOT / "apps/node", env=env, check=True)
    return fixtures


def scenarios(project, admin, fixtures):
    name = "Go" if project.native else "Fastify"
    url = "http://127.0.0.1:" + ("80" if project.native else "3000")
    # Both the runner and its synthetic agents listen in the panel's namespace.
    # Never stream failed assertions containing response bodies to the CI log.
    cmd = ["docker", "run", "--rm", "--pull", "never", "-i", "--network", "container:" + project.container,
           "--mount", f"type=bind,source={fixtures.as_posix()},target=/cases,readonly",
           "-e", "FEATURES_REQUIRED=1", "-e", "PANEL_URL=" + url, "-e", "PANEL_ADMIN_USER=" + admin["username"],
           "-e", "FEATURES_LOCAL_SUB=" + ("1" if project.native else "0"),
           "-e", "SYNTH_AGENT=/tmp/synth-agent", "--entrypoint", "sh", project.env["LEGACY_IMAGE"], "-ec",
           """read -r PANEL_ADMIN_PASSWORD
              export PANEL_ADMIN_PASSWORD
              cd /tmp
              cp /cases/* .
              chmod +x features synth-agent
              exec ./features -test.v -test.run '^TestScenarios$' -test.timeout 12m"""]
    result = subprocess.run(cmd, env=project.env, input=(admin["password"] + "\n").encode(),
                            capture_output=True, timeout=750)
    text = re.sub(r"\x1b\[[0-9;]*m", "", result.stdout.decode(errors="replace"))
    summary = re.findall(r"^\d+ (?:scenarios|steps) \([\d a-z,]+\)", text, re.M)
    print(name, result.returncode, summary, flush=True)
    check(result.returncode == 0 and "--- PASS: TestScenarios " in text and
          summary == ["20 scenarios (20 passed)", "84 steps (84 passed)"], name + " feature suite incomplete")


def paired(source, target):
    root = Path(source.env["GO_TLS_DIR"])
    fixtures = prepare(root)
    admin = {"username": "qa-admin", "password": secrets.token_hex(24)}
    support["bootstrap"](source, admin)
    initial = source.receipts(98)
    support["restore"](source, target, secrets.token_hex(16))
    check(target.receipts(98) == initial, "different migration history")
    source.up("postgres", "redis")
    source.start(False)
    target.start(True)
    target.up("frontend", "memberships", "scheduler")
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as workers:
        tasks = [workers.submit(scenarios, p, admin, fixtures) for p in (source, target)]
        for task in tasks:
            task.result()


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temp:
        support["main"](Path(temp), scenario=paired, web=os.environ["GO_WEB_IMAGE"])
