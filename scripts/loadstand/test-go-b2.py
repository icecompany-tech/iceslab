"""Exercise the B-2 workload on a disposable local Go panel. No capacity verdict."""

import argparse
from concurrent.futures import ThreadPoolExecutor
import http.client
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


def check_limit_wave(compose, sql, port):
    # Synthetic IDs and old links never leave this disposable project.
    rows = sql("SELECT id,substr(username,4)::int,subscription_token FROM users "
               "WHERE username ~ '^b2u[0-9]+$' AND status='active' ORDER BY 2")
    users = {}
    for row in rows.splitlines():
        uid, number, token = row.split("|")
        users[int(number)] = (str(uuid.UUID(uid)), token)
    require(set(users) == set(range(1, 1002)), "unexpected limit cohort")
    names = {f"b2-{i:03}" for i in range(3)}
    full = {(uid, name) for uid, _ in users.values() for name in names}
    keep = {(users[1001][0], name) for name in names}
    targets = full - keep

    def events():
        lines = compose("--profile", "fleet", "exec", "-T", "synth", "cat", "/tmp/events.ndjson")
        return [json.loads(line) for line in lines.splitlines()]

    def roster(log):
        live = set()
        for event in log:
            key = event["u"], event["n"]
            if event["e"] == "add":
                live.add(key)
            elif event["e"] == "remove":
                live.discard(key)
        return live

    def verify_links(after):
        # Sample both ends of each cohort plus the unaffected control.
        conn = http.client.HTTPConnection("127.0.0.1", int(port.split(":")[1]), timeout=5)
        try:
            for i in (1, 500, 501, 1000, 1001):
                token = users[i][1]
                state = "active" if not after or i == 1001 else "expired" if i <= 500 else "limited"
                expected = 200 if state == "active" else 403
                for page in (False, True):
                    path = f"/v1/subscriptions/{token}" if page else f"/sub/{token}/raw"
                    conn.request("GET", path)
                    response = conn.getresponse()
                    data = response.read()
                    if response.status != expected:
                        return False
                    if page:
                        page_data = json.loads(data)
                        if page_data["user"]["status"] != state or not page_data.get("subUrl"):
                            return False
                        if state != "active" and (page_data["protocols"] or page_data["carriedFormats"]):
                            return False
                    elif expected == 200:
                        if not data.startswith(b"vless://"):
                            return False
                    elif json.loads(data).get("reason") != state.upper():
                        return False
        finally:
            conn.close()
        return True

    for _ in range(45):
        baseline = events()
        if roster(baseline) == full and verify_links(False):
            break
        time.sleep(1)
    else:
        raise SystemExit("missing initial access on agent or subscription")
    watermark = int(sql("SELECT coalesce(max(id),0) FROM panel.river_job"))
    # Change only inputs. The scheduler must perform both transitions itself.
    started = time.monotonic()
    sql("""BEGIN;
        DO $guard$ BEGIN
          IF current_database() <> 'iceslab_b2' OR (SELECT count(*) FROM users) <> 1001
             OR (SELECT count(*) FROM nodes) <> 3 THEN
            RAISE EXCEPTION 'unexpected wave fixture';
          END IF;
        END $guard$;
        UPDATE users SET expire_at=now()-interval '1 minute', traffic_limit_bytes=NULL
          WHERE substr(username,4)::int BETWEEN 1 AND 500;
        UPDATE users SET expire_at=NULL, traffic_limit_bytes=1048576, traffic_limit_strategy='no_reset'
          WHERE substr(username,4)::int BETWEEN 501 AND 1000;
        UPDATE user_traffic SET used_traffic_bytes=greatest(used_traffic_bytes,1048576),
          lifetime_traffic_bytes=greatest(lifetime_traffic_bytes,1048576)
          WHERE user_id IN (SELECT id FROM users WHERE substr(username,4)::int BETWEEN 501 AND 1000);
        COMMIT;""")
    ready = f"""WITH jobs AS (
        SELECT j.kind,j.state,j.metadata->'output' AS result,u.id AS uid,n.id AS nid
        FROM panel.river_job j JOIN users u ON j.args->>'userId'=u.id::text
        LEFT JOIN nodes n ON j.args->>'nodeId'=n.id::text
        WHERE j.id>{watermark} AND j.kind IN ('membership_reconcile','membership_node')
          AND u.username<>'b2u1001'
    )
    SELECT count(*)=4000 AND bool_and(state='completed')
      AND count(DISTINCT uid) FILTER (WHERE kind='membership_reconcile')=1000
      AND count(DISTINCT (uid,nid)) FILTER (WHERE kind='membership_node' AND nid IS NOT NULL
          AND result->>'state'='acknowledged' AND result->>'action'='remove')=3000
    FROM jobs"""
    states = """SELECT count(*)=1001 AND bool_and(status=CASE
        WHEN substr(username,4)::int<=500 THEN 'expired'
        WHEN substr(username,4)::int<=1000 THEN 'limited' ELSE 'active' END)
        FROM users"""
    for query, label in ((states, "scheduler transitions"), (ready, "River acknowledgements")):
        while sql(query) != "t":
            require(time.monotonic() - started < 240, f"timeout waiting for {label}")
            time.sleep(1)
        print(f"B-2 {label} after {time.monotonic()-started:.2f}s", flush=True)
    # Require an actual stats poll after each node's last removal. The original
    # FNV-1a selection for b2u1001 at 1/3 puts it online only on b2-002.
    for _ in range(60):
        log = events()
        require(log[:len(baseline)] == baseline, "agent log discontinuity")
        removed = set()
        polls = {}
        for e in log[len(baseline):]:
            key = e["u"], e["n"]
            if e["e"] == "remove":
                require(key in targets and key not in removed, "unexpected or duplicate agent removal")
                removed.add(key)
                polls.pop(e["n"], None)
            elif e["e"] == "add":
                require(key not in removed, "agent restored removed access")
            elif e["e"] == "stats":
                polls[e["n"]] = e["c"]
        if removed == targets and roster(log) == keep and polls == {"b2-000": 0, "b2-001": 0, "b2-002": 1}:
            require(verify_links(True), "unexpected final subscription response")
            break
        time.sleep(1)
    else:
        raise SystemExit("incorrect final roster, removals or original subscription links")
    require(sql(states) == sql(ready) == "t", "wave changed after convergence")
    print("PASS: 500 expired, 500 limited, 3000 acknowledged agent removals, "
          "control retained on all three nodes, five original links verified, post-removal stats 0/0/1")


# Exact device counts and retention windows for local table sizing.
# P200 measures 14 days of requests. Its 90-day size remains an estimate.
VOLUMES = {
    "z": (30000, 6804, 14521, 5, 648000, 90),
    "p30": (30000, 22200, 47400, 20, 102384000, 90),
    "p200": (200000, 148000, 316000, 50, 106176000, 14),
}


def measure_volume(compose, sql, cell):
    total, active, devices, nodes, rows, days = VOLUMES[cell]
    # Keep the dataset stable while measuring the committed tables.
    compose("stop", "frontend", "sub", "scheduler", "geo", "notifications", "memberships", "api")
    disk = compose("exec", "-T", "postgres", "df", "-Pk", "/var/lib/postgresql/data")
    require(int(disk.splitlines()[-1].split()[-3]) >= 50 * 1024**2, "need 50 GiB free on the PostgreSQL volume")
    shape = sql("""SELECT count(*),min(n),max(n) FROM (
        SELECT g.id,count(DISTINCT b.node_id) n
        FROM groups g LEFT JOIN group_hosts gh ON gh.group_id=g.id
        LEFT JOIN hosts h ON h.id=gh.host_id
        LEFT JOIN profile_node_bindings b ON b.id=h.binding_id
        WHERE g.name LIKE 'b2-squad-%' GROUP BY g.id
    ) rings""")
    require(shape == f"{nodes}|3|3" and sql("SELECT count(*) FROM nodes") == str(nodes),
            "wrong fleet or squad reach")
    print(f"B-2 {cell} sizing: {nodes} nodes, {total} users, {rows} request rows", flush=True)
    started = time.monotonic()
    counts = sql((HERE / "seed.sql").read_text(encoding="utf-8"),
                 "-v", f"users={total}", "-v", f"active={active}", "-v", f"devices={devices}",
                 "-v", f"history_rows={rows}", "-v", f"history_days={days}", "-v", "usage_days=180",
                 timeout=5400).splitlines()
    expected = f"{total}|{active}|{devices}|{rows}|{(active + active // 5) * 90}"
    require(expected in counts, "unexpected committed row counts")
    sizes = sql("""SELECT relname,pg_table_size(oid),pg_indexes_size(oid),pg_total_relation_size(oid)
        FROM pg_class WHERE relnamespace='public'::regnamespace AND relkind='r' AND relname IN
        ('users','group_members','user_traffic','hwid_user_devices',
         'subscription_request_history','node_user_usage_history') ORDER BY relname""")
    require(len(sizes.splitlines()) == 6, "missing measured table")
    for line in sizes.splitlines():
        table, data, indexes, size = line.split("|")
        require(int(data) > 0 and int(indexes) > 0 and int(size) == int(data) + int(indexes), "invalid table size")
        print(f"{cell} {table} data_bytes={data} index_bytes={indexes} total_bytes={size}")
    db_bytes = int(sql("SELECT pg_database_size(current_database())"))
    print(f"{cell} database_bytes={db_bytes}")
    print(f"PASS: {cell} users|active|devices|requests|usage={expected}, "
          f"request_days={days}, usage_days=180, seed_and_vacuum_s={time.monotonic()-started:.1f}")


def exercise(compose, root, *, wave=False, volume=None):
    def sql(statement, *options, timeout=180):
        return compose("exec", "-T", "postgres", "psql", "-XAtq", "-v", "ON_ERROR_STOP=1",
                       "-U", "postgres", "-d", "iceslab_b2", *options, stdin=statement, timeout=timeout)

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
        result = subprocess.run(["node", script, *args], cwd=root, env=env, capture_output=True, timeout=240 if volume else 90)
        require(result.returncode == 0, f"{script} failed")

    sql((HERE / "stand-init.sql").read_text(encoding="utf-8"))
    client("setup.mjs", str(VOLUMES[volume][3]) if volume else "3", "synth", "3")
    if volume:
        return measure_volume(compose, sql, volume)
    work = root / ".work"
    load = work / "load"
    load.mkdir()
    shutil.copyfile(work / "state.json", load / "state.json")
    population, active = (1001, 1001) if wave else (120, 90)
    sql((HERE / "seed.sql").read_text(encoding="utf-8"), "-v", f"users={population}", "-v", f"active={active}",
        "-v", "history_rows=240", "-v", "history_days=2", "-v", "usage_days=2")
    if not wave:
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
    if wave:
        return check_limit_wave(compose, sql, port)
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
    parser = argparse.ArgumentParser()
    modes = parser.add_mutually_exclusive_group()
    modes.add_argument("--limit-wave", action="store_true")
    modes.add_argument("--volume", choices=VOLUMES)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory() as temp:
        def scenario(compose, root):
            exercise(compose, root, wave=args.limit_wave, volume=args.volume)

        harness["main"](Path(temp), scenario=scenario, overlay=HERE / "docker-compose.go-b2.yml")
