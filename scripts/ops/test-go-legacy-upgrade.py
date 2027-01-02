"""Rehearse Fastify 0.3.1 -> Go -> Fastify with disposable copies of both stores."""

import json
import os
from pathlib import Path
import runpy
import secrets
import subprocess
import tempfile
import time
import uuid
from urllib.parse import parse_qs, urlsplit

ROOT = Path(__file__).resolve().parents[2]
certificates = runpy.run_path(str(ROOT / "scripts/ops/test-go-compose.py"))["certificates"]

# No host ports. The probe shares only the selected process's loopback.
OVERLAY = """
networks:
  default: {internal: true}
services:
  sub:
    image: ${GO_SUB_IMAGE:?required}
  api:
    ports: !reset []
    environment:
      ICESLAB_STAND_API_SNAPSHOT_EVERY_SEC: "1"
      ICESLAB_STAND_GITHUB_REPO: "%"
  legacy:
    image: ${LEGACY_IMAGE:?required}
    environment:
      DATABASE_URL: postgres://postgres:${GO_PG_PASSWORD}@postgres:5432/iceslab?sslmode=disable
      REDIS_URL: redis://redis:6379/0
      JWT_SECRET: ${GO_JWT_SECRET}
      NODE_ENV: production
      TRUST_PROXY_HOPS: "1"
      PUBLIC_URL: https://panel.invalid
      PANEL_PUBLIC_IP: 127.0.0.1
    healthcheck:
      test: ["CMD", "node", "-e", "fetch('http://127.0.0.1:3000/health').then(r=>process.exit(r.ok?0:1))"]
      interval: 2s
      retries: 35
"""

# Fastify hides nodes after 90s without agent contact. Keep the test node
# reachable on each private network, without generating extra traffic.
FLEET = """
  synth:
    image: ${GO_SYNTH_IMAGE:?required}
    command: ["-nodes=/fixture/fleet.json", "-events=/tmp/events.ndjson", "-online=0"]
    networks:
      default:
        aliases: [qa-node.invalid]
    volumes:
      - type: bind
        source: ${GO_TLS_DIR}/fleet.json
        target: /fixture/fleet.json
        read_only: true
        bind: {create_host_path: false}
"""

REQUEST = """
const {port, path, method, token, body} = JSON.parse(require('fs').readFileSync(0));
const headers = {};
if (token) headers.authorization = 'Bearer ' + token;
if (body) headers['content-type'] = 'application/json';
fetch('http://127.0.0.1:' + port + path, {
  method, headers, body: body ? JSON.stringify(body) : undefined,
  redirect: 'manual', signal: AbortSignal.timeout(8000)
}).then(async r => console.log(JSON.stringify([r.status, await r.text()])))
  .catch(() => process.exit(1));
"""


def check(ok, message):
    if not ok:
        raise SystemExit(message)


class Project:
    def __init__(self, env, name):
        self.env = env
        self.prefix = ["compose", "--env-file", os.devnull, "-p", name, "-f", "docker-compose.go.yml",
                       "-f", str(Path(env["GO_TLS_DIR"]) / "offline.yml")]

    def docker(self, *args, data=b""):
        # Never forward logs or command arguments containing credentials.
        try:
            r = subprocess.run(["docker", *args], cwd=ROOT, env=self.env, input=data,
                               capture_output=True, timeout=180)
        except subprocess.TimeoutExpired:
            raise SystemExit("Docker timed out") from None
        check(not r.returncode, "Docker failed at " + (args[len(self.prefix)] if args[0] == "compose" else args[0]))
        return r.stdout

    def dc(self, *args, data=b""):
        return self.docker(*self.prefix, *args, data=data)

    def up(self, *services):
        self.dc("up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "100", *services)

    def sql(self, statement):
        return self.dc("exec", "-T", "postgres", "psql", "-XAtq", "-v", "ON_ERROR_STOP=1",
                       "-U", "postgres", "-d", "iceslab", data=statement.encode()).decode().strip()

    def redis(self, *cmd):
        return self.dc("exec", "-T", "redis", "redis-cli", "--raw", *cmd).decode().strip()

    def receipts(self, count):
        rows = self.sql("""SELECT id, migration_name, checksum, finished_at IS NOT NULL, applied_steps_count
                           FROM _prisma_migrations WHERE rolled_back_at IS NULL ORDER BY migration_name""").splitlines()
        check(len(rows) == count and all("|t|" in row for row in rows), f"expected {count} finished migrations")
        return rows

    def start(self, native):
        self.up(*(["api", "sub"] if native else ["legacy"]))
        self.container = self.dc("ps", "-q", "api" if native else "legacy").decode().strip()
        check(self.container, "missing service")
        self.native = native
        self.token = None

    def request(self, path, body=None):
        operator = path.startswith("/api/")
        port = (3181 if operator else 3100) if self.native else 3000
        msg = dict(port=port, path=path, method="POST" if body is not None else "GET",
                   token=self.token if operator else None, body=body)
        raw = self.docker("run", "--rm", "--pull", "never", "-i", "--network", "container:" + self.container,
                          "--entrypoint", "node", self.env["LEGACY_IMAGE"], "-e", REQUEST,
                          data=json.dumps(msg).encode())
        return json.loads(raw)

    def api(self, path, body=None):
        code, text = self.request("/api/" + path, body)
        check(code in (200, 201), f"operator {path.split('/')[0]} returned {code}")
        return json.loads(text)

    def login(self, admin):
        self.token = self.api("auth/login", admin)["token"]
        check(self.token, "login failed")

    def link(self, user, revoked=False):
        deadline = time.monotonic() + 30
        while True:
            code, text = self.request("/sub/" + user["subscriptionToken"] + "/raw")
            if revoked and code == 403:
                check(json.loads(text).get("reason") == "REVOKED", "wrong reason for refusal")
                return
            if not revoked and code == 200:
                entries = text.strip().splitlines()
                check(len(entries) == 1 and entries[0].startswith("vless://"), "unexpected subscription")
                uri = urlsplit(entries[0])
                check(uri.hostname == "qa-node.invalid" and uri.port == 443 and uri.username,
                      "unexpected host or credential")
                options = parse_qs(uri.query)
                check(options.get("security") == ["reality"] and options.get("pbk") and options.get("sid"),
                      "missing security parameters")
                return uri.username, options["pbk"], options["sid"], options.get("flow"), options.get("sni")
            check(self.native and time.monotonic() < deadline and code in (200, 404, 503),
                  f"subscription returned {code}")
            time.sleep(1)

    def close(self):
        self.dc("down", "--volumes", "--remove-orphans", "--timeout", "15")


def bootstrap(old, admin):
    old.up("postgres", "redis")
    version = old.dc("run", "--rm", "--no-deps", "--pull", "never", "-T", "legacy",
                     "node", "-p", "require('./package.json').version")
    check(version.strip() == b"0.3.1", "expected Fastify 0.3.1")
    old.dc("run", "--rm", "--no-deps", "--pull", "never", "-T", "--user", "root", "legacy",
           "pnpm", "exec", "prisma", "migrate", "deploy")
    old.start(False)
    old.api("auth/register", admin)


def seed(old, admin):
    bootstrap(old, admin)
    old.login(admin)
    node = old.api("nodes", {"name": "qa-node", "countryCode": "DE", "address": "qa-node.invalid:20000",
                             "intendedEngines": ["xray"]})
    fleet = Path(old.env["GO_TLS_DIR"]) / "fleet.json"
    fleet.write_text(json.dumps([{"name": "qa-node", "port": 20000, "payload": node["payload"]}]), encoding="ascii")
    fleet.chmod(0o600)
    old.up("synth")
    deadline = time.monotonic() + 75
    while old.sql("SELECT status FROM nodes WHERE name='qa-node'") != "online":
        check(time.monotonic() < deadline, "Fastify could not reach the synthetic agent")
        time.sleep(2)
    keys = old.api("profiles/generate-keypair?protocol=xray", {})
    profile = old.api("profiles", {
        "name": "qa-profile", "protocol": "xray",
        "config": {"subprotocol": "vless", "security": "reality", "network": "raw",
                   "flow": "xtls-rprx-vision", "realityDest": "origin.invalid:443",
                   "realityServerNames": ["origin.invalid"], "realityShortIds": [secrets.token_hex(4)],
                   "realityPrivateKey": keys["privateKey"], "realityPublicKey": keys["publicKey"]}})
    host = old.api("hosts", {"profileId": profile["id"], "nodeId": node["id"], "port": 443, "remark": "qa-host"})
    squad = old.api("squads", {"name": "qa-team", "profileIds": [profile["id"]], "hostIds": [host["id"]]})
    users = []
    for index in (1, 2, 3):
        user = old.api("users", {"username": f"qa-user-{index}", "groupIds": [squad["id"]], "trafficLimitGb": 64})
        old.sql(f"""INSERT INTO user_traffic(user_id, used_traffic_bytes, lifetime_traffic_bytes)
                    VALUES ('{uuid.UUID(user["id"])}', {index*5000000000}, {index*9000000000})
                    ON CONFLICT (user_id) DO UPDATE SET used_traffic_bytes=excluded.used_traffic_bytes,
                    lifetime_traffic_bytes=excluded.lifetime_traffic_bytes""")
        old.sql(f"""INSERT INTO node_user_traffic_snapshot(node_id,user_id,protocol,engine,cum_in,cum_out,updated_at)
                    VALUES ('{uuid.UUID(node["id"])}','{uuid.UUID(user["id"])}','xray','xray',
                            {index*3000000000},{index*2000000000},now())""")
        users.append((user, old.link(user)))
    check(len({identity[0] for _, identity in users}) == len(users), "expected separate client credentials")
    old.api("users/" + users[2][0]["id"] + "/revoke", {})
    return users


def verify(project, users, revoked):
    for index, (user, identity) in enumerate(users, 1):
        uid = uuid.UUID(user["id"])
        dto = project.api("users/" + str(uid))
        check(dto["subscriptionToken"] == user["subscriptionToken"] and dto["username"] == user["username"],
              "operator identity mismatch")
        denied = index == 3 or (revoked and index == 1)
        row = project.sql(f"""SELECT u.status, u.traffic_limit_bytes, t.used_traffic_bytes, t.lifetime_traffic_bytes,
                              u.sub_revoked_at IS NOT NULL FROM users u JOIN user_traffic t ON u.id=t.user_id
                              WHERE u.id='{uid}'""")
        check(row == f"active|{64*2**30}|{index*5000000000}|{index*9000000000}|{'t' if denied else 'f'}",
              "access, limit or metering mismatch")
        snapshot = project.sql(f"""SELECT n.name, s.protocol, s.engine, s.cum_in, s.cum_out
                                   FROM node_user_traffic_snapshot s JOIN nodes n ON s.node_id=n.id
                                   WHERE s.user_id='{uid}'""")
        check(snapshot == f"qa-node|xray|xray|{index*3000000000}|{index*2000000000}", "baseline changed")
        check(project.link(user, denied) == (None if denied else identity), "client configuration changed")


def restore(source, target, marker):
    source.dc("stop", "legacy")
    source.redis("SET", "qa:restore", marker)
    pg = source.dc("exec", "-T", "postgres", "pg_dump", "-U", "postgres", "-Fc", "iceslab")
    rdb = source.dc("exec", "-T", "redis", "sh", "-ec",
                    "redis-cli --rdb /tmp/qa.rdb >/dev/null; redis-check-rdb /tmp/qa.rdb >/dev/null; cat /tmp/qa.rdb")
    check(pg.startswith(b"PGDMP") and rdb.startswith(b"REDIS"), "invalid backup")
    source.dc("stop", "postgres", "redis")
    target.up("postgres")
    target.dc("exec", "-T", "postgres", "pg_restore", "--exit-on-error", "--single-transaction",
              "-U", "postgres", "-d", "iceslab", data=pg)
    # Redis ignores dump.rdb when starting in AOF mode. Import it first and
    # complete the initial AOF rewrite before starting the normal service.
    target.dc("run", "--rm", "--no-deps", "--pull", "never", "-T", "redis", "sh", "-ec", """
        cd /data
        test ! -e appendonlydir && test ! -e dump.rdb || exit 1
        cat >dump.rdb
        redis-server --dir /data --daemonize yes --bind 127.0.0.1 --appendonly no
        for i in $(seq 1 60); do
            if redis-cli EXISTS qa:restore | grep -qx 1; then break; fi
            sleep 1
        done
        redis-cli CONFIG SET appendonly yes | grep -qx OK
        for i in $(seq 1 60); do
            if redis-cli INFO persistence | grep -q 'aof_rewrite_in_progress:0'; then break; fi
            sleep 1
        done
        redis-cli INFO persistence | grep -q 'aof_last_bgrewrite_status:ok'
        redis-cli SHUTDOWN NOSAVE
    """, data=rdb)
    target.up("redis")
    check(target.redis("GET", "qa:restore") == marker, "Redis restore failed")


def exercise(source, target):
    admin = {"username": "qa-admin", "password": secrets.token_hex(24)}
    users = seed(source, admin)
    verify(source, users, False)
    baseline = source.receipts(98)
    print("PASS Fastify 0.3.1 login, host, squad, two active links, one revoked and usage", flush=True)
    marker = secrets.token_hex(16)
    restore(source, target, marker)
    check(target.receipts(98) == baseline, "restored migration history changed")
    print("PASS pg_dump and Redis RDB restored on separate volumes", flush=True)
    target.up("synth")
    target.start(True)
    target.login(admin)
    verify(target, users, False)
    migrated = target.receipts(115)
    check(migrated[:98] == baseline, "Go modified historical Prisma records")
    target.dc("run", "--rm", "--no-deps", "--pull", "never", "-T", "migrate")
    check(target.receipts(115) == migrated, "repeat migration changed receipts")
    victim = users[0][0]
    dto = target.api("users/" + victim["id"] + "/revoke", {})
    check(dto.get("subRevokedAt") and dto["subscriptionToken"] == victim["subscriptionToken"], "bad revoke result")
    verify(target, users, True)
    print("PASS Go login, migration 98 -> 115, replay, revoke and control", flush=True)
    target.dc("stop", "sub", "api")
    target.start(False)
    target.login(admin)
    verify(target, users, True)
    check(target.receipts(115) == migrated and target.redis("GET", "qa:restore") == marker,
          "application rollback changed migration records or Redis")
    target.dc("stop", "legacy")
    print("PASS Fastify rollback on migrated copy retains revocation, active control and metering", flush=True)
    source.up("postgres", "redis")
    source.start(False)
    source.login(admin)
    verify(source, users, False)
    check(source.receipts(98) == baseline, "original data changed")
    print("PASS original volumes stayed at 98 migrations and both pre-cutover links still work", flush=True)


def main(root, scenario=exercise, web=None):
    check(os.environ.get("GO_SUB_IMAGE"), "GO_SUB_IMAGE is required")
    if not web:
        check(os.environ.get("GO_SYNTH_IMAGE"), "GO_SYNTH_IMAGE is required")
    certificates(root)
    overlay = OVERLAY
    if web:
        # The Godog fleet binds to loopback in the API container.
        overlay += """
  scheduler:
    network_mode: service:api
  memberships:
    network_mode: service:api
"""
    else:
        overlay += FLEET
    (root / "offline.yml").write_text(overlay, encoding="ascii")
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GO_", "COMPOSE_", "ICESLAB_"))}
    env.update(GO_TLS_DIR=root.as_posix(), GO_PG_PASSWORD=secrets.token_hex(24),
               GO_JWT_SECRET=secrets.token_hex(32), GO_PUBLIC_URL="https://panel.invalid",
               GO_PANEL_PUBLIC_IP="127.0.0.1", GO_PANEL_IMAGE=os.environ["GO_PANEL_IMAGE"],
               GO_SUB_IMAGE=os.environ["GO_SUB_IMAGE"],
               LEGACY_IMAGE=os.environ["LEGACY_IMAGE"])
    name = "iceslab-cutover-" + secrets.token_hex(6)
    if web:
        env["GO_WEB_IMAGE"] = web
        # Isolated runner supplies one scenario IP, nginx appends its peer.
        env["GO_PROXY_HOPS"] = "2"
    else:
        env["GO_SYNTH_IMAGE"] = os.environ["GO_SYNTH_IMAGE"]
    source, target = Project(env, name + "-old"), Project(env, name + "-new")
    try:
        scenario(source, target)
    finally:
        try:
            target.close()
        finally:
            source.close()


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temp:
        main(Path(temp))
