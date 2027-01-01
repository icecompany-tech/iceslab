#!/usr/bin/env python3
"""Disposable userspace AmneziaWG test. Only run through the scheduler wrapper."""
import base64
import contextlib
import errno
import functools
import hashlib
import json
import os
from pathlib import Path
import re
import select
import signal
import socket
import stat
import subprocess
import sys
import time
import traceback
from typing import NamedTuple

ENGINE = "3823e972d42841eb97689200788c3984d90bb6864500627241ae528c220af66f"
ORDERED_ENGINE = "6dcb26ff075ca21ef6b1c5f2d0e075b327dc2c1630b6b92d6c3508120588f687"
ORDERED = os.environ.get("ICESLAB_AWG_ORDERED_LAB") == "1"
AWG3 = os.environ.get("ICESLAB_E4_AWG3_TUNNEL") == "1"
IFACE = "awg3" if AWG3 else "awg0"
HOST = "10.77.0.1"
CLIENTS = ("10.77.0.11", "10.77.0.12")


class Profile(NamedTuple):
    iface: str
    host: str
    clients: tuple
    port: int
    psk_peer: str | None = None
    endpoint_ip: str = "192.0.2.1"

    @property
    def endpoint(self):
        return f"{self.endpoint_ip}:{self.port}"


SINGLE = Profile(IFACE, HOST, CLIENTS, 51820, CLIENTS[1])
ENDPOINT = SINGLE.endpoint
OBF = dict(zip("Jc Jmin Jmax S1 S2 S3 S4 H1 H2 H3 H4".split(),
               "4 40 70 72 56 32 16 100 200 300 400".split(), strict=True))
# Validate the known server hooks as data. Never execute shell from an export.
HOOKS = [
    (key, "iptables " + cmd)
    for key, op, extra in [("PostUp", "-I", " 1"), ("PostDown", "-D", "")]
    for cmd in (f"{op} FORWARD{extra} -i %i -j ACCEPT",
                f"{op} FORWARD{extra} -o %i -j ACCEPT",
                f"-t nat {'-A' if extra else '-D'} POSTROUTING -s 10.77.0.0/24 ! -o %i -j MASQUERADE")
]


def require(ok):
    if not ok:
        raise ValueError()


def private(path, mode=0o600, directory=False):
    s = path.lstat()
    require(path.resolve(strict=True) == path and s.st_uid == 0 and stat.S_IMODE(s.st_mode) == mode)
    require(stat.S_ISDIR(s.st_mode) if directory else stat.S_ISREG(s.st_mode) and s.st_nlink == 1)


def binary(path, digest):
    private(path.parent, 0o700, True)
    private(path, 0o700)
    with path.open("rb") as f:
        require(hashlib.file_digest(f, "sha256").hexdigest() == digest)


def mark(path):
    with path.open("xb"):
        pass


def ip(*args):
    return subprocess.run(["/usr/sbin/ip", *args], check=True, timeout=3,
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL).stdout


def links(expected):
    require({i["ifname"] for i in json.loads(ip("-j", "link"))} == expected)
    for version in ("-4", "-6"):
        require(not ip(version, "route", "show", "table", "all", "default"))


@contextlib.contextmanager
def net(fd):
    with open("/proc/self/ns/net", "rb") as home:
        os.setns(fd, os.CLONE_NEWNET)
        try:
            yield
        finally:
            os.setns(home.fileno(), os.CLONE_NEWNET)


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=4)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait(timeout=3)
            raise
    if proc.returncode not in (0, -signal.SIGTERM) and proc.stdout and not proc.stdout.closed:
        # Never echo test output, including URLs, commands or credentials.
        os.set_blocking(proc.stdout.fileno(), False)
        for line in (proc.stdout.read(8192) or b"").splitlines():
            match = re.match(rb"^\s*([a-z0-9_]{1,80}_test\.go:[0-9]{1,6}):", line)
            if match:
                print(match[1].decode("ascii"), flush=True)
    require(proc.returncode in (0, -signal.SIGTERM))


def start(stack, args, env, capture=False):
    proc = subprocess.Popen(args, env=env, stdin=subprocess.DEVNULL,
                            stdout=subprocess.PIPE if capture else subprocess.DEVNULL,
                            stderr=subprocess.STDOUT)
    stack.callback(stop, proc)
    for ns in ("user", "net", "mnt"):
        require(os.readlink(f"/proc/{proc.pid}/ns/{ns}") == os.readlink("/proc/self/ns/" + ns))
    return proc


def uapi_path(name):
    return Path("/run/amneziawg", name + ".sock")


def engine(stack, path, name, address, profile=SINGLE):
    env = {"LOG_LEVEL": "silent", "GOMAXPROCS": "2"}
    if ORDERED:
        env["ICESLAB_AWG_ORDERED_LAB"] = "1"
    if os.environ.get("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1":
        env["ICESLAB_E4_AWG_DUAL_TUNNEL"] = "1"
    if profile.iface == "awg3":
        env["ICESLAB_E4_AWG3_TUNNEL"] = "1"
    proc = start(stack, [str(path), "-f", name], env, capture=ORDERED)
    end = time.monotonic() + 4
    while not uapi_path(name).is_socket():
        require(proc.poll() is None and time.monotonic() < end)
        time.sleep(.02)
    require(json.loads(ip("-j", "-d", "link", "show", name))[0]["linkinfo"]["info_kind"] == "tun")
    ip("addr", "add", address, "dev", name)
    ip("link", "set", "dev", name, "mtu", "1376", "up")
    require(json.loads(ip("-j", "link", "show", name))[0]["mtu"] == 1376)
    return proc


def topology(stack, work, pids, fds):
    links({"lo"})
    for fd in fds:
        with net(fd):
            links({"lo"})
    ip("addr", "add", "192.0.2.1/32", "dev", "lo")
    engines = [engine(stack, work / "engine", IFACE, HOST + "/24")]
    for i, fd in enumerate(fds):
        out, peer, name = f"out{i}", f"peer{i}", ("awga", "awgb")[i]
        gateway = f"192.0.2.{5 + i*4}"
        ip("link", "add", out, "type", "veth", "peer", "name", peer)
        ip("link", "set", peer, "netns", str(pids[i]))
        ip("addr", "add", gateway + "/30", "dev", out)
        ip("link", "set", out, "up")
        # Keep the source of authenticated replies equal to the exported endpoint.
        ip("route", "add", f"192.0.2.{6 + i*4}/32", "dev", out, "src", "192.0.2.1")
        with net(fd):
            ip("link", "set", "lo", "up")
            ip("addr", "add", f"192.0.2.{6 + i*4}/30", "dev", peer)
            ip("link", "set", peer, "up")
            ip("route", "add", "192.0.2.1/32", "via", gateway)
            engines.append(engine(stack, work / "engine", name, CLIENTS[i] + "/32"))
            ip("route", "add", HOST + "/32", "dev", name, "src", CLIENTS[i])
            links({"lo", peer, name})
            require(json.loads(ip("-j", "route", "get", HOST))[0]["dev"] == name)
        require(json.loads(ip("-j", "route", "get", CLIENTS[i]))[0]["dev"] == IFACE)
    links({"lo", "out0", "out1", IFACE})
    return engines


def key(encoded):
    raw = base64.b64decode(encoded, validate=True)
    require(len(raw) == 32 and any(raw))
    return raw.hex()


# The panel fixture creates a fresh header key. Both exported profiles
# and every server configuration must match the complete fixture.
@functools.cache
def geometry(profile):
    if profile.iface != "awg3":
        return OBF
    path = Path(os.environ["ICESLAB_E4_AWG_BRIDGE_DIR"]) / "geometry.json"
    private(path)
    require(path.stat().st_size <= 4096)
    fields = json.loads(path.read_bytes())
    header = fields["headerProtectionKey"]
    key(header)
    return dict(zip(OBF, "6 48 96 24 40 18 20 111-121 222 333 444".split(), strict=True),
                MTU="1376", I1="<r 64>", RandomTrailers="on", HeaderProtectionKey=header,
                ContentPaddingAddition="1-32", RekeyAfterTime="100-140", RekeyTimeout="5-8",
                RejectAfterTime="210-250", KeepaliveTimeout="10-17", MaxHandshakeAttempts="12-18")


def engine_settings(profile):
    for name, value in geometry(profile).items():
        if name == "MTU":
            continue  # applied and checked via the Linux link instead
        if name == "HeaderProtectionKey":
            value = key(value)
        if name == "RandomTrailers":
            value = "1"
        yield re.sub(r"(?<!^)(?=[A-Z])", "_", name).lower(), value


def parse(data, client=None, profile=SINGLE):
    sections, hooks = [], []
    require(0 < len(data) <= 16384)
    for line in data.decode("ascii").splitlines():
        if not line:
            continue
        if line.startswith("["):
            require(line == ("[Peer]" if sections else "[Interface]"))
            sections.append({})
            continue
        name, value = line.split(" = ", 1)
        if name in ("PostUp", "PostDown"):
            require(len(sections) == 1)
            hooks.append((name, value))
            continue
        require(name not in sections[-1])
        sections[-1][name] = value
    iface, *peers = sections
    private_key = key(iface.pop("PrivateKey"))
    subnet = profile.host.rsplit(".", 1)[0] + ".0/24"
    expected_hooks = [(k, v.replace("10.77.0.0/24", subnet)) for k, v in HOOKS]
    require(hooks == (expected_hooks if client is None else []))
    expected = dict(geometry(profile), Address=client + "/32") if client else dict(geometry(profile), Address=profile.host + "/24", ListenPort=str(profile.port))
    require(iface == expected)
    result = {}
    for peer in peers:
        addr = peer.pop("AllowedIPs")
        public = key(peer.pop("PublicKey"))
        psk = key(peer.pop("PresharedKey")) if "PresharedKey" in peer else None
        if client:
            require(len(peers) == 1 and addr == "0.0.0.0/0, ::/0")
            require(peer == {"Endpoint": profile.endpoint, "PersistentKeepalive": "25"})
            target = client
        else:
            target = addr.removesuffix("/32")
            require(not peer and target in profile.clients and addr == target + "/32")
        require(target not in result and bool(psk) == (target == profile.psk_peer))
        result[target] = (public, psk)
    return private_key, result


def uapi(name, fields=None):
    request = ["get=1"] if fields is None else ["set=1", *fields]
    with socket.socket(socket.AF_UNIX) as stream:
        stream.settimeout(1)
        stream.connect(str(uapi_path(name)))
        stream.sendall(("\n".join(request) + "\n\n").encode("ascii"))
        data = b""
        while not data.endswith(b"\n\n"):
            part = stream.recv(16384)
            require(part and len(data) < 32768)
            data += part
    lines = data.decode("ascii").splitlines()
    require(lines[-2:] == ["errno=0", ""])
    return lines[:-2]


def settings(secret, profile=SINGLE):
    return ["private_key=" + secret] + [k + "=" + v for k, v in engine_settings(profile)]


def add_peer(pair):
    public, psk = pair
    return ["public_key=" + public] + (["preshared_key=" + psk] if psk else [])


def readback(name, expected, profile=SINGLE):
    iface, peers = {}, {}
    current = iface
    for line in uapi(name):
        k, v = line.split("=", 1)
        if k == "public_key":
            require(v not in peers)
            current = peers[v] = {"allowed_ip": []}
        elif k == "allowed_ip":
            current[k].append(v)
        else:
            require(k not in current)
            current[k] = v
    for k, v in engine_settings(profile):
        require(iface[k] == v)
    if profile.iface == "awg3":
        require(all(f"i{n}" not in iface for n in range(2, 6)))
    if name == profile.iface:
        require(iface["listen_port"] == str(profile.port))
    require(set(peers) == {pair[0] for pair in expected.values()} and len(peers) == len(expected))
    result = {}
    for addr, (public, psk) in expected.items():
        p = peers[public]
        require(p.get("preshared_key", "0"*64) == (psk or "0"*64))
        if name == profile.iface:
            require(p["allowed_ip"] == [addr + "/32"])
        else:
            require(sorted(p["allowed_ip"]) == ["0.0.0.0/0", "::/0"])
            require(p["endpoint"] == profile.endpoint and p["persistent_keepalive_interval"] == "25")
        result[addr] = tuple(int(p[k]) for k in ("last_handshake_time_sec", "rx_bytes", "tx_bytes"))
    return result


def wait_until(ready, node, timeout=60):
    deadline = time.monotonic() + timeout
    while not ready():
        if node.poll() is not None:
            for number in re.findall(rb"_test\.go:(\d+)", node.stdout.read()):
                print("AWG-TUN FAIL", int(number), flush=True)
            raise RuntimeError()
        require(time.monotonic() < deadline)
        time.sleep(.02)


def configure(listener, node, previous, wanted, profile=SINGLE):
    wait_until(lambda: select.select([listener], [], [], 0)[0], node)
    with listener.accept()[0] as conn:
        conn.settimeout(1)
        with conn.makefile("rb") as f:
            secret, peers = parse(f.read(16385), profile=profile)
        if set(peers) != set(wanted):
            print(f"AWG roster mismatch expected={len(wanted)} observed={len(peers)} common={len(set(peers) & set(wanted))}", flush=True)
            raise ValueError()
        old = previous[1] if previous else {}
        require(not previous or previous[0] == secret)
        commands = [] if previous else settings(secret, profile) + [f"listen_port={profile.port}"]
        for addr, pair in old.items():
            if addr not in peers:
                commands.extend(["public_key=" + pair[0], "remove=true"])
            else:
                require(peers[addr] == pair)
        for addr, pair in peers.items():
            if addr not in old:
                commands.extend(add_peer(pair) + ["allowed_ip=" + addr + "/32"])
        if commands:
            uapi(profile.iface, commands)
        snapshot = readback(profile.iface, peers, profile)
        for addr in peers.keys() - old.keys():
            require(snapshot[addr] == (0, 0, 0))
        conn.sendall(b"OK\n")
    return secret, peers


def clients(bridge, peers):
    result = {}
    for i, name in enumerate(("awga", "awgb")):
        addr = CLIENTS[i]
        path = bridge / ("a.conf", "b.conf")[i]
        private(path)
        require(path.stat().st_size <= 16384)
        secret, remote = parse(path.read_bytes(), addr)
        require(remote[addr][1] == peers[addr][1])
        uapi(name, settings(secret) + add_peer(remote[addr]) +
             ["allowed_ip=0.0.0.0/0", "allowed_ip=::/0", "endpoint=" + ENDPOINT,
              "persistent_keepalive_interval=25"])
        result[addr] = (name, remote)
    return result


def bound(stack, addr, kind):
    name = {HOST: IFACE.encode("ascii"), CLIENTS[0]: b"awga", CLIENTS[1]: b"awgb"}[addr]
    sock = stack.enter_context(socket.socket(socket.AF_INET, kind))
    sock.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, name + b"\0")
    sock.bind((addr, 0))
    sock.settimeout(4)
    return sock


def flows(stack, fds):
    pairs = {}
    for i, addr in enumerate(CLIENTS):
        server = bound(stack, HOST, socket.SOCK_DGRAM)
        with net(fds[i]):
            client = bound(stack, addr, socket.SOCK_DGRAM)
        client.connect(server.getsockname())
        server.connect(client.getsockname())
        pairs[addr] = client, server
    return pairs


def first_datagrams(fds):
    # Exactly one application datagram per direction, after the handshake.
    # The extra observation window can only classify a miss, never rescue it.
    with contextlib.ExitStack() as stack:
        samples = flows(stack, fds)
        received = []
        for source, dest in [pair for a, b in samples.values() for pair in ((a, b), (b, a))]:
            payload = os.urandom(80)
            require(dest.getpeername() == source.getsockname())
            start = time.monotonic()
            require(source.send(payload) == len(payload))
            outcome = "0"
            for limit in (.5, 2):
                left = max(0, start + limit - time.monotonic())
                ready, _, errors = select.select([dest], [], [dest], left)
                require(not errors)
                if ready:
                    packet, address = dest.recvfrom(256)
                    elapsed = time.monotonic() - start
                    require(address == source.getsockname() and packet == payload)
                    outcome = "1" if elapsed <= .5 else "L"
                    break
            received.append(outcome)
        print("AWG cold UDP A-in/A-out/B-in/B-out=" + "".join(received), flush=True)


def open_streams(stack, fds):
    streams = {}
    for i, addr in enumerate(CLIENTS):
        with bound(stack, HOST, socket.SOCK_STREAM) as listener:
            listener.listen(1)
            with net(fds[i]):
                client = bound(stack, addr, socket.SOCK_STREAM)
            client.connect(listener.getsockname())
            conn, source = listener.accept()
            stack.enter_context(conn)
            require(source == client.getsockname() and source[0] == addr)
            conn.settimeout(3)
            streams[addr] = client, conn
    return streams


def held_traffic(streams, allowed):
    blocked = []
    for addr, (client, server) in streams.items():
        for sender, receiver in ((client, server), (server, client)):
            payload = os.urandom(120)
            sender.sendall(payload)
            if addr in allowed:
                require(receiver.recv(len(payload), socket.MSG_WAITALL) == payload)
            else:
                blocked.append(receiver)
    if blocked:
        ready, _, errors = select.select(blocked, [], blocked, .6)
        require(not ready and not errors)


def drops(chain="guard_oif", iface=IFACE):
    result = subprocess.run(["/usr/sbin/nft", "-j", "-nn", "list", "chain",
                             "inet", f"iceslab_{iface}_devices", chain],
                            stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True, timeout=2)
    return sum(expr["counter"]["packets"] for entry in json.loads(result.stdout)["nftables"]
               if "rule" in entry and entry["rule"]["expr"][-1] == {"drop": None}
               for expr in entry["rule"]["expr"] if "counter" in expr)


def traffic(fds, pairs, allowed):
    with contextlib.ExitStack() as stack:
        denied = []
        for i, addr in enumerate(CLIENTS):
            a, b = pairs[addr]
            query, reply = os.urandom(1200), os.urandom(128)
            a.sendall(query)
            listener = bound(stack, HOST, socket.SOCK_STREAM)
            listener.listen(1)
            with net(fds[i]):
                client = bound(stack, addr, socket.SOCK_STREAM)
            if addr not in allowed:
                # The very same connected socket previously reached this client.
                # nft may reject a local send synchronously. Require kernel
                # evidence of drops and silence at both UDP endpoints too.
                dropped = drops()
                try:
                    b.sendall(reply)
                except PermissionError as err:
                    require(err.errno == errno.EPERM)
                require(drops() > dropped)
                client.settimeout(.4)
                try:
                    client.connect(listener.getsockname())
                except TimeoutError:
                    denied.extend([a, b, listener])
                else:
                    raise RuntimeError()
                continue
            require(b.recv(1400) == query)
            b.sendall(reply)
            require(a.recv(1400) == reply)
            client.connect(listener.getsockname())
            conn, source = listener.accept()
            with conn:
                conn.settimeout(3)
                require(source == client.getsockname() and source[0] == addr)
                client.sendall(query)
                require(conn.recv(len(query), socket.MSG_WAITALL) == query)
                conn.sendall(reply)
                require(client.recv(len(reply), socket.MSG_WAITALL) == reply)
        if denied:
            ready, _, errors = select.select(denied, [], denied, .6)
            require(not ready and not errors)


def probe(stack, fds, pairs, peers, installed, started, streams):
    def counters():
        server = readback(IFACE, peers)
        local = {addr: readback(*installed[addr])[addr] for addr in peers}
        return server, local

    # The exported keepalive initiates the first handshake. Check each
    # end before timing the independent application probes.
    deadline = time.monotonic() + 10
    while True:
        before = counters()
        if all(stamp >= started for side in before for stamp, _, _ in side.values()):
            break
        if time.monotonic() >= deadline:
            for addr in peers:
                remote, local = (side[addr] for side in before)
                require(local[2] > 0)
                require(remote[1] > 0)
                require(remote[2] > 0)
                require(local[1] > 0)
                require(remote[0] >= started)
                require(local[0] >= started)
            raise TimeoutError()
        time.sleep(.05)
    if not streams:
        first_datagrams(fds)
        streams.update(open_streams(stack, fds))
    held_traffic(streams, peers)
    traffic(fds, pairs, peers)
    after = counters()
    for old, new in zip(before, after, strict=True):
        for addr, (stamp, rx, tx) in new.items():
            require(started <= stamp <= int(time.time()))
            require(stamp >= old[addr][0] and rx > old[addr][1] and tx > old[addr][2])


def delivery_deadline(bridge, phase):
    path = bridge / f"lease-{phase}.until"
    private(path)
    value = path.read_text(encoding="ascii")
    require(re.fullmatch(r"[1-9][0-9]{0,10}", value))
    return int(value)


def elapsed(deadlines):
    delta = time.time() - deadlines[0], time.monotonic() - deadlines[1]
    require(abs(delta[0] - delta[1]) <= 5)
    return delta


def check_mtu(phase, fds, peers, installed):
    # IPv4 without options: 1376 minus 20 bytes IP and 8 bytes UDP.
    with contextlib.ExitStack() as stack:
        paths = flows(stack, fds)
        for addr in CLIENTS:
            if addr not in peers:
                continue
            a, b = paths[addr]
            start = readback("awg3", peers)[addr]
            local = readback(*installed[addr])[addr]
            for sender, receiver in ((a, b), (b, a)):
                sender.setsockopt(socket.IPPROTO_IP, 10, 2)  # IP_MTU_DISCOVER = IP_PMTUDISC_DO
                require(sender.getsockopt(socket.IPPROTO_IP, 14) == 1376)  # IP_MTU
                for size in (1347, 1348):
                    packet = os.urandom(size)
                    require(sender.send(packet) == size)
                    payload, source = receiver.recvfrom(1500)
                    require(source == sender.getsockname() and payload == packet)
                try:
                    sender.send(os.urandom(1349))
                except OSError as err:
                    require(err.errno == errno.EMSGSIZE)
                else:
                    raise RuntimeError()
            for first, last in ((start, readback("awg3", peers)[addr]),
                                (local, readback(*installed[addr])[addr])):
                require(last[1] - first[1] >= 2695 and last[2] - first[2] >= 2695)
        n = len(peers)
        print(f"lease-{phase} AWG3 MTU=1376 DF delivered={4*n} oversized-rejected={2*n}", flush=True)


def measure_udp(phase, pairs, allowed):
    # A local, sequential request/reply sample on existing sockets.
    # Every datagram carries independent random bytes. Never retry a miss.
    for addr in allowed:
        client, server = pairs[addr]
        samples = []
        prior = client.gettimeout(), server.gettimeout()
        try:
            client.settimeout(.5)
            server.settimeout(.5)
            for _ in range(32):
                data = os.urandom(1200)
                start = time.monotonic_ns()
                require(client.send(data) == len(data))
                echo = server.recv(1400)
                require(echo == data and server.send(echo) == len(data))
                require(client.recv(1400) == data)
                samples.append((time.monotonic_ns() - start + 999) // 1000)
        finally:
            client.settimeout(prior[0])
            server.settimeout(prior[1])
        samples.sort()
        who = "A" if addr == CLIENTS[0] else "B"
        print(f"lease-{phase} {who} UDP echo=32/32 bytes=1200 "
              f"rtt-us p50={samples[15]} p95={samples[30]} max={samples[31]}", flush=True)


def kernel_probe(fds, peers, installed, deadlines=None, second=False):
    # B must still be a valid AWG peer. A new pair of connected UDP
    # sockets distinguishes expiry from an already dead TCP connection.
    addr = CLIENTS[1]
    require(list(peers) == [addr])
    with contextlib.ExitStack() as stack:
        client, server = flows(stack, fds)[addr]
        if deadlines and not second:
            while max(elapsed(deadlines)) < .25:
                time.sleep(.02)
        inbound = drops("guard_iif")
        outbound = drops("guard_oif")
        rx = readback(IFACE, peers)[addr][1]
        tx = readback(*installed[addr])[addr][2]
        if deadlines:
            start = elapsed(deadlines)
        # Two distinct packets, each larger than a keepalive or handshake.
        for size in (768, 1024):
            require(client.send(os.urandom(size)) == size)
            try:
                require(server.send(os.urandom(size)) == size)
            except PermissionError as err:
                require(err.errno == errno.EPERM)
        if second:
            end = elapsed(deadlines)
            require(0 <= min(start) <= min(end) < 3 and all(a <= b for a, b in zip(start, end)))
        elif deadlines:
            end = elapsed(deadlines)
            require(0 <= max(start) <= max(end) < 2 and all(a <= b for a, b in zip(start, end)))
            if min(start) < 0 and min(end) < 0 and (start[0] < 0) == (end[0] < 0):
                observation = "between"
            else:
                require(max(abs(w-m) for w, m in (start, end)) <= .5)
                observation = "combined"
        sockets = [client, server]
        ready, _, errors = select.select(sockets, [], sockets, .6)
        require(not ready and not errors)
        # Encrypted data reached the AWG engine but not its local application.
        require(readback(IFACE, peers)[addr][1] - rx >= 1792)
        require(readback(*installed[addr])[addr][2] - tx >= 1792)
        require(drops("guard_iif") >= inbound + 2 and drops("guard_oif") >= outbound + 2)
        if deadlines and not second:
            print("lease-cutoff AWG encrypted-rx drops-both observation=" + observation, flush=True)


def outage_checks(stack, bridge, node, listener, fds, server, installed, streams, pairs, started, cutoff):
    peers = server[1]
    for phase in ("isolated", "last-live", "expired", "replayed"):
        marker = bridge / f"lease-{phase}.checked"
        wait_until(marker.exists, node, timeout=130 if phase == "last-live" else 65)
        private(marker)
        require(delivery_deadline(bridge, phase) == cutoff)
        require(not select.select([listener], [], [], 0)[0])
        if phase == "isolated":
            remaining = cutoff - time.time()
            require(30 < remaining <= 120)
            deadlines = cutoff, time.monotonic() + remaining
        if phase in ("isolated", "last-live"):
            if phase == "last-live":
                require(-11 <= max(elapsed(deadlines)) < 0)
            probe(stack, fds, pairs, peers, installed, started, streams)
            if AWG3:
                check_mtu(phase, fds, peers, installed)
            measure_udp(phase, pairs, peers)
            require(max(elapsed(deadlines)) < 0)
            print(f"lease-{phase} AWG peers=1 UDP=1 TCP=1 held=1 denied=1", flush=True)
        else:
            since = min(elapsed(deadlines))
            require(since >= 0 and (phase != "expired" or since < 3))
            if phase == "expired":
                kernel_probe(fds, peers, installed, deadlines, second=True)
            else:
                kernel_probe(fds, peers, installed)
            held_traffic(streams, set())
            traffic(fds, pairs, set())
            readback(IFACE, peers)
            print(f"lease-{phase} AWG peers=1 UDP=0 TCP=0 held=0 denied=2 encrypted-rx drops-both", flush=True)
        require(node.poll() is None and not select.select([listener], [], [], 0)[0])
        mark(bridge / f"lease-{phase}.probed")
        if phase == "last-live":
            kernel_probe(fds, peers, installed, deadlines)


def run(stack, work, test, pids, fds):
    bridge = work / "bridge"
    engines = topology(stack, work, pids, fds)
    listener = stack.enter_context(socket.socket(socket.AF_UNIX))
    listener.bind(str(work / "tunnel.sock"))
    (work / "tunnel.sock").chmod(0o600)
    listener.listen(1)
    name = "TestE4AWGDeviceMTLS"
    outage = os.environ.get("ICESLAB_E4_AWG_OUTAGE") == "1"
    require(ORDERED or not (AWG3 or outage))
    budget = "255s" if outage else "160s"
    node = start(stack, [str(test), "-test.v", "-test.run", f"^{name}$", "-test.timeout", budget, "-test.count=1"],
                 dict(os.environ, ICESLAB_E4_AWG_GENERATION="lease", ICESLAB_AWG_FENCE_DRIVER="1"), True)
    mark(work / "topology.ready")
    streams = {}
    started = int(time.time())
    server = configure(listener, node, None, CLIENTS[:1])
    phases = [("active", CLIENTS), ("renewed", CLIENTS), ("reduced", CLIENTS[1:]), ("withdrawn", ())]
    if os.environ.get("ICESLAB_E4_AWG_ENDPOINT") == "1":
        import runpy
        require(ORDERED and not outage)
        refresh = runpy.run_path(str(Path(__file__).with_name("test-e4-awg-endpoint.py")))["refresh"]
        phases[1:2] = [("endpoint", CLIENTS), ("reimport", CLIENTS)]
    for phase, wanted in phases:
        server = configure(listener, node, server, wanted)
        marker = bridge / f"lease-{phase}.checked"
        wait_until(marker.exists, node)
        private(marker)
        if phase == "active":
            installed = clients(bridge, server[1])
            pairs = flows(stack, fds)
        if phase in ("endpoint", "reimport"):
            refresh(sys.modules[__name__], phase, bridge, fds, pairs, streams, installed, node)
        probe(stack, fds, pairs, server[1], installed, started, streams)
        require(all(p.poll() is None for p in engines) and node.poll() is None)
        if AWG3 and wanted:
            check_mtu(phase, fds, server[1], installed)
        if outage and wanted:
            measure_udp(phase, pairs, wanted)
        n = len(wanted)
        print(f"lease-{phase} AWG peers={n} UDP={n} TCP={n} held={n} denied={2-n}", flush=True)
        mark(bridge / f"lease-{phase}.probed")
        if phase == "reduced" and outage:
            cutoff = delivery_deadline(bridge, phase)
            require(delivery_deadline(bridge, "renewed") == cutoff)
            outage_checks(stack, bridge, node, listener, fds, server, installed, streams, pairs, started, cutoff)
    mark(bridge / "lease-finish")
    lines = node.communicate(timeout=10)[0].decode("ascii").splitlines()
    require(node.returncode == 0 and len(lines) == 3 and lines[0] == "=== RUN   " + name)
    require(re.fullmatch(r"--- PASS: " + name + r" \([0-9.]+s\)", lines[1]) and lines[-1] == "PASS")
    return engines


def main():
    os.umask(0o077)
    env = os.environ
    require(os.geteuid() == 0 and env["ICESLAB_AWG_FENCE_LAB"] == env["ICESLAB_E4_AWG_TUNNEL"] == "1")
    require(not any(k.startswith("PG") for k in env) and "ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL" not in env)
    require(all(os.readlink("/proc/self/ns/" + ns) != env["parent_" + ns] for ns in ("net", "user", "mnt")))
    require(Path("/var/run").resolve() == Path("/run") and os.path.ismount("/run"))
    private(Path("/run"), 0o700, True)
    require(not any(Path("/run").iterdir()))
    bridge = Path(env["ICESLAB_E4_AWG_BRIDGE_DIR"])
    require(re.fullmatch(r"/tmp/iceslab-awg-scheduler\.[A-Za-z0-9]{8}/bridge", str(bridge)))
    private(bridge, 0o700, True)
    require(not any(bridge.iterdir()))
    test = Path(sys.argv[1])
    require(test.name == "server.test")
    binary(test, env["ICESLAB_AWG_FENCE_SHA256"])
    binary(bridge.parent / "engine", ORDERED_ENGINE if ORDERED else ENGINE)
    pids = list(map(int, sys.argv[2:]))
    dual = env.get("ICESLAB_E4_AWG_DUAL_TUNNEL") == "1"
    ab = env.get("ICESLAB_E4_AWG_AB") == "1"
    if ab:
        require(not dual and env["ICESLAB_E4_AWG_PAIRED"] == "1")
    require(len(pids) == (4 if dual or ab else 2))
    with contextlib.ExitStack() as stack:
        fds = [stack.enter_context(open(f"/proc/{pid}/ns/net", "rb")).fileno() for pid in pids]
        namespaces = {os.readlink("/proc/self/ns/net"), env["parent_net"]}
        namespaces.update(os.readlink(f"/proc/self/fd/{fd}") for fd in fds)
        require(len(namespaces) == len(pids) + 2)
        if dual or ab:
            import runpy
            require(ORDERED and not AWG3 and env["ICESLAB_E4_AWG_OUTAGE"] == "0")
            lab = runpy.run_path(str(Path(__file__).with_name("test-e4-awg-dual.py")))
            engines = lab["run"](sys.modules[__name__], stack, bridge.parent, test, pids, fds)
        else:
            engines = run(stack, bridge.parent, test, pids, fds)
    links({"lo", "out0", "out1", "obs0"} if ab else
          {"lo", "out0", "out1", "out2", "obs0"} if dual else {"lo", "out0", "out1"})
    names = ("peer0", "peer1", "peer2", "sink0") if dual else ("peer0", "peer1")
    if ab:
        names = ("peer0", "peer1", "plain0", "sink0")
    for fd_pid, link in zip(pids, names, strict=True):
        with open(f"/proc/{fd_pid}/ns/net", "rb") as f, net(f.fileno()):
            links({"lo", link, "uplink"} if ab and link == "plain0" else {"lo", link})
    if dual or ab:
        offsets = (32, 32, 32) if ab else (32, 36, 32, 36, 32)
        for proc, offset in zip(engines, offsets, strict=True):
            require(proc.returncode == 0)
            require(proc.stdout.read(256) == f"initial offset=16\nfirst TUN read offset={offset}\n".encode("ascii"))
        print("PASS two owners, one AWG input, three engines, cleanup" if ab else
              "PASS dual AWG 1.x+3.1 userspace, five engines, cleanup")
        return
    if ORDERED:
        offset = 36 if AWG3 else 32
        for proc in engines:
            require(proc.returncode == 0)
            require(proc.stdout.read(256) == f"initial offset=16\nfirst TUN read offset={offset}\n".encode("ascii"))
        print(f"AWG startup offset=16 first-read={offset} engines=3")
    print("PASS AmneziaWG userspace pair, handshake and peer counters, cleanup")


if __name__ == "__main__":
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    try:
        main()
    except Exception as error:
        # Never log raw commands, exports, socket buffers or key material.
        # Cleanup can fail after a probe. Preserve the original failure site too.
        for frame in traceback.extract_tb(error.__traceback__) + (
                traceback.extract_tb(error.__context__.__traceback__) if error.__context__ else []):
            if Path(frame.filename).name == "test-e4-awg-endpoint.py":
                print("AWG-ENDPOINT FAIL", frame.lineno, flush=True)
            if Path(frame.filename).name in ("test-e4-awg-dual.py", "test-e4-awg-paired.py", "test-e4-awg-ab.py"):
                print("AWG-DUAL FAIL", frame.lineno, flush=True)
            if frame.filename == __file__:
                print("AWG-TUN FAIL", frame.lineno, flush=True)
        sys.exit(1)
