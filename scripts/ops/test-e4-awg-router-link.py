"""Join the local PG/exit fixture to the actual AWG engine and a LAN host."""
import contextlib
import errno
import importlib.util
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import time

CLIENT = "10.66.66.2"
HOST = "10.66.66.1"
NEIGHBOR = "10.66.66.3"
ORIGIN = "198.51.100.2"


def module(name):
    spec = importlib.util.spec_from_file_location(name, Path(__file__).with_name(f"test-e4-awg-{name}.py"))
    mod = importlib.util.module_from_spec(spec)
    sys.modules[name] = mod
    spec.loader.exec_module(mod)
    return mod


tun = module("tunnel")
mini = module("router")
ip = mini.ip
check = mini.check
network = mini.network


def forward():
    with open("/proc/sys/net/ipv4/ip_forward", "w") as out:
        out.write("1\n")


def read(directory, name):
    path = directory / name
    tun.private(path)
    with path.open("rb") as f:
        data = f.read(16385)
    check(0 < len(data) <= 16384, "handoff length")
    path.unlink()
    return data


def child(stack, used):
    proc = subprocess.Popen(["unshare", "-n", "sleep", "90"])
    stack.callback(mini.stop, proc)
    path = f"/proc/{proc.pid}/ns/net"
    end = time.monotonic()+2
    while os.readlink(path) in used:
        check(proc.poll() is None and time.monotonic() < end, "namespace")
        time.sleep(.01)
    used.add(os.readlink(path))
    with network(proc.pid):
        ip("link", "set", "lo", "up")
        mini.isolation({"lo"})
    return proc.pid


def attach(pid, local, peer):
    ip("link", "add", local, "type", "veth", "peer", "name", peer)
    ip("link", "set", peer, "netns", str(pid))
    ip("link", "set", local, "up")
    with network(pid):
        ip("link", "set", peer, "up")


def route(address, expected):
    row, = json.loads(ip("-j", "route", "get", address))
    check(row["dev"] == expected, "unexpected route")


class AdmissionWitness:
    """Passive counters outside the exit. First calibrate on real LAN flows."""

    protocol = "tcp"
    flags = " tcp flags & (syn|ack) == syn"

    def __init__(self, lab, router):
        self.lab = lab
        self.router = router
        self.points = ((router.entry, "edge", CLIENT), (router.router, "awg0", CLIENT),
                       (router.lan, "client0", mini.CLIENT))
        self.sockets = []
        for pid, interface, dest in self.points:
            with network(pid):
                lines = ["create table ip admission_probe",
                         "add chain ip admission_probe seen { type filter hook prerouting priority -301; }"]
                for port in (24011, 24012):
                    lines.append(f'add rule ip admission_probe seen iifname "{interface}" ip saddr {ORIGIN} '
                                 f'ip daddr {dest} {self.protocol} dport {port}{self.flags} counter')
                lab.nft("-f", "-", data=("\n".join(lines)+"\n").encode("ascii"))
        self.expect(((0, 0),)*3)

    def readings(self):
        result = []
        for pid, _, _ in self.points:
            with network(pid):
                rows = json.loads(self.lab.nft("-j", "list", "chain", "ip", "admission_probe", "seen"))["nftables"]
                result.append(tuple(item["counter"]["packets"] for row in rows
                                    for item in row.get("rule", {}).get("expr", []) if "counter" in item))
        return tuple(result)

    def expect(self, wanted):
        actual = self.readings()
        check(actual == wanted, f"unexpected {self.protocol} counts {actual}")

    def prepare(self, observer, count):
        check(count() == 0, "nonempty exit before interruption")
        self.observer = observer
        self.sockets = [mini.endpoint(self.router.stack, observer, (ORIGIN, 0), socket.SOCK_STREAM)
                        for _ in range(2)]
        self.original = [(sock.getsockname(), ("1.1.1.1", 24011+i)) for i, sock in enumerate(self.sockets)]
        for pid, interface, dest in self.points:
            with network(pid):
                for local, target in self.original:
                    rule = (f'add rule ip admission_probe seen iifname "{interface}" ip saddr {ORIGIN} '
                            f'ip daddr {dest} tcp sport {local[1]} tcp dport {target[1]} '
                            'tcp flags & (syn|ack) == syn counter\n')
                    self.lab.nft("-f", "-", data=rule.encode("ascii"))
        base = self.readings()
        check(all(len(r) == 4 and r[2:] == (0, 0) for r in base), "unclean transient counters")
        self.expected = base

    def observe(self, count, table, *, defer_wait=False):
        drops = self.lab.counters(table)
        with network(self.observer):
            upstream = self.upstream()
        for sock, (_, target) in zip(self.sockets, self.original, strict=True):
            sock.setblocking(False)
            check(sock.connect_ex(target) == errno.EINPROGRESS, "transient SYN not attempted")
        self.lab.quiet((self.sockets, self.sockets), 0 if defer_wait else .1)
        self.router.stats()
        self.router.check_neighbor()
        with network(self.observer):
            check(self.upstream() == [upstream[0]+2, upstream[1]], "interruption observer paths")
        self.expect(self.expected)
        check(count() == 0 and self.lab.counters(table) == [drops[0]+2, *drops[1:]], "missing exit denial")
        if not defer_wait:
            for sock in self.sockets:
                sock.close()

    def check_late(self):
        self.lab.quiet((self.sockets, self.sockets), .1)
        self.expect(self.expected)
        for sock in self.sockets:
            sock.close()

    def retired_tcp(self, observer, flows):
        # With no DNAT hook left both fresh SYNs must hit the exit itself.
        def dropped():
            rows = json.loads(self.lab.nft("-j", "list", "chain", "inet", "transit", "incoming"))["nftables"]
            value, = (expr["counter"]["packets"] for row in rows
                      for expr in row.get("rule", {}).get("expr", []) if "counter" in expr)
            return value

        check(self.protocol == "tcp" and self.router.live_lan, "missing TCP observation")
        before, local = self.readings(), dropped()
        receivers = [p.listener for p in flows if p.kind == socket.SOCK_STREAM]
        check(len(receivers) == 2, "missing LAN listeners")
        with network(observer):
            sent = self.upstream()
        with contextlib.ExitStack() as stack:
            sockets = []
            for port in (24011, 24012):
                sock = mini.endpoint(stack, observer, (ORIGIN, 0), socket.SOCK_STREAM)
                sock.setblocking(False)
                check(sock.connect_ex(("1.1.1.1", port)) == errno.EINPROGRESS, "missing retired probe")
                sockets.append(sock)
            self.lab.quiet((sockets + receivers + list(self.router.watch.values()), sockets), .15)
        with network(observer):
            check(self.upstream() == [sent[0]+2, sent[1]], "retired probes not sent")
        check(dropped() == local+2, "missing exit drops after retirement")
        self.expect(before)
        self.router.check_neighbor()

    def upstream(self):
        rows = json.loads(self.lab.nft("-j", "list", "table", "ip", "upstream"))["nftables"]
        return [v["counter"]["packets"] for row in rows
                for v in row.get("rule", {}).get("expr", []) if "counter" in v]

    def drain(self, count, table):
        # The two original tuples and new ones must both remain denied.
        before = self.lab.counters(table)
        with contextlib.ExitStack() as batch:
            probes = []
            for local, target in self.original:
                sock = mini.endpoint(batch, self.observer, local, socket.SOCK_STREAM)
                sock.setblocking(False)
                check(sock.connect_ex(target) == errno.EINPROGRESS, "old tuple not attempted")
                probes.append(sock)
            self.lab.quiet((probes, probes), .2)
        after = self.lab.counters(table)
        check(after[0] == before[0]+2 and after[1:] == before[1:] and count() == 0, "transient drain")
        self.expect(self.expected)


class UDPAdmissionWitness(AdmissionWitness):
    """Follow the same two external UDP sockets across the failed transaction."""

    protocol = "udp"
    flags = ""

    def prepare(self, observer, count):
        check(self.router.live_lan and count() == 0, "invalid UDP controls")
        self.observer = observer
        self.sockets = [mini.endpoint(self.router.stack, observer, (ORIGIN, 0), socket.SOCK_DGRAM)
                        for _ in range(2)]
        self.original = [(s.getsockname(), ("1.1.1.1", 24011+i)) for i, s in enumerate(self.sockets)]
        self.expected = self.readings()
        check(all(len(r) == 2 and min(r) >= 1 for r in self.expected), "UDP calibration")
        # The upstream NAT chain only sees the first packet of a tuple.
        # Count each emission before translation, including held traffic.
        with network(observer):
            lines = ["create table ip udp_sent",
                     "add chain ip udp_sent seen { type filter hook output priority -301; }"]
            for _, target in self.original:
                lines.append(f"add rule ip udp_sent seen ip saddr {ORIGIN} ip daddr {target[0]} "
                             f"udp dport {target[1]} counter")
            self.lab.nft("-f", "-", data=("\n".join(lines)+"\n").encode("ascii"))
        self.sent(0)

    def sent(self, expected):
        with network(self.observer):
            rows = json.loads(self.lab.nft("-j", "list", "chain", "ip", "udp_sent", "seen"))["nftables"]
            values = [v["counter"]["packets"] for row in rows for v in row.get("rule", {}).get("expr", [])
                      if "counter" in v]
        check(values == [expected, expected], "external UDP packet count")

    def deny(self, count, table, pair, number, *, defer_wait=False):
        drops = self.lab.counters(table)
        with network(self.observer):
            before = self.upstream()
        for sock, (original, target) in zip(pair, self.original, strict=True):
            check((sock.getsockname() == original) == (number < 3), "UDP socket identity")
            payload = secrets.token_bytes(40)
            check(sock.sendto(payload, target) == len(payload), "short UDP probe")
        self.lab.quiet((self.sockets + pair + self.listeners, []), 0 if defer_wait else .12)
        self.sent(number)
        self.expect(self.expected)
        if number != 2:
            with network(self.observer):
                check(self.upstream() == [before[0], before[1]+2], "fresh UDP upstream NAT")
        check(count() == 0 and self.lab.counters(table) == [drops[0]+2, *drops[1:]],
              "missing exact UDP exit drops")

    def observe(self, count, table, *, defer_wait=False):
        self.deny(count, table, self.sockets, 1, defer_wait=defer_wait)
        self.router.stats()
        self.router.check_neighbor()

    def check_late(self):
        self.lab.quiet((self.sockets + self.listeners, []), .12)
        self.sent(1)
        self.expect(self.expected)

    def drain(self, count, table):
        self.deny(count, table, self.sockets, 2)
        with contextlib.ExitStack() as batch:
            fresh = [mini.endpoint(batch, self.observer, (ORIGIN, 0), socket.SOCK_DGRAM) for _ in range(2)]
            self.deny(count, table, fresh, 3)
            self.lab.quiet((self.sockets + fresh + self.listeners, []), .25)
        self.expect(self.expected)
        self.sent(3)
        self.router.check_neighbor()


class Router:
    def __init__(self, stack, directory, pids):
        self.stack = stack
        self.directory = Path(directory)
        self.work = self.directory.parent
        self.live_lan = os.getenv("ICESLAB_E4_PORT_LIVE_LAN") == "1"
        if self.live_lan:
            check(os.getenv("ICESLAB_E4_PORT_SESSION_AFTER") == "6" and
                  os.getenv("ICESLAB_E4_PORT_SESSION_LOSS") == "1", "missing LAN interruption")
        self.profile = tun.Profile("awg0", HOST, (CLIENT, NEIGHBOR), 51820)
        tun.private(self.directory, 0o700, True)
        tun.binary(self.work/"engine", tun.ORDERED_ENGINE)
        tun.binary(self.work/"miniupnpd", "fafda40eb41b290d7934ce7249a2f42606f896247e340a913d15e9d7902202f2")
        check(tun.ORDERED and not tun.AWG3 and os.geteuid() == 0 and
              os.path.ismount("/run") and not os.listdir("/run"), "router isolation")
        used = {os.readlink(f"/proc/{pid}/ns/net") for pid in pids+["self"]}
        check(len(used) == 5, "namespace overlap")
        entry = self.entry = child(stack, used)
        router = self.router = child(stack, used)
        neighbor = self.neighbor = child(stack, used)
        engine = self.work/"engine"
        with network(entry):
            ip("addr", "add", "192.0.2.1/32", "dev", "lo")
            self.server = tun.engine(stack, engine, "awg0", HOST+"/24")
            attach(router, "out0", "peer0")
            ip("addr", "add", "192.0.2.5/30", "dev", "out0")
            ip("route", "add", "192.0.2.6/32", "dev", "out0", "src", "192.0.2.1")
            attach(neighbor, "out1", "peer1")
            ip("addr", "add", "192.0.2.13/30", "dev", "out1")
            ip("route", "add", "192.0.2.14/32", "dev", "out1", "src", "192.0.2.1")
            attach(pids[0], "edge", "entry")
            ip("addr", "add", "192.0.2.9/30", "dev", "edge")
            ip("route", "add", ORIGIN+"/32", "via", "192.0.2.10")
            forward()
            route(CLIENT, "awg0")
            route(NEIGHBOR, "awg0")
            mini.isolation({"lo", "awg0", "out0", "out1", "edge"})
        with network(neighbor):
            ip("addr", "add", "192.0.2.14/30", "dev", "peer1")
            ip("route", "add", "192.0.2.1/32", "via", "192.0.2.13")
            self.other = tun.engine(stack, engine, "awgb", NEIGHBOR+"/32")
            for addr in (ORIGIN, HOST):
                ip("route", "add", addr+"/32", "dev", "awgb", "src", NEIGHBOR)
                route(addr, "awgb")
            mini.isolation({"lo", "peer1", "awgb"})
        with network(pids[0]):
            ip("addr", "add", "192.0.2.10/30", "dev", "entry")
            ip("route", "add", CLIENT+"/32", "via", "192.0.2.9")
            ip("route", "add", NEIGHBOR+"/32", "via", "192.0.2.9")
            route(NEIGHBOR, "entry")
            forward()
            route(CLIENT, "entry")
            mini.isolation({"lo", "pa0", "entry"})
        with network(router):
            ip("addr", "add", "192.0.2.6/30", "dev", "peer0")
            ip("route", "add", "192.0.2.1/32", "via", "192.0.2.5")
            self.client = tun.engine(stack, engine, "awga", CLIENT+"/32")
            # The lab launcher requires awga at startup. The router contract
            # names the same TUN awg0. UAPI remains at the original socket.
            prior = socket.if_nametoindex("awga")
            ip("link", "set", "awga", "down")
            ip("link", "set", "awga", "name", "awg0")
            ip("link", "set", "awg0", "up")
            check(socket.if_nametoindex("awg0") == prior, "changed tunnel")
            for addr in (ORIGIN, HOST):
                ip("route", "add", addr+"/32", "dev", "awg0", "src", CLIENT)
                route(addr, "awg0")
            self.lan = mini.link(stack, "lan0", "client0", mini.ROUTER, mini.CLIENT, used)
            forward()
            mini.isolation({"lo", "peer0", "awg0", "lan0"})
        with network(self.lan):
            ip("route", "add", ORIGIN+"/32", "via", mini.ROUTER)
            route(ORIGIN, "client0")
        check(len(used) == 9, "overlapping networks")
        self.peers = [str(router), *pids[1:]]
        self.user = [str(self.lan), *pids[1:]]
        self.configure()

    def configure(self):
        profile = self.profile
        key, self.roster = tun.parse(read(self.directory, "router.server"), profile=profile)
        device, self.remote = tun.parse(read(self.directory, "router.client"), CLIENT, profile)
        other, self.second = tun.parse(read(self.directory, "router.neighbor"), NEIGHBOR, profile)
        check(set(self.roster) == set(profile.clients) and self.roster[CLIENT] != self.roster[NEIGHBOR]
              and device != other and self.remote[CLIENT] == self.second[NEIGHBOR], "wrong roster")
        commands = tun.settings(key, profile)+["listen_port=51820"]
        for address, pair in self.roster.items():
            commands += tun.add_peer(pair)+["allowed_ip="+address+"/32"]
        tun.uapi("awg0", commands)
        check(all(val == (0, 0, 0) for val in tun.readback("awg0", self.roster, profile).values()), "warm server")
        self.start = int(time.time())
        tun.uapi("awga", tun.settings(device, profile)+tun.add_peer(self.remote[CLIENT])+
                 ["allowed_ip=0.0.0.0/0", "allowed_ip=::/0", "endpoint="+profile.endpoint,
                  "persistent_keepalive_interval=25"])
        tun.uapi("awgb", tun.settings(other, profile)+tun.add_peer(self.second[NEIGHBOR])+
                 ["allowed_ip=0.0.0.0/0", "allowed_ip=::/0", "endpoint="+profile.endpoint,
                  "persistent_keepalive_interval=25"])
        end = time.monotonic()+4
        while not all(v[0] for v in self.stats()+self.neighbor_stats()):
            check(time.monotonic() < end, "AWG handshake timeout")
            time.sleep(.03)
        with contextlib.ExitStack() as sockets:
            a = mini.endpoint(sockets, self.router, (CLIENT, 0), socket.SOCK_DGRAM)
            b = mini.endpoint(sockets, self.entry, (HOST, 0), socket.SOCK_DGRAM)
            marker = secrets.token_bytes(24)
            a.sendto(marker, b.getsockname())
            check(b.recvfrom(64) == (marker, a.getsockname()), "AWG forward")
            b.sendto(marker, a.getsockname())
            check(a.recvfrom(64) == (marker, b.getsockname()), "AWG reverse")
        self.watch = {}
        for kind in (socket.SOCK_STREAM, socket.SOCK_DGRAM):
            for port in (24011, 24012):
                listener = mini.endpoint(self.stack, self.neighbor, (NEIGHBOR, port), kind)
                if kind == socket.SOCK_STREAM:
                    listener.listen(8)
                self.watch[kind, port] = listener
        self.check_neighbor()
        self.baseline = self.stats()
        check(all(ts >= self.start and rx and tx for ts, rx, tx in self.baseline+self.neighbor_stats()), "cold AWG")
        print("T15 AWG: two fresh handshakes, distinct devices and four live neighbor listeners", flush=True)

    def neighbor_stats(self):
        check(self.other.poll() is None, "neighbor engine exited")
        return (tun.readback("awg0", self.roster, self.profile)[NEIGHBOR],
                tun.readback("awgb", self.second, self.profile)[NEIGHBOR])

    def check_neighbor(self):
        before = self.neighbor_stats()
        with contextlib.ExitStack() as sockets:
            for (kind, port), listener in self.watch.items():
                client = mini.endpoint(sockets, self.entry, (HOST, 0), kind)
                client.connect((NEIGHBOR, port))
                conn = listener
                if kind == socket.SOCK_STREAM:
                    conn, source = listener.accept()
                    sockets.enter_context(conn)
                    check(source == client.getsockname(), "neighbor TCP source")
                    conn.settimeout(.65)
                mini.exchange((client, conn, listener, client.getpeername()))
        for old, new in zip(before, self.neighbor_stats(), strict=True):
            check(new[1] > old[1] and new[2] > old[2], "idle neighbor")

    def stats(self):
        check(self.client.poll() is None and self.server.poll() is None, "engine exited")
        roster = tun.readback("awg0", self.roster, self.profile)
        return roster[CLIENT], tun.readback("awga", self.remote, self.profile)[CLIENT]

    def advanced(self):
        current = self.stats()
        for before, after in zip(self.baseline, current, strict=True):
            check(after[1] > before[1] and after[2] > before[2], "no AWG traffic")
        self.baseline = current

    def install(self, lab, stack):
        self.advanced()
        config, batch, self.revoke, self.until = json.loads(read(self.directory, "owner.plan"))
        check(5 < self.until-time.time() <= 30 and "ext_ip=1.1.1.1\n" in config and
              config.endswith("allow 24011 192.168.10.2/32 24011\nallow 24012 192.168.10.2/32 24012\ndeny 0-65535 0.0.0.0/0 0-65535\n") and
              batch.startswith("create table inet ice_router\n") and "include" not in batch and
              self.revoke.startswith("flush set inet ice_router live_"), "wrong owner mapping")
        with network(self.router):
            check(not mini.call(mini.NFT, "list", "tables").strip(), "dirty router")
            mini.nft(batch)
            with open("/run/router.conf", "x", encoding="ascii") as out:
                out.write(config)
            self.daemon = subprocess.Popen([str(self.work/"miniupnpd"), "-d", "-f", "/run/router.conf",
                                           "-P", "/run/router.pid"], env={"PATH": "/usr/sbin:/usr/bin", "TZ":"UTC"},
                                           stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            self.stack.callback(mini.stop, self.daemon)
            end = time.monotonic()+2
            while not os.path.isfile("/run/router.pid"):
                check(self.daemon.poll() is None and time.monotonic() < end, "miniupnpd startup")
                time.sleep(.02)
            control = mini.description(self.lan, mini.CLIENT)
            check(mini.udp(self.lan, mini.CLIENT, b"\0\0")[8:] == socket.inet_aton("1.1.1.1"), "external IP")
            for port in (24011, 24012):
                mini.mapping(self.lan, 1, port, port, True)
                mini.soap(self.lan, control, port, port)
        witness = UDPAdmissionWitness if os.getenv("ICESLAB_E4_PORT_LIVE_UDP") == "1" else AdmissionWitness
        self.witness = witness(lab, self) if os.getenv("ICESLAB_E4_PORT_SESSION_AFTER") in ("1", "2", "3", "4", "5", "6") else None
        flows = [lab.Path(stack, self.user, 0, i, k, panel=True, upstream=True, routed=True,
                          listener_stack=self.stack if self.live_lan else None)
                 for k in (lab.TCP, lab.UDP) for i in range(2)]
        for flow in flows:
            flow.exchange(flow.client, flow.server)
        if self.witness:
            self.witness.expect(((1, 1),)*3)
            if isinstance(self.witness, UDPAdmissionWitness):
                self.witness.listeners = [flow.listener for flow in flows if flow.kind == lab.UDP]
                check(len(self.witness.listeners) == 2, "missing LAN receivers")
        self.advanced()
        print("T15 owner: two TCP and two UDP round trips through AWG and miniupnpd", flush=True)
        return flows

    def isolation_probe(self, lab, flows, tables):
        # Two negative controls in the disposable exit only. A second
        # public IP must stay local. For a separate set of fresh tuples,
        # simulate a wrong DNAT before the real production forward guard.
        # The test chains only count and translate; none can drop a probe.
        def hits(family, table, chain):
            rows = json.loads(lab.nft("-j", "list", "chain", family, table, chain))["nftables"]
            return [expr["counter"]["packets"] for row in rows
                    for expr in row.get("rule", {}).get("expr", []) if "counter" in expr]

        route(NEIGHBOR, "rsa0")
        route(CLIENT, "rsa0")
        with contextlib.ExitStack() as stack:
            wrong_ip, wrong_peer = "8.8.8.8", "1.1.1.1"
            probes = []
            rules = ["create table ip router_probe",
                     "add chain ip router_probe fault { type nat hook prerouting priority -106; }",
                     "add chain ip router_probe local_check { type filter hook input priority 0; }",
                     "add chain ip router_probe peer_check { type filter hook forward priority -20; }"]
            for target in (wrong_ip, wrong_peer):
                for path in flows:
                    sock = mini.endpoint(stack, path.observer, (ORIGIN, 0), path.kind)
                    port = path.target[1]
                    proto = "tcp" if path.kind == lab.TCP else "udp"
                    match = f"ip saddr {ORIGIN} {proto} sport {sock.getsockname()[1]} {proto} dport {port}"
                    if target == wrong_ip:
                        rules.append(f"add rule ip router_probe local_check {match} ip daddr 10.77.0.12 counter")
                    else:
                        rules.append(f"add rule ip router_probe fault {match} ip daddr 10.77.0.11 counter dnat to {NEIGHBOR}")
                        rules.append(f"add rule ip router_probe peer_check {match} ip daddr {NEIGHBOR} oifname rsa0 counter")
                    probes.append((sock, (target, port)))
            before = {name: lab.counters(table)[1] for name, (table, _) in tables.items()}
            local, = hits("inet", "transit", "incoming")
            check(set(tables) == {"tcp", "udp"}, "unexpected protocol set")
            lab.nft("-f", "-", data=("\n".join(rules)+"\n").encode("ascii"))
            try:
                watch = set(self.watch.values())
                pending = set()
                for path in flows:
                    watch.update((path.listener, path.server, path.client))
                for sock, target in probes:
                    watch.add(sock)
                    if sock.type == lab.TCP:
                        sock.setblocking(False)
                        try:
                            sock.connect(target)
                        except BlockingIOError:
                            pending.add(sock)
                        else:
                            raise RuntimeError("negative TCP connected")
                    else:
                        sock.sendto(secrets.token_bytes(32), target)
                lab.quiet((watch, pending), .65)
                with network(flows[0].observer):
                    check(hits("ip", "neighbor", "fixture") == [2, 2], "missing neighbor NAT")
                for chain in ("local_check", "fault", "peer_check"):
                    counts = hits("ip", "router_probe", chain)
                    check(counts == [1, 1, 1, 1], "missing or repeated "+chain)
                check(hits("inet", "transit", "incoming")[0] == local+4, "neighbor IP forwarded")
                for name, (table, _) in tables.items():
                    check(lab.counters(table)[1] == before[name]+2, "foreign peer not blocked by exit")
            finally:
                lab.nft("delete", "table", "ip", "router_probe")
        self.check_neighbor()
        for path in flows:
            path.exchange(path.client, path.server)
        lab.quiet((list(self.watch.values()), []), .12)
        self.advanced()
        print("T15 isolation: neighboring IP local, wrong DNAT dropped, both AWG peers live", flush=True)

    def lan_checks(self, stack, flows):
        # Independent controls originate at the AWG entry and bypass the
        # disputed exit. The interrupted observer uses a different source.
        check(self.daemon.poll() is None and time.time() < self.until, "inactive LAN mapping")
        check(sorted((int(p.kind), p.target[1]) for p in flows) ==
              [(int(k), port) for k in (socket.SOCK_STREAM, socket.SOCK_DGRAM) for port in (24011, 24012)],
              "incomplete LAN controls")
        self.baseline = self.stats()
        controls = []
        for path in flows:
            client = mini.endpoint(stack, self.entry, (HOST, 0), path.kind)
            client.connect((CLIENT, path.target[1]))
            listener = path.listener
            if path.kind == socket.SOCK_STREAM:
                conn, addr = listener.accept()
                check(addr == client.getsockname(), "control source")
                stack.enter_context(conn)
                conn.settimeout(1)
            else:
                conn = listener
            check(client.getpeername() == (CLIENT, path.target[1]) and
                  conn.getsockname() == (mini.CLIENT, path.target[1]), "unexpected LAN mapping")
            controls.append((client, conn, listener, client.getpeername()))
            mini.exchange(controls[-1])
        self.advanced()
        check(self.daemon.poll() is None and time.time() < self.until, "expired during LAN controls")
        return controls

    def close(self, stack, flows):
        controls = self.lan_checks(stack, flows)
        check(self.daemon.poll() is None and time.time() < self.until, "late router withdrawal")
        with network(self.router):
            mini.nft(self.revoke)
            mini.untrusted(self.lan, mini.CLIENT)
            mini.denied(stack, controls, self.entry)
        self.stats()
        self.check_neighbor()
        print("T15 router: independent held and fresh denial, neighbor still live", flush=True)
        check(self.daemon.poll() is None and time.time() < self.until, "router already expired")
