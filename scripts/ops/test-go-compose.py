"""Run a disposable Go Compose project with local images and synthetic data."""

import http.client
import json
import os
from pathlib import Path
import re
import runpy
import secrets
import shutil
import subprocess
import tempfile
import time
import uuid

ROOT = Path(__file__).resolve().parents[2]


def require(value, message):
    if not value:
        raise SystemExit(message)


def agent_events(compose, *, pause=time.sleep):
    # A bufio flush can end mid-record. Wait for the next flush without
    # discarding a tail or accepting a replacement/truncated file.
    previous = ""
    for attempt in range(5):
        if attempt:
            pause(0.8)
        data = compose("--profile", "fleet", "exec", "-T", "synth", "cat",
                       "/tmp/events.ndjson", raw=True)
        require(data.startswith(previous), "agent log changed during read")
        if not data or data.endswith("\n"):
            return [json.loads(line) for line in data.splitlines()]
        previous = data
    raise SystemExit("incomplete agent event after repeated reads")


def check_agent_events():
    def read(*snapshots):
        values = iter(snapshots)
        return agent_events(lambda *args, raw: next(values) if raw else None, pause=lambda _: None)

    first = '{"e":"add"}\n'
    tail = '{"e":"rem'
    require(read(*([first + tail] * 4), first + tail + 'ove"}\n') == [{"e": "add"}, {"e": "remove"}],
            "lost split event")
    for snapshots, error in [
        ([first + tail] * 5, SystemExit),
        ([first + tail, first], SystemExit),
        ([first + tail + "\n"], json.JSONDecodeError),
        ([tail + "\n" + first], json.JSONDecodeError),
    ]:
        try:
            read(*snapshots)
        except error:
            continue
        raise SystemExit("accepted corrupt agent log")


def certificates(root):
    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=root, check=True, stderr=subprocess.PIPE)

    openssl("req", "-x509", "-newkey", "ed25519", "-nodes", "-days", "1",
            "-addext", "basicConstraints=critical,CA:TRUE,pathlen:0",
            "-addext", "keyUsage=critical,keyCertSign,cRLSign",
            "-subj", "/CN=compose-qa", "-keyout", "ca.key", "-out", "ca.crt")
    for name, role in [("server", "api"), ("client", "sub")]:
        folder = root / role
        folder.mkdir()
        shutil.copyfile(root / "ca.crt", folder / "ca.crt")
        ext = "basicConstraints=critical,CA:FALSE\nkeyUsage=critical,digitalSignature\n"
        ext += f"extendedKeyUsage={name}Auth\n"
        if name == "server":
            ext += "subjectAltName=IP:127.0.0.1\n"
        (root / "ext").write_text(ext, encoding="ascii")
        openssl("req", "-new", "-newkey", "ed25519", "-nodes", "-subj", f"/CN={name}",
                "-keyout", f"{role}/{name}.key", "-out", "request.csr")
        openssl("x509", "-req", "-in", "request.csr", "-CA", "ca.crt", "-CAkey", "ca.key",
                "-CAcreateserial", "-days", "1", "-extfile", "ext", "-out", f"{role}/{name}.crt")
        openssl("verify", "-x509_strict", "-CAfile", "ca.crt", f"{role}/{name}.crt")
        # The parent is private (0700); only the role subdirectory is mounted.
        folder.chmod(0o755)
        for file in folder.iterdir():
            file.chmod(0o644)


def check_namespace_errors(join_failed):
    # Docker can resolve the API PID just before the old process disappears.
    error = ("failed to create task for container: failed to create shim task: "
             "OCI runtime create failed: runc create failed: unable to create new parent process: "
             "namespace path: lstat /proc/1466/ns/net: no such file or directory")
    failed = dict(status="exited", code=127, restart="unless-stopped", error=error)
    require(join_failed(failed), "missed stale API network namespace")
    for change in (
        dict(status="running"), dict(code=0), dict(code=128), dict(restart="no"),
        dict(error=""), dict(error="exec: executable file not found"),
        dict(error=error.replace("/ns/net", "/ns/mnt")),
        dict(error=error.replace("1466", "self")),
        dict(error=error.replace("no such file or directory", "permission denied")),
        dict(error=error + " (unrelated)"),
    ):
        require(not join_failed({**failed, **change}), "unsafe Docker recovery match")


    from unittest.mock import patch
    recover = join_failed.__globals__["recover"]
    states = {"sub": dict(failed, network="container:api"),
              "frontend": dict(failed, network="container:api", error="exec failed")}
    calls = []
    with patch.dict(recover.__globals__, container=lambda project, root, role: role,
                    state=states.get, wait_healthy=lambda *args: None,
                    docker=lambda *args: calls.append(args)):
        try:
            recover("test", "/test")
        except SystemExit as exc:
            require("frontend failed for a different reason" in str(exc), "unexpected refusal")
        else:
            raise AssertionError("unrelated frontend failure reported as recovered")
    require(calls == [("start", "sub")], "started an unrelated failure")


def exercise_recovery(compose):
    # Start the dependents before their network namespace exists. Docker
    # persists the error even after the API is up, as on a cold daemon start.
    recovery = runpy.run_path(str(ROOT / "scripts/ops/go-recover.py"))
    check_namespace_errors(recovery["join_failed"])
    docker, recover = recovery["docker"], recovery["recover"]
    ids = {role: compose("ps", "-q", role) for role in ("api", "sub", "frontend")}
    project = docker("inspect", "-f", '{{index .Config.Labels "com.docker.compose.project"}}', ids["api"])
    require(project.startswith("iceslab-qa-"), "expected a disposable Go project")
    compose("stop", "frontend", "sub", "api")
    for role in ("frontend", "sub"):
        result = subprocess.run(["docker", "start", ids[role]], capture_output=True, timeout=30)
        require(result.returncode != 0 and recovery["join_failed"](recovery["state"](ids[role])),
                f"failed to reproduce Docker namespace race for {role}")
    docker("start", ids["api"])
    require(recover(project, ROOT) == ["sub", "frontend"], "wrong recovery order")
    require(recover(project, ROOT) == [], "recovery repeated a start")
    for role, cid in ids.items():
        require(compose("ps", "-q", role) == cid, "recovery replaced a container")
    compose("stop", "frontend")
    require(recover(project, ROOT) == [] and recovery["state"](ids["frontend"])["status"] == "exited",
            "recovery overrode an operator stop")
    docker("start", ids["frontend"])
    recovery["wait_healthy"](ids["frontend"], "frontend", time.monotonic() + 60)
    print("PASS Docker startup recovery, idempotence and manual stop", flush=True)


def collect_installation_metrics(compose, project, pinned_ids, phase, image_snapshot=None):
    # These are logical metrics only; shared image layers may repeat, and Caddy is not raised by this scenario.
    def inspect_container(container_id, template, message):
        result = subprocess.run(
            ["docker", "inspect", "-f", template, container_id],
            capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=30,
        )
        require(result.returncode == 0 and result.stdout.strip(), message)
        return result.stdout.strip()

    def inspect_image(image_id, message):
        template = '{"Id":{{json .Id}},"Size":{{.Size}},"RootFS":{"Layers":{{json .RootFS.Layers}}}}'
        result = subprocess.run(
            ["docker", "image", "inspect", "--format", template, image_id],
            capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=30,
        )
        require(result.returncode == 0 and result.stdout.strip(), message)
        try:
            value = json.loads(result.stdout)
        except json.JSONDecodeError:
            raise SystemExit(message) from None
        require(isinstance(value, dict) and set(value) == {"Id", "Size", "RootFS"}, message)
        require(value["Id"] == image_id and isinstance(value["Id"], str)
                and type(value["Size"]) is int and value["Size"] > 0,
                message)
        require(isinstance(value["RootFS"], dict) and set(value["RootFS"]) == {"Layers"}, message)
        layers = value["RootFS"]["Layers"]
        require(isinstance(layers, list) and layers and all(
            isinstance(layer, str) and re.fullmatch(r"sha256:[0-9a-f]{64}", layer) for layer in layers), message)
        return value

    image_ids = {"backend": pinned_ids[0], "frontend": pinned_ids[1], "sub": pinned_ids[2]}
    for service, volume, target in (
        ("postgres", "pgdata", "/var/lib/postgresql/data"),
        ("redis", "redisdata", "/data"),
    ):
        container_id = compose("ps", "-q", service)
        require(container_id and "\n" not in container_id, f"missing {service} container for metrics")
        image_id = inspect_container(container_id, "{{.Image}}", f"could not inspect {service} image")
        require(re.fullmatch(r"sha256:[0-9a-f]{64}", image_id), f"{service} image is not immutable")
        image_ids[service] = image_id
        try:
            mounts = json.loads(inspect_container(container_id, "{{json .Mounts}}",
                                                  f"could not inspect {service} mounts"))
        except json.JSONDecodeError:
            raise SystemExit(f"could not inspect {service} mounts") from None
        require(isinstance(mounts, list) and all(isinstance(mount, dict) for mount in mounts),
                f"invalid {service} mounts")
        destination_mounts = [mount for mount in mounts if mount.get("Destination") == target]
        require(len(destination_mounts) == 1, f"unexpected {service} destination mount")
        mount = destination_mounts[0]
        require(mount.get("Type") == "volume" and mount.get("Name") == f"{project}_{volume}",
                f"unexpected {service} volume mount")

    require(len(set(image_ids.values())) == 5, "panel and infrastructure images are not distinct")
    if image_snapshot is None:
        image_snapshot = {
            role: inspect_image(image_id, f"could not inspect {role} image")
            for role, image_id in image_ids.items()
        }
    else:
        require(set(image_snapshot) == set(image_ids), "image set changed during exercise")
        for role, image_id in image_ids.items():
            require(image_snapshot[role].get("Id") == image_id, "image ID changed during exercise")
    sizes = {role: info["Size"] for role, info in image_snapshot.items()}
    diffids = [layer for info in image_snapshot.values() for layer in info["RootFS"]["Layers"]]

    def du_bytes(service, target):
        value = compose("exec", "-T", service, "du", "-sk", target)
        match = re.fullmatch(r"\s*([0-9]+)\s+(\S+)\s*", value)
        require(match is not None and match.group(2) == target, f"invalid {service} volume size")
        return int(match.group(1)) * 1024

    pgdata_bytes = du_bytes("postgres", "/var/lib/postgresql/data")
    redisdata_bytes = du_bytes("redis", "/data")
    print(
        "SIZE "
        f"phase={phase} "
        f"backend_bytes={sizes['backend']} frontend_bytes={sizes['frontend']} sub_bytes={sizes['sub']} "
        f"postgres_bytes={sizes['postgres']} redis_bytes={sizes['redis']} "
        f"unique_diffids={len(set(diffids))} layer_references={len(diffids)} "
        f"pgdata_bytes={pgdata_bytes} redisdata_bytes={redisdata_bytes}",
        flush=True,
    )
    return image_snapshot


def exercise(compose, root, *, interactive=False):
    def sql(statement):
        return compose("exec", "-T", "postgres", "psql", "-XAtq", "-v", "ON_ERROR_STOP=1",
                       "-U", "postgres", "-d", "iceslab", stdin=statement)

    port = compose("port", "api", "80")
    require(port.startswith("127.0.0.1:"), "unexpected public bind")
    bearer = None

    def call(path, method="GET", payload=None, *, browser=False):
        client = http.client.HTTPConnection("127.0.0.1", int(port.split(":")[1]), timeout=5)
        try:
            headers = {"Authorization": "Bearer " + bearer} if bearer and path.startswith("/api/") else {}
            if browser:
                headers["Accept"] = "text/html"
            if payload is not None:
                headers["Content-Type"] = "application/json"
            client.request(method, path, body=json.dumps(payload) if payload is not None else None, headers=headers)
            response = client.getresponse()
            data = response.read()
            if path.endswith("/raw") and response.status == 200:
                require(response.getheader("Content-Type", "").startswith("text/plain")
                        and response.getheader("Subscription-Userinfo"), "missing raw file metadata")
            if path == "/api/nodes" and bearer:
                expected = "300" if method == "GET" else "100"
                require(response.getheader("X-RateLimit-Limit") == expected, "incorrect operator budget")
            if path.startswith(("/qa/", "/v1/subscriptions/")):
                require("no-store" in response.getheader("Cache-Control", ""), "missing no-store")
            return response.status, data
        finally:
            client.close()

    def verify(link, reason=None):
        for _ in range(45):
            status, body = call(f"/qa/{link}/raw")
            if reason and status == 403 and json.loads(body).get("reason") == reason:
                return
            if not reason and status == 200 and body.startswith(b"vless://"):
                return
            time.sleep(1)
        raise SystemExit(f"subscription state timeout, last HTTP {status}")

    require(call("/health")[0] == 200, "API health failed")
    require(call("/api/users")[0] == 401, "missing operator authentication")
    require(call("/")[0] == 200, "frontend missing")
    require(call("/api/auth/register", "POST", {})[0] == 403, "public registration is open")
    operator = {"username": "qa-admin", "password": secrets.token_hex(24)}
    compose("exec", "-T", "api", "iceslab", "api", "first-admin", operator["username"],
            stdin=operator["password"] + "\n")
    status, data = call("/api/auth/status")
    require(status == 200 and json.loads(data)["registration"]["enabled"] is False, "registration still open")
    status, data = call("/api/auth/login", "POST", operator)
    require(status == 200, f"operator login HTTP {status}")
    bearer = json.loads(data)["token"]
    require(call("/api/nodes")[0] == 200, "cannot read the node list")

    def create(path, payload=None):
        status, data = call(path, "POST", payload)
        require(status in (200, 201), f"fixture {path} HTTP {status}")
        return json.loads(data)

    if interactive:
        # A separate user keeps the HTML probe from warming the raw request.
        fresh = create("/api/users", {"username": "first-raw"})
        started = time.monotonic()
        status, raw = call(f"/qa/{fresh['subscriptionToken']}/raw")
        elapsed = time.monotonic() - started
        # This installation has no hosts yet. A valid raw file must be empty.
        require(status == 200 and raw == b"" and elapsed < 2, f"first raw request: HTTP {status} in {elapsed:.3f}s")
        print(f"PASS: first raw subscription after create in {elapsed:.3f}s", flush=True)
        # The first authenticated list request was made just after login.
        for _ in range(299):
            require(call("/api/nodes")[0] == 200, "operator read budget exhausted early")
        require(call("/api/nodes")[0] == 429, "missing operator read limit")
        status, data = call("/api/users", "POST", {"username": "quota-resume", "trafficLimitGb": 1})
        require(status == 201, "exhausted list budget blocked user creation")
        account = json.loads(data)
        uid = uuid.UUID(account["id"])
        link = account["subscriptionToken"]
        started = time.monotonic()
        status, page = call(f"/qa/{link}", browser=True)
        elapsed = time.monotonic() - started
        require(status == 200 and b"sub-card" in page and elapsed < 2,
                f"first browser request after creation: HTTP {status} in {elapsed:.3f}s")
        print(f"PASS: first subscription page after create in {elapsed:.3f}s", flush=True)
        sql(f"""INSERT INTO user_traffic (user_id,used_traffic_bytes) VALUES ('{uid}',1073741824)
                ON CONFLICT (user_id) DO UPDATE SET used_traffic_bytes=1073741824;
                UPDATE users SET status='limited' WHERE id='{uid}'""")
        # Force the initial confirmed read, leaving a full long poll before
        # the fallback. The normal one-second fixture would mask a lost signal.
        compose("restart", "sub")
        compose("up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "90", "--no-deps", "sub")
        verify(link, "LIMITED")
        started = time.monotonic()
        status, data = call(f"/api/users/{uid}", "PUT", {"trafficLimitGb": 2})
        require(status == 200 and json.loads(data)["status"] == "active", "quota update failed")
        while time.monotonic() - started < 5:
            status, data = call(f"/qa/{link}/raw")
            if status == 200:
                print("PASS: 300 reads, 429, create 201 and quota refresh before fallback", flush=True)
                return
            require(status == 403 and json.loads(data)["reason"] == "LIMITED", "unexpected quota response")
            time.sleep(0.25)
        raise SystemExit("subscription waited for periodic refresh")

    node = create("/api/nodes", {"name": "qa-node", "countryCode": "DE",
                                 "address": "synth:20000", "intendedEngines": ["xray"]})
    node_id = uuid.UUID(node["id"])
    fleet = [{"name": "qa-node", "port": 20000, "payload": node["payload"]}]
    (root / "fleet.json").write_text(json.dumps(fleet), encoding="ascii")
    compose("up", "-d", "--no-build", "--pull", "never", "synth")
    keys = create("/api/profiles/generate-keypair?protocol=xray")
    profile = create("/api/profiles", {
        "name": "qa-xray", "protocol": "xray",
        "config": {"subprotocol": "vless", "security": "reality", "network": "raw",
                   "flow": "xtls-rprx-vision", "realityDest": "origin.invalid:443",
                   "realityServerNames": ["origin.invalid"], "realityShortIds": [secrets.token_hex(4)],
                   "realityPrivateKey": keys["privateKey"], "realityPublicKey": keys["publicKey"]}})
    host = create("/api/hosts", {"profileId": profile["id"], "nodeId": str(node_id),
                                 "port": 443, "remark": "qa-host"})
    squad = create("/api/squads", {"name": "Премиум", "profileIds": [profile["id"]], "hostIds": [host["id"]]})
    require(squad["name"] == "Премиум", "Cyrillic squad name lost")
    path = "/api/squads/" + squad["id"]
    require(call(path, "PUT", {"name": "Ёж-1"})[0] == 200, "Cyrillic rename refused")
    for bad in ("а/б", "Я" * 65):
        require(call(path, "PUT", {"name": bad})[0] == 400, "invalid squad rename accepted")
    status, data = call(path)
    require(status == 200 and json.loads(data)["name"] == "Ёж-1", "squad rename not persisted")

    def wait_for(statement, message):
        for _ in range(60):
            if sql(statement) == "t":
                return
            time.sleep(1)
        raise SystemExit(message)

    wait_for(f"SELECT status='online' AND desired_revision=applied_revision AND applied_revision>0 "
             f"FROM nodes WHERE id='{node_id}'", "no initial node apply")
    account = create("/api/users", {"username": "compose-probe", "groupIds": [squad["id"]]})
    uid = uuid.UUID(account["id"])
    token = account["subscriptionToken"]
    require(token, "user has no subscription token")
    # Do not wait for the node ACK or retry before the first real config fetch.
    started = time.monotonic()
    status, body = call(f"/qa/{token}/raw")
    elapsed = time.monotonic() - started
    require(status == 200 and body.startswith(b"vless://") and elapsed < 2,
            f"first VLESS config after create: HTTP {status} in {elapsed:.3f}s")
    print(f"PASS: first VLESS config after create in {elapsed:.3f}s", flush=True)
    receipt = f"""SELECT EXISTS(SELECT FROM panel.river_job WHERE kind='membership_node'
        AND args->>'userId'='{uid}' AND args->>'nodeId'='{node_id}' AND state='completed'
        AND metadata->'output'->>'state'='acknowledged' AND metadata->'output'->>'action'='{{}}')"""
    wait_for(receipt.format("add"), "no membership add ACK")
    verify(token)
    other = create("/api/users", {"username": "compose-disable", "groupIds": [squad["id"]]})
    other_id = uuid.UUID(other["id"])
    other_token = other["subscriptionToken"]
    other_receipt = receipt.replace(str(uid), str(other_id))
    wait_for(other_receipt.format("add"), "no second membership add ACK")
    verify(other_token)
    status, _ = call(f"/api/users/{other_id}", "PUT", {"status": "disabled"})
    require(status == 200, f"operator disable HTTP {status}")
    verify(other_token, "DISABLED")
    wait_for(other_receipt.format("remove"), "no membership remove ACK")
    verify(token)
    # The synthetic core reports cumulative counters, incrementing exactly 1 GiB per poll.
    # The first cumulative sample establishes a baseline. Only a subsequent delta reaches the limit.
    limited = create("/api/users", {"username": "compose-metered", "groupIds": [squad["id"]], "trafficLimitGb": 1})
    limited_id = uuid.UUID(limited["id"])
    metered_receipt = receipt.replace(str(uid), str(limited_id))
    wait_for(metered_receipt.format("add"), "no metered membership add ACK")
    verify(limited["subscriptionToken"])
    totals = f"""SELECT s.cum_in+s.cum_out,coalesce(t.used_traffic_bytes,0),
        coalesce(t.lifetime_traffic_bytes,0),
        coalesce((SELECT sum(bytes_in+bytes_out) FROM node_user_usage_history
                  WHERE node_id=s.node_id AND user_id=s.user_id),0),s.cum_in,s.cum_out
        FROM node_user_traffic_snapshot s LEFT JOIN user_traffic t ON t.user_id=s.user_id
        WHERE s.user_id='{limited_id}' AND s.node_id='{node_id}'"""
    for n in (1, 2):
        for _ in range(50):
            values = sql(totals)
            if values:
                require(len(values.splitlines()) == 1, "expected exactly one metered adapter")
                observed = list(map(int, values.split("|")))
                if observed[0] >= n << 30:
                    inbound = (1 << 30) // 10
                    expected = [n << 30] + [(n - 1) << 30] * 3 + [n * inbound, n * ((1 << 30) - inbound)]
                    require(observed == expected,
                            f"incorrect cumulative poll {n}: {observed}")
                    print(f"poll {n}: snapshot={observed[0]}, used=lifetime=history={observed[1]}", flush=True)
                    break
            time.sleep(1)
        else:
            raise SystemExit(f"missing cumulative poll {n}")
    wait_for(f"SELECT status='limited' FROM users WHERE id='{limited_id}'", "no scheduler limit transition")
    wait_for(metered_receipt.format("remove"), "no limited membership remove ACK")
    verify(limited["subscriptionToken"], "LIMITED")
    verify(token)
    verify(other_token, "DISABLED")
    require(call(f"/v1/subscriptions/{token}")[0] == 200, "subscription page failed")
    require(call(f"/api/users/{uid}/revoke", "POST")[0] == 200, "operator revoke failed")
    verify(token, "REVOKED")
    for _ in range(20):
        if sql(f"SELECT EXISTS(SELECT FROM subscription_request_history WHERE user_id='{uid}' AND format='raw')") == "t":
            break
        time.sleep(0.5)
    else:
        raise SystemExit("journal did not persist the public fetch")
    compose("restart", "sub")
    compose("up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "90", "--no-deps", "sub")
    status, body = call(f"/qa/{token}/raw")
    require(status == 403 and json.loads(body).get("reason") == "REVOKED", "sub restart lost refusal")
    verify(other_token, "DISABLED")
    verify(limited["subscriptionToken"], "LIMITED")
    for _ in range(10):
        events = agent_events(compose)
        actions = [e["e"] for e in events if e["u"] == str(other_id)]
        limited_actions = [e["e"] for e in events if e["u"] == str(limited_id)]
        if all("add" in seq and seq[-1] == "remove" for seq in (actions, limited_actions)):
            break
        time.sleep(1)
    else:
        raise SystemExit("agent did not record add followed by remove")
    control = [e["e"] for e in events if e["u"] == str(uid)]
    require(control and control[-1] == "add", "link revoke removed the control user from the agent")
    exercise_recovery(compose)
    # Docker may have selected a new ephemeral host port on API restart.
    port = compose("port", "api", "80")
    require(port.startswith("127.0.0.1:"), "recovery changed the bind address")
    require(call("/health")[0] == 200 and call("/api/auth/me")[0] == 200, "recovered panel unavailable")
    verify(token, "REVOKED")
    verify(other_token, "DISABLED")
    verify(limited["subscriptionToken"], "LIMITED")
    # Increase the quota without resetting usage or forcing status. The node
    # must acknowledge a new add, not just the one before the limit was hit.
    started = time.monotonic()
    status, data = call(f"/api/users/{limited_id}", "PUT", {"trafficLimitGb": 32})
    require(status == 200 and json.loads(data)["status"] == "active", "quota increase did not restore access")
    for _ in range(20):
        status, data = call(f"/qa/{limited['subscriptionToken']}/raw")
        if status == 200 and data.startswith(b"vless://"):
            break
        time.sleep(0.25)
    else:
        raise SystemExit("subscription unavailable after quota increase")
    print(f"subscription resumed after {time.monotonic() - started:.2f}s", flush=True)
    wait_for(f"""SELECT max(id) FILTER (WHERE metadata->'output'->>'action'='add') >
                        max(id) FILTER (WHERE metadata->'output'->>'action'='remove')
                  FROM panel.river_job WHERE kind='membership_node' AND state='completed'
                  AND metadata->'output'->>'state'='acknowledged'
                  AND args->>'userId'='{limited_id}' AND args->>'nodeId'='{node_id}'""",
             "no new agent ACK after quota increase")
    # The agent flushes its event file once per second, independently of the ACK.
    for _ in range(10):
        actions = [e["e"] for e in agent_events(compose) if e["u"] == str(limited_id)]
        if actions[:len(limited_actions)] == limited_actions and actions[-1:] == ["add"]:
            break
        time.sleep(1)
    else:
        raise SystemExit("agent did not readmit the user")
    require(sql(f"SELECT used_traffic_bytes >= 1073741824 FROM user_traffic WHERE user_id='{limited_id}'") == "t",
            "quota increase reset the traffic counter")
    verify(token, "REVOKED")
    verify(other_token, "DISABLED")
    logs = compose("logs", "--no-color", "frontend")
    require(all(value not in logs for value in (token, other_token, limited["subscriptionToken"], bearer, operator["password"])),
            "frontend logged sensitive fixture data")
    print("PASS: Go Compose bootstrap, mTLS agent, disable, metering, limits, journal, link revoke and sub restart")


def verify_pinned_images(compose, ids):
    expected = {
        "migrate": ids[0], "api": ids[0], "memberships": ids[0], "geo": ids[0],
        "scheduler": ids[0], "notifications": ids[0], "sub": ids[2], "frontend": ids[1],
    }
    for service, expected_id in expected.items():
        container_id = compose("ps", "--all", "-q", service)
        require(container_id and "\n" not in container_id,
                f"missing disposable {service} container")
        inspected = subprocess.run(
            ["docker", "inspect", "-f", "{{.Image}}", container_id],
            capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=30,
        )
        require(inspected.returncode == 0 and inspected.stdout.strip() == expected_id,
                f"{service} is not pinned to its verified CI image ID")


def main(root, *, scenario=exercise, overlay=None, snapshot_seconds=1):
    check_agent_events()
    require(os.environ.get("GO_SUB_IMAGE"), "GO_SUB_IMAGE is required")
    require(os.environ.get("GO_SYNTH_IMAGE"), "GO_SYNTH_IMAGE is required")
    ci_panel_ids = os.environ.get("GO_CI_PANEL_IDS")
    if ci_panel_ids is not None:
        ids = ci_panel_ids.split(" ")
        require(len(ids) == 3 and all(re.fullmatch(r"sha256:[0-9a-f]{64}", value) for value in ids),
                "GO_CI_PANEL_IDS must contain exactly three sha256 image IDs separated by single spaces")
        require(len(set(ids)) == 3, "GO_CI_PANEL_IDS must contain distinct image IDs")
        image_patterns = {
            "GO_PANEL_IMAGE": r"ghcr\.io/icecompany-tech/iceslab-backend@sha256:[0-9a-f]{64}",
            "GO_WEB_IMAGE": r"ghcr\.io/icecompany-tech/iceslab-frontend@sha256:[0-9a-f]{64}",
            "GO_SUB_IMAGE": r"ghcr\.io/icecompany-tech/iceslab-sub@sha256:[0-9a-f]{64}",
        }
        for key, pattern in image_patterns.items():
            require(re.fullmatch(pattern, os.environ.get(key, "")),
                    f"{key} must be a full GHCR digest in GO_CI_PANEL_IDS mode")
    certificates(root)
    project = "iceslab-qa-" + secrets.token_hex(6)
    # The ingress network publishes only nginx. Workers cannot contact external services.
    override = root / "offline.yml"
    override.write_text("""networks:
  default: {internal: true}
  ingress: {}
services:
  sub:
    image: ${GO_SUB_IMAGE:?required}
  synth:
    profiles: [fleet]
    image: ${GO_SYNTH_IMAGE:?required}
    command: ["-nodes=/fixture/fleet.json", "-events=/tmp/events.ndjson", "-online=1", "-bytes-per-poll=1073741824"]
    volumes:
      - type: bind
        source: ${GO_TLS_DIR}/fleet.json
        target: /fixture/fleet.json
        read_only: true
        bind: {create_host_path: false}
  api:
    networks: [default, ingress]
    environment:
      API_TS_BACKEND: "invalid"
      ICESLAB_STAND_API_SNAPSHOT_EVERY_SEC: "${QA_SNAPSHOT_SECONDS}"
""", encoding="ascii")
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GO_", "COMPOSE_"))}
    env.update(QA_SNAPSHOT_SECONDS=str(snapshot_seconds), GO_TLS_DIR=str(root), GO_PG_PASSWORD=secrets.token_hex(24), GO_HTTP_PORT="0",
               GO_JWT_SECRET=secrets.token_hex(32), GO_SUB_PREFIX="/qa", GO_PANEL_PUBLIC_IP="127.0.0.1",
               GO_PUBLIC_URL="https://panel.invalid", GO_PANEL_IMAGE=os.environ["GO_PANEL_IMAGE"],
               GO_WEB_IMAGE=os.environ["GO_WEB_IMAGE"], GO_SUB_IMAGE=os.environ["GO_SUB_IMAGE"],
               GO_SYNTH_IMAGE=os.environ["GO_SYNTH_IMAGE"])

    extra = []
    if overlay:
        extra = ["-f", str(overlay)]
        env.update(B2_WORK_DIR=str(root / ".work"), GO_SUB_PREFIX="/sub",
                   B2_REACH="3", B2_ONLINE_SHARE="1")

    compose_files = ["-f", "docker-compose.go.yml"]
    if ci_panel_ids is not None:
        compose_files += ["-f", "docker-compose.go-ghcr.yml"]
    compose_files += ["-f", str(override)]
    prefix = ["docker", "compose", "--env-file", os.devnull, "-p", project,
              *compose_files, *extra]

    def compose(*args, stdin=None, timeout=180, raw=False):
        cmd = [*prefix, *args]
        result = subprocess.run(cmd, cwd=ROOT, env=env, capture_output=True, input=stdin,
                                text=True, encoding="utf-8", errors="replace", timeout=timeout)
        if result.returncode:
            # Keep logs, DSNs and fixture tokens out of CI.
            raise SystemExit(f"compose {args[0]} failed with status {result.returncode}")
        return result.stdout if raw else result.stdout.strip()

    try:
        # Exercise the installer's readiness checks, including stale timestamps
        # and a container left over from the previous deployment.
        subprocess.run(["bash", "-euc", """
            project_cmd=("$@")
            dc() { "${project_cmd[@]}" "$@"; }
            source scripts/ops/go-workers.sh
            dc up -d --no-build --pull never --wait --wait-timeout 120 postgres redis
            mark_worker_launch
            dc up -d --no-build --pull never --wait --wait-timeout 120
            workers_ready
            river_marker=4102444800
            if river_queues_ready; then exit 1; fi
            old_worker_ids[geo]=$(dc ps -q geo)
            if worker_processes_ready; then exit 1; fi
        """, "worker-check", *prefix], cwd=ROOT, env=env, check=True,
                       stdout=subprocess.DEVNULL, timeout=360)
        running = set(compose("ps", "--services", "--status", "running").splitlines())
        require(running == {"postgres", "redis", "api", "sub", "frontend", "memberships", "geo",
                            "scheduler", "notifications"}, "unexpected set of running Go services")
        if ci_panel_ids is not None:
            verify_pinned_images(compose, ids)
        collect_metrics = ci_panel_ids is not None and overlay is None and scenario is exercise
        image_snapshot = None
        if collect_metrics:
            image_snapshot = collect_installation_metrics(compose, project, ids, "ready")
        scenario(compose, root)
        if collect_metrics:
            verify_pinned_images(compose, ids)
            running_after = set(compose("ps", "--services", "--status", "running").splitlines())
            require({"postgres", "redis"}.issubset(running_after),
                    "postgres or redis stopped after exercise")
            collect_installation_metrics(compose, project, ids, "after", image_snapshot)
    finally:
        compose("--profile", "fleet", "down", "--volumes", "--remove-orphans",
                timeout=900 if overlay else 180)
        if overlay:
            # A large history can take longer to remove than an ordinary service.
            # Inspect only this randomly named project's resources.
            for resource in ("container", "volume", "network"):
                command = ["docker", resource, "ls", "-q"]
                if resource == "container":
                    command.append("-a")
                command.extend(["--filter", f"label=com.docker.compose.project={project}"])
                result = subprocess.run(command, env=env, capture_output=True, timeout=30)
                require(result.returncode == 0 and not result.stdout.strip(),
                        f"could not verify disposable project {resource} cleanup")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temp:
        main(Path(temp), scenario=lambda compose, root: exercise(compose, root, interactive=True), snapshot_seconds=60)
    with tempfile.TemporaryDirectory() as temp:
        main(Path(temp))
