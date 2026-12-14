"""Exercise the B-2 workload on a disposable local Go panel. No capacity verdict."""

from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import runpy
import secrets
import shutil
import subprocess
import tempfile
import time
import uuid

HERE = Path(__file__).resolve().parent
harness = runpy.run_path(str(HERE.parent / "ops/test-go-compose.py"))
require = harness["require"]


def exercise(compose, root):
    def sql(statement, *options):
        return compose("exec", "-T", "postgres", "psql", "-XAtq", "-v", "ON_ERROR_STOP=1",
                       "-U", "postgres", "-d", "iceslab_b2", *options, stdin=statement)

    def wait(statement, message):
        for _ in range(60):
            if sql(statement) == "t":
                return
            time.sleep(1)
        raise SystemExit(message)

    port = compose("port", "api", "80")
    require(port.startswith("127.0.0.1:") and port[10:].isdigit(), "unexpected nginx bind")
    password = secrets.token_hex(24)
    compose("exec", "-T", "api", "iceslab", "api", "first-admin", "b2-admin",
            stdin=password + "\n")

    def client(script, *args):
        # setup and push resolve their private .work relative to their own files.
        shutil.copyfile(HERE / script, root / script)
        env = {**os.environ, "PANEL_URL": "http://" + port, "B2_ADMIN_USER": "b2-admin",
               "B2_ADMIN_PASSWORD": password, "NO_PROXY": "127.0.0.1"}
        result = subprocess.run(["node", script, *args], cwd=root, env=env, capture_output=True, timeout=90)
        require(result.returncode == 0, f"{script} failed")

    sql((HERE / "stand-init.sql").read_text(encoding="utf-8"))
    client("setup.mjs", "3", "synth", "3")
    work = root / ".work"
    load = work / "load"
    load.mkdir()
    shutil.copyfile(work / "state.json", load / "state.json")
    sql((HERE / "seed.sql").read_text(encoding="utf-8"), "-v", "users=120", "-v", "active=90",
        "-v", "history_rows=240", "-v", "history_days=2", "-v", "usage_days=2")
    require(sql("SELECT (SELECT count(*) FROM subscription_request_history)=240 AND "
                "(SELECT count(*) FROM node_user_usage_history)=108") == "t", "incomplete seed history")
    devices = sql((HERE / "tokens.sql").read_text(encoding="utf-8"))
    require(len(devices.splitlines()) == 192, "wrong active device count")
    (load / "tokens.csv").write_bytes((devices + "\n").encode("ascii"))
    compose("up", "-d", "--no-build", "--pull", "never", "synth")
    revision = int(sql("SELECT max(desired_revision) FROM nodes"))
    client("push.mjs")
    wait("SELECT count(*)=3 AND bool_and(status='online' AND desired_revision=applied_revision "
         f"AND applied_revision>{revision}) FROM nodes", "fleet did not converge")
    # synth-agent uses FNV-1a(node name + user UUID) with online share divided
    # by reach. The deterministic seed places 32, 25 and 29 active counters.
    wait("""SELECT array_agg(total ORDER BY name)=ARRAY[32,25,29]::bigint[] FROM (
             SELECT n.name,count(DISTINCT s.user_id) AS total FROM nodes n
             JOIN node_user_traffic_snapshot s ON n.id=s.node_id
             JOIN users u ON s.user_id=u.id WHERE u.status='active' GROUP BY n.name
         ) counts""", "online counter distribution mismatch")
    print("PASS: B-2 fleet, seed, profile push and per-node stats", flush=True)

    def run(script, rate, seconds):
        compose("run", "--rm", "--no-deps", "--pull", "never", "-T", "k6", "run", "--quiet",
                "-e", rate, "-e", "VERIFY_BODIES=1", "-e", "DEEP_PAGE=4",
                "-e", f"DURATION={seconds}s", "-e", "VUS=5", "-e", "MAX_VUS=20",
                f"/scripts/{script}.js")
        report = json.loads((load / f"{script}-summary.json").read_text(encoding="utf-8"))
        metrics = report["metrics"]
        count = metrics["http_reqs"]["values"]["count"]
        require(metrics["http_req_failed"]["values"]["rate"] == 0, f"{script} HTTP failures")
        require(metrics.get("dropped_iterations", {}).get("values", {}).get("count", 0) == 0,
                f"{script} dropped iterations")
        if script == "sub":
            require(metrics["sub_invalid_body"]["values"]["count"] == 0, "invalid subscription body")
        if script == "screens":
            require(metrics.get("screen_not_200", {}).get("values", {}).get("count", 0) == 0,
                    "operator screen refused")
        return count

    before = int(sql("SELECT count(*) FROM subscription_request_history"))
    with ThreadPoolExecutor(max_workers=3) as pool:
        sub_job = pool.submit(run, "sub", "RATE=10", 10)
        sale_job = pool.submit(run, "sales", "PER_MINUTE=100", 10)
        screen_job = pool.submit(run, "screens", "RATE=1", 10)
        requests, sales, screens = sub_job.result(), sale_job.result(), screen_job.result()
    require(10 <= screens <= 11, "unexpected screen count")
    require(100 <= requests <= 101, "unexpected subscription count")
    wait(f"SELECT count(*)={before + requests} FROM subscription_request_history", "journal count mismatch")
    require(sql("SELECT coalesce(sum(skipped_sequences),0) FROM panel.subscription_journal_streams") == "0",
            "journal gap")
    require(16 <= sales <= 17, "unexpected sales count")
    wait(f"""SELECT count(*)={sales * 3} AND count(DISTINCT (u.id,n.id))={sales * 3}
             FROM panel.river_job j JOIN users u ON j.args->>'userId'=u.id::text
             JOIN nodes n ON j.args->>'nodeId'=n.id::text
             WHERE u.username LIKE 'b2s-%' AND j.kind='membership_node' AND j.state='completed'
               AND j.metadata->'output'->>'state'='acknowledged'
               AND j.metadata->'output'->>'action'='add'""", "sales acknowledgement mismatch")
    added = {str(uuid.UUID(uid)) for uid in sql("SELECT id FROM users WHERE username LIKE 'b2s-%'").splitlines()}
    require(len(added) == sales, "missing sold users")
    expected = {(uid, f"b2-{index:03}") for uid in added for index in range(3)}
    for _ in range(10):
        events = compose("--profile", "fleet", "exec", "-T", "synth", "cat", "/tmp/events.ndjson")
        seen = {(event["u"], event["n"]) for event in map(json.loads, events.splitlines())
                if event["e"] == "add" and event.get("u") in added}
        if seen == expected:
            break
        time.sleep(1)
    else:
        raise SystemExit("missing agent add events")
    print(f"PASS: {requests} subscription requests and journal entries, {sales} sales, {len(seen)} agent adds, {screens} screens")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temp:
        harness["main"](Path(temp), scenario=exercise, overlay=HERE / "docker-compose.go-b2.yml")
