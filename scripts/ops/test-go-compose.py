"""Run a disposable Go Compose project with local images and synthetic data."""

import hashlib
import http.client
import json
import os
from pathlib import Path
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


def exercise(compose):
    def sql(statement):
        return compose("exec", "-T", "postgres", "psql", "-XAtq", "-v", "ON_ERROR_STOP=1",
                       "-U", "postgres", "-d", "iceslab", stdin=statement)

    port = compose("port", "api", "80")
    require(port.startswith("127.0.0.1:"), "unexpected public bind")
    uid = uuid.uuid4()
    token = secrets.token_hex(16)
    bearer = "icp_" + secrets.token_hex(24)
    digest = hashlib.sha256(bearer.encode()).hexdigest()

    def call(path, method="GET"):
        client = http.client.HTTPConnection("127.0.0.1", int(port.split(":")[1]), timeout=5)
        try:
            headers = {"Authorization": "Bearer " + bearer} if method == "POST" else {}
            client.request(method, path, headers=headers)
            response = client.getresponse()
            data = response.read()
            if path.startswith(("/qa/", "/v1/subscriptions/")):
                require("no-store" in response.getheader("Cache-Control", ""), "missing no-store")
            return response.status, data
        finally:
            client.close()

    def verify(revoked):
        for _ in range(45):
            status, body = call(f"/qa/{token}/raw")
            if revoked and status == 403 and json.loads(body).get("reason") == "REVOKED":
                return
            if not revoked and status == 200:
                return
            time.sleep(1)
        raise SystemExit(f"subscription state timeout, last HTTP {status}")

    require(call("/health")[0] == 200, "API health failed")
    require(call("/api/users")[0] == 401, "missing operator authentication")
    require(call("/")[0] == 200, "frontend missing")
    sql(f"""INSERT INTO users(id,short_id,username,subscription_token,hysteria_password,
        amneziawg_private_key,amneziawg_public_key,naive_password,xray_uuid,updated_at)
        VALUES ('{uid}','qa123456','compose-probe','{token}','test','test','test','test',gen_random_uuid(),now());
        INSERT INTO api_tokens(id,name,token_hash,scopes)
        VALUES(gen_random_uuid(),'compose-probe','{digest}','["users:write","users:read"]');""")
    verify(False)
    require(call(f"/v1/subscriptions/{token}")[0] == 200, "subscription page failed")
    require(call(f"/api/users/{uid}/revoke", "POST")[0] == 200, "operator revoke failed")
    verify(True)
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
    require(token not in compose("logs", "--no-color", "frontend"), "frontend logged subscription token")
    print("PASS: Go Compose API, frontend, custom prefix, page, journal, revoke and sub restart")


def main(root):
    certificates(root)
    project = "iceslab-qa-" + secrets.token_hex(6)
    # The ingress network publishes only nginx. Workers cannot contact external services.
    override = root / "offline.yml"
    override.write_text("""networks:
  default: {internal: true}
  ingress: {}
services:
  api:
    networks: [default, ingress]
    environment:
      ICESLAB_STAND_API_SNAPSHOT_EVERY_SEC: "1"
""", encoding="ascii")
    env = {k: v for k, v in os.environ.items() if not k.startswith(("GO_", "COMPOSE_"))}
    env.update(GO_TLS_DIR=str(root), GO_PG_PASSWORD=secrets.token_hex(24), GO_HTTP_PORT="0",
               GO_JWT_SECRET=secrets.token_hex(32), GO_SUB_PREFIX="/qa", GO_PANEL_PUBLIC_IP="127.0.0.1",
               GO_PUBLIC_URL="https://panel.invalid", GO_PANEL_IMAGE=os.environ["GO_PANEL_IMAGE"],
               GO_WEB_IMAGE=os.environ["GO_WEB_IMAGE"])

    def compose(*args, stdin=None):
        cmd = ["docker", "compose", "--env-file", os.devnull, "-p", project,
               "-f", "docker-compose.go.yml", "-f", str(override), *args]
        result = subprocess.run(cmd, cwd=ROOT, env=env, capture_output=True, input=stdin,
                                text=True, encoding="utf-8", errors="replace", timeout=180)
        if result.returncode:
            # Keep logs, DSNs and fixture tokens out of CI.
            raise SystemExit(f"compose {args[0]} failed with status {result.returncode}")
        return result.stdout.strip()

    try:
        compose("up", "-d", "--no-build", "--pull", "never", "--wait", "--wait-timeout", "120")
        running = set(compose("ps", "--services", "--status", "running").splitlines())
        require(running == {"postgres", "redis", "api", "sub", "frontend", "memberships", "geo",
                            "scheduler", "notifications"}, "unexpected set of running Go services")
        exercise(compose)
    finally:
        compose("down", "--volumes", "--remove-orphans")


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as temp:
        main(Path(temp))
