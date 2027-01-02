"""Integration test for the panel nginx templates. Requires Linux, nginx, envsubst and OpenSSL."""
import argparse
import contextlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import re
import shutil
import socket
from socketserver import UDPServer, BaseRequestHandler
import ssl
import struct
import subprocess
import tempfile
import threading
import time
from urllib.error import HTTPError
from urllib.request import build_opener, ProxyHandler, Request


ROOT = Path(__file__).resolve().parents[2]
SNIPPETS = ROOT / "scripts/nginx"
TOKEN = "synthetic-subscription-for-edge-test"
CLIENT = build_opener(ProxyHandler({}))


@contextlib.contextmanager
def serving(server):
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server.server_address[1]
    finally:
        server.shutdown()
        thread.join()
        server.server_close()


class LoopbackDNS(BaseRequestHandler):
    def handle(self):
        data, sock = self.request
        end = data.index(b"\x00", 12) + 5
        question = data[12:end]
        answer = b"\xc0\x0c" + struct.pack("!HHIH", 1, 1, 1, 4) + socket.inet_aton("127.0.0.1")
        sock.sendto(data[:2] + struct.pack("!HHHHH", 0x8180, 1, 1, 0, 0) + question + answer, self.client_address)


class Origin(BaseHTTPRequestHandler):
    def do_GET(self):
        self.server.calls.append((self.path, self.headers))
        status = self.server.status
        body = self.server.label.encode()
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Content-Type", "text/plain")
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass


def make_origin(label):
    server = ThreadingHTTPServer(("127.0.0.1", 0), Origin)
    server.label = label
    server.calls = []
    server.status = 200
    return server


def public_get(port, path, expected_headers=None, **headers):
    request = Request(f"http://127.0.0.1:{port}" + path, headers=headers)
    try:
        response = CLIENT.open(request, timeout=3)
    except HTTPError as exc:
        response = exc
    with response:
        for name, value in (expected_headers or {}).items():
            assert response.headers.get_all(name) == [value], name
        return response.status, response.read()


def available_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def render(work, app, prefix, host, dns, public_port, backend_port):
    env = os.environ | {"SUBSCRIPTION_PATH_PREFIX": prefix, "SUBSCRIPTION_GO_HOST": host}
    template = (ROOT / "apps" / app / "nginx.conf.template").read_text()
    filter_line = next(line for line in (ROOT / "apps" / app / "Dockerfile").read_text().splitlines()
                       if "NGINX_ENVSUBST_FILTER=" in line)
    pattern = filter_line.split("NGINX_ENVSUBST_FILTER=")[1].strip('"')
    # Exercise the actual startup scripts and the Dockerfile's envsubst allowlist.
    subprocess.run(["sh", ROOT / "apps" / app / "docker-entrypoint.d/15-subscription-prefix.sh"],
                   env=env, capture_output=True, check=True)
    command = 'set -e; . "$1"; env -0'
    values = subprocess.run(["sh", "-c", command, "sh", SNIPPETS / "17-subscription-upstream.envsh"],
                            env=env, capture_output=True, check=True).stdout
    allowed = {}
    for entry in values.rstrip(b"\x00").split(b"\x00"):
        key, val = entry.split(b"=", 1)
        if re.fullmatch(pattern, key.decode()):
            allowed[key.decode()] = val.decode()
    text = subprocess.run(["envsubst", " ".join("$" + v for v in allowed)], input=template,
                          text=True, capture_output=True, check=True, env=os.environ | allowed).stdout
    text = text.replace("127.0.0.11 valid=10s", f"127.0.0.1:{dns} valid=1s")
    text = text.replace("listen 80 default_server;", f"listen 127.0.0.1:{public_port} default_server;")
    text = text.replace("listen [::]:80 default_server;", "")
    text = text.replace("backend:3000", f"127.0.0.1:{backend_port}")
    for old, new in [("/etc/nginx/iceslab", work / "includes"), ("/usr/share/nginx/html", work / "www"),
                     ("/var/log/nginx/", str(work) + "/")]:
        text = text.replace(old, str(new))
    temp = "\n".join(f"{kind}_temp_path {work}/{kind};" for kind in
                     ["client_body", "proxy", "fastcgi", "uwsgi", "scgi"])
    return f"worker_processes 1; pid {work}/nginx.pid; error_log {work}/main.log notice;\nevents {{}}\nhttp {{\n{temp}\n{text}\n}}\n"


def invoke(args, **kwargs):
    return subprocess.run(args, check=True, capture_output=True, **kwargs)


def run(nginx):
    results = []
    with tempfile.TemporaryDirectory(prefix="iceslab-sub-switch-") as directory, contextlib.ExitStack() as stack:
        work = Path(directory)
        (work / "www").mkdir()
        (work / "www/index.html").write_text("legacy-spa")
        (work / "includes").mkdir()
        for path in SNIPPETS.glob("*.inc"):
            content = path.read_text().replace("/etc/nginx/iceslab", str(work / "includes"))
            content = content.replace("/etc/ssl/certs/ca-certificates.crt", str(work / "ca.pem"))
            content = content.replace("/var/log/nginx/", str(work) + "/")
            (work / "includes" / path.name).write_text(content)

        invoke(["openssl", "req", "-x509", "-nodes", "-newkey", "rsa:2048", "-days", "2", "-subj", "/CN=edge-test-ca",
                "-keyout", work / "ca.key", "-out", work / "ca.pem"])
        invoke(["openssl", "req", "-new", "-nodes", "-newkey", "rsa:2048", "-subj", "/CN=sub-origin.test",
                "-keyout", work / "tls.key", "-out", work / "tls.csr"])
        (work / "tls.ext").write_text("subjectAltName=DNS:sub-origin.test\nextendedKeyUsage=serverAuth\n")
        invoke(["openssl", "x509", "-req", "-days", "2", "-in", work / "tls.csr", "-CA", work / "ca.pem",
                "-CAkey", work / "ca.key", "-CAcreateserial", "-extfile", work / "tls.ext", "-out", work / "tls.pem"])
        fastify, go = make_origin("fastify-marker"), make_origin("go-marker")
        tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        tls.load_cert_chain(work / "tls.pem", work / "tls.key")
        go.socket = tls.wrap_socket(go.socket, server_side=True)
        fastify_port = stack.enter_context(serving(fastify))
        go_port = stack.enter_context(serving(go))
        dns = stack.enter_context(serving(UDPServer(("127.0.0.1", 0), LoopbackDNS)))
        public_port = available_port()
        cfg = work / "nginx.conf"
        base = [nginx, "-e", str(work / "main.log"), "-p", str(work), "-c", str(cfg)]
        process = None

        def switch(app, prefix, host):
            nonlocal process
            cfg.write_text(render(work, app, prefix, host, dns, public_port, fastify_port))
            invoke([*base, "-t"])
            old_workers = set()
            if process is None:
                process = subprocess.Popen([*base, "-g", "daemon off;"], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                stack.callback(process.wait, 10)
                stack.callback(process.terminate)
            else:
                children = Path(f"/proc/{process.pid}/task/{process.pid}/children")
                old_workers = set(children.read_text().split())
                invoke([*base, "-s", "reload"])
            path = prefix + "/" + TOKEN + "?format=raw"
            expected = (502, None) if host.startswith("other.") else (200, b"go-marker" if host else b"fastify-marker")
            for _ in range(100):
                if any(Path(f"/proc/{pid}").exists() for pid in old_workers):
                    time.sleep(.03)
                    continue
                try:
                    status, body = public_get(public_port, path)
                    if status == expected[0] and (expected[1] is None or body == expected[1]):
                        return
                except OSError:
                    pass
                time.sleep(.03)
            raise AssertionError("nginx did not activate the selected origin")

        api_path = "/v1/subscriptions/" + TOKEN
        # The current image is panel-web. The legacy panel-frontend remains in
        # git for rollback/archive checks, but is not part of this regression.
        for app in ("panel-web",):
            for prefix in ("/sub", "/v1", "/wordpress-links"):
                file = prefix + "/" + TOKEN + "?format=raw"
                headers = {"Cookie": "operator-session=synthetic", "Authorization": "Bearer synthetic",
                           "Referer": "https://panel.test" + api_path, "X-Hwid": "known-device"}
                switch(app, prefix, "")
                old_page = public_get(public_port, api_path)
                assert old_page == (200, b"fastify-marker" if prefix == "/v1" else b"legacy-spa"), old_page[0]
                switch(app, prefix, f"sub-origin.test:{go_port}")
                for path in (file, api_path):
                    assert public_get(public_port, path, **headers) == (200, b"go-marker")
                    forwarded_path, forwarded = go.calls[-1]
                    assert forwarded_path == path and forwarded.get("X-Hwid") == "known-device"
                    assert forwarded.get("Host") == f"sub-origin.test:{go_port}"
                    assert all(not forwarded.get(h) for h in ("Cookie", "Authorization", "Referer"))
                assert public_get(public_port, "/api/regions", Referer=headers["Referer"]) == (200, b"fastify-marker")
                count = len(fastify.calls)
                go.status = 503
                for path in (file, api_path):
                    assert public_get(public_port, path) == (503, b"go-marker")
                go.status = 200
                switch(app, prefix, f"other.test:{go_port}")
                privacy = {"Referrer-Policy": "no-referrer", "Cache-Control": "private, no-store"}
                assert public_get(public_port, api_path, expected_headers=privacy)[0] == 502
                assert public_get(public_port, file)[0] == 502
                assert len(fastify.calls) == count
                switch(app, prefix, "")
                restored = public_get(public_port, file)
                assert restored == (200, b"fastify-marker"), (app, prefix, restored)
                assert public_get(public_port, api_path) == old_page
                results.append({"image": app, "prefix": prefix, "routingAndRollback": True,
                                "upstream503": True, "wrongCertificateName502": True})
        public_get(public_port, "/api/regions", Referer="https://panel.test/help/install")
        public_get(public_port, "/api/regions", Referer="https://panel.test/assets/banner%20dark.svg")
        # Simulate ordinary backend maintenance with the last page as Referer.
        fastify.shutdown()
        fastify.server_close()
        assert public_get(public_port, "/api/regions", Referer="https://panel.test" + api_path)[0] == 502
        # Wait for the workers to finish writing the last access record.
        invoke([*base, "-s", "quit"])
        process.wait(10)
        access = (work / "access.log").read_text()
        assert "https://panel.test/help/install" in access
        assert "banner%20dark.svg" not in access
        assert "/sub/<token>?format=raw" in access
        assert "/v1/subscriptions/<token>" in access
        diagnostics = (work / "error.log").read_text()
        assert f"status=502 upstream=127.0.0.1:{fastify_port} upstream_status=502" in diagnostics
        for log in ("main.log", "access.log", "error.log"):
            data = (work / log).read_bytes()
            assert TOKEN.encode() not in data, f"subscription token in {log}"
        return results


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--nginx", default=shutil.which("nginx"))
    parser.add_argument("--output", type=Path)
    args = parser.parse_args()
    if not args.nginx:
        parser.error("nginx is required")
    result = json.dumps(run(args.nginx), indent=2) + "\n"
    if args.output:
        args.output.write_text(result)
    print(result, end="")
