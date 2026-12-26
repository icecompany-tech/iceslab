"""Run the same Gherkin suite on isolated copies of one Fastify backup."""

from collections import Counter
import concurrent.futures
import json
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
        # The quota agent emits 10 GiB for every admitted user. Run it
        # before other cases populate All, which inherits every profile.
        name = "00-traffic-limit.feature" if path.name == "traffic-limit.feature" else path.name
        check(not (fixtures / name).exists(), "duplicate feature filename")
        shutil.copyfile(path, fixtures / name)
    check(min(path.name for path in fixtures.glob("*.feature")) == "00-traffic-limit.feature",
          "quota scenario must run first")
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
           "-e", "FEATURES_REQUIRED=1", "-e", "FEATURES_PAIRED=1", "-e", "PANEL_URL=" + url, "-e", "PANEL_ADMIN_USER=" + admin["username"],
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
          summary == ["20 scenarios (20 passed)", "88 steps (88 passed)"], name + " feature suite incomplete")


# One snapshot per database. No credentials, raw HWIDs, generated keys,
# process-specific ports, IDs or wall-clock timestamps enter the comparison.
OUTCOMES = """
SELECT json_build_object(
  'users', (SELECT json_agg(json_build_object(
      'name', u.username, 'status', u.status, 'revoked', u.sub_revoked_at IS NOT NULL,
      'expired', u.expire_at <= now(), 'quota', u.traffic_limit_bytes,
      'used', coalesce(t.used_traffic_bytes,0), 'lifetime', coalesce(t.lifetime_traffic_bytes,0),
      'deviceLimit', u.hwid_device_limit,
      'devices', (SELECT count(*) FROM hwid_user_devices d WHERE d.user_id=u.id)
    ) ORDER BY u.username COLLATE "C")
    FROM users u LEFT JOIN user_traffic t ON t.user_id=u.id),
  'membership', (SELECT json_agg(json_build_array(u.username,g.name) ORDER BY u.username COLLATE "C",g.name COLLATE "C")
    FROM group_members m JOIN users u ON u.id=m.user_id JOIN groups g ON g.id=m.group_id),
  'profiles', (SELECT json_agg(json_build_array(g.name,p.name) ORDER BY g.name COLLATE "C",p.name COLLATE "C")
    FROM group_profiles gp JOIN groups g ON g.id=gp.group_id JOIN profiles p ON p.id=gp.profile_id),
  'selection', (SELECT json_agg(json_build_array(g.name,h.remark) ORDER BY g.name COLLATE "C",h.remark COLLATE "C")
    FROM group_hosts gh JOIN groups g ON g.id=gh.group_id JOIN hosts h ON h.id=gh.host_id),
  'hosts', (SELECT json_agg(json_build_array(h.remark,h.enabled,b.enabled,b.port,n.name,p.name)
    ORDER BY h.remark COLLATE "C")
    FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id
    JOIN nodes n ON n.id=b.node_id JOIN profiles p ON p.id=b.profile_id)
)
"""


def compare_outcomes(old, new):
    # Six explicit squads plus the built-in All squad, which also receives
    # all six profiles and the 19 users without explicit membership.
    sizes = {"users": 25, "membership": 25, "profiles": 12, "selection": 6, "hosts": 7}
    for key, expected in sizes.items():
        for side, snapshot in (("Fastify", old), ("Go", new)):
            check(len(snapshot.get(key) or []) == expected, side + " unexpected " + key + " count")
        if key == "users":
            for left, right in zip(old[key], new[key]):
                for field in left:
                    check(left[field] == right[field], "different stored user field: " + field)
        check(old[key] == new[key], "different stored " + key)

    # Agreement alone is insufficient if both implementations lost a write.
    users = old["users"]
    check(Counter(u["status"] for u in users) == {"active": 22, "expired": 1, "disabled": 1, "limited": 1},
          "unexpected user states")
    check(sum(u["revoked"] for u in users) == 1, "revocation missing")
    check(all(bool(u["expired"]) == (u["status"] == "expired") for u in users), "expiration mismatch")
    check(sum(u["devices"] for u in users) == 1 and
          any(u["deviceLimit"] == u["devices"] == 1 for u in users), "device cap lost")
    quota = 10 * 2**30
    for user in users:
        expected = quota if user["status"] == "limited" else 0
        check(user["used"] == user["lifetime"] == expected, "unexpected usage")
        if expected:
            check(user["quota"] == quota, "traffic limit lost")

    check(Counter(name for name, _ in old["membership"]) == Counter(u["name"] for u in users),
          "expected one membership per subscriber")
    check(sum(group == "All" for _, group in old["membership"]) == 19, "fallback membership mismatch")
    check(sum(group == "All" for group, _ in old["profiles"]) == 6, "fallback profile mismatch")
    for group, host in old["selection"]:
        suffix = group.rsplit("-", 1)[1]
        check(host == "de-1-" + suffix, "wrong host selected for squad")
        check([group, "xray-" + suffix] in old["profiles"], "wrong profile selected for squad")
    for host, enabled, bound, port, node, profile in old["hosts"]:
        check(enabled and bound and port == 443 and host == node and profile == "xray-" + host.rsplit("-", 1)[1],
              "unexpected host binding")
    print("Matched stored access, device limits, usage and host selection for 25 subscribers", flush=True)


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
    for project in (source, target):
        check(project.sql("SELECT NOT EXISTS (SELECT FROM users) AND NOT EXISTS (SELECT FROM nodes)") == "t",
              "paired runs require empty user and node tables")
    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as workers:
        tasks = [workers.submit(scenarios, p, admin, fixtures) for p in (source, target)]
        for task in tasks:
            task.result()
    compare_outcomes(json.loads(source.sql(OUTCOMES)), json.loads(target.sql(OUTCOMES)))


if __name__ == "__main__":
    require(os.environ.get("GO_SUB_IMAGE"), "GO_SUB_IMAGE is required")
    with tempfile.TemporaryDirectory() as temp:
        support["main"](Path(temp), scenario=paired, web=os.environ["GO_WEB_IMAGE"])
