"""Translate the node adapter's private test CLI to the running AWG UAPI."""
import base64
import json
import os
import select
import socket
import time

from cryptography.hazmat.primitives.asymmetric.x25519 import X25519PrivateKey


class Driver:
    def __init__(self, lab, work, stack, profile):
        self.lab, self.p, self.work = lab, profile, work
        os.environ["ICESLAB_E4_AWG_BRIDGE_DIR"] = str(work)
        self.keys, self.secret, self.writes = {}, None, 0
        self.seen = set()
        self.partial = os.environ.get("ICESLAB_ROTATION_PARTIAL") == "1"
        self.ignored = self.reapplied = self.retired = False
        path = work / (profile.iface + ".sock")
        self.listener = stack.enter_context(socket.socket(socket.AF_UNIX))
        self.listener.bind(str(path))
        stack.callback(path.unlink)
        self.listener.listen(1)

    def apply(self, op, data):
        lab, p = self.lab, self.p
        secret, desired = lab.parse(data, profile=p)
        if op == "up":
            lab.require(not desired and self.secret is None)
            self.secret = secret
            fields = lab.settings(secret, p) + [f"listen_port={p.port}"]
        else:
            lab.require(self.secret == secret and len(desired) in (1, 2))
            fields = []
            for ip, pair in self.keys.items():
                if desired.get(ip) != pair:
                    fields += lab.add_peer(pair) + ["remove=true"]
            for ip, pair in desired.items():
                if self.keys.get(ip) != pair:
                    fields += lab.add_peer(pair) + ["allowed_ip=" + ip + "/32"]
            if self.partial and self.writes == 2 and p.iface == "awg3" and not self.ignored:
                # Single injected error. syncconf exits successfully without
                # touching the engine. All subsequent reads are unmodified.
                lab.require(len(fields) == 4 and len(self.keys) == len(desired) == 2)
                self.ignored = True
                self.seen.clear()
                return ""
            if not fields:
                lab.require(self.partial and p.iface == "awg0" and self.writes == 3 and not self.reapplied)
                self.reapplied = True
                self.seen.clear()
                return ""
            self.writes += 1
        lab.uapi(p.iface, fields)
        self.keys = desired
        self.seen.clear()
        return ""

    def retire(self, data):
        lab, p = self.lab, self.p
        lab.require(self.partial and p.iface == "awg3" and self.ignored and not self.retired)
        lab.require(self.writes == 2 and {"public-key", "listen-port", "allowed-ips"} <= self.seen)
        victim = p.clients[0]
        lab.require(self.keys[victim] == (lab.key(data.decode("ascii")), None))
        lab.readback(p.iface, self.keys, p)
        lab.uapi(p.iface, lab.add_peer(self.keys.pop(victim)) + ["remove=true"])
        self.retired = True
        self.seen.clear()
        return ""

    def read(self, op):
        lab = self.lab
        # Always query the engine afresh. A saved plan cannot attest to live keys.
        lines = lab.uapi(self.p.iface)
        def field(name):
            values = [v for k, v in (s.split("=", 1) for s in lines) if k == name]
            lab.require(len(values) == 1)
            return values[0]
        self.seen.add(op)
        if op == "public-key":
            pub = X25519PrivateKey.from_private_bytes(bytes.fromhex(field("private_key"))).public_key()
            return base64.b64encode(pub.public_bytes_raw()).decode("ascii")
        if op in ("listen-port", "healthy"):
            return field("listen_port")
        lab.require(op == "allowed-ips")
        rows = {}
        for line in lines:
            k, v = line.split("=", 1)
            if k == "public_key":
                key = base64.b64encode(bytes.fromhex(v)).decode("ascii")
                lab.require(key not in rows)
                rows[key] = []
            if k == "allowed_ip":
                rows[key].append(v)
        lab.require(all(len(ips) == 1 for ips in rows.values()))
        return "".join(key + "\t" + ips[0] + "\n" for key, ips in rows.items())

    def stage(self, number):
        marker = self.work / f"records{number}"
        deadline = time.monotonic() + 35
        while not marker.exists():
            self.lab.require(time.monotonic() < deadline and not (self.work / "failed").exists())
            if not select.select([self.listener], [], [], .03)[0]:
                continue
            with self.listener.accept()[0] as conn:
                conn.settimeout(2)
                with conn.makefile("rb") as f:
                    op = f.readline(64).strip().decode("ascii")
                    data = f.read(16385)
                if op == "remove":
                    result = self.retire(data)
                else:
                    result = self.apply(op, data) if op in ("up", "syncconf") else self.read(op)
                conn.sendall(b"OK\n" + result.encode("ascii"))
        fields = {"allowed-ips"} if number == 5 else {"allowed-ips", "public-key", "listen-port"}
        if number == "pending":
            first = self.p.iface == "awg0"
            self.lab.require(self.writes == (3 if first else 2) and fields <= self.seen)
            self.lab.require(self.ignored != first and not self.reapplied)
        else:
            self.lab.require(self.writes == number and fields <= self.seen)
            if number == 3 and self.partial:
                self.lab.require(self.reapplied if self.p.iface == "awg0" else self.ignored and self.retired)
        self.lab.private(marker)
        self.lab.require(marker.stat().st_size <= 131072)
        rows = json.loads(marker.read_bytes())
        if number != "pending":
            self.lab.require(len(rows) == number)
        return rows

    def link(self, stage):
        path = self.work / ("records" + stage)
        deadline = time.monotonic() + 20
        while not path.exists():
            self.lab.require(time.monotonic() < deadline and not (self.work / "failed").exists())
            self.lab.require(not select.select([self.listener], [], [], .04)[0])
        self.lab.private(path)
        self.lab.require(not path.stat().st_size)

    def done(self, number):
        self.lab.mark(self.work / f"records{number}.{self.p.iface}")
