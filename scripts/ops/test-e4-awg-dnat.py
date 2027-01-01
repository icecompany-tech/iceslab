"""Exercise local, exclusive socket claims and nft DNAT. No actual AWG or GRE."""
import base64
import contextlib
import ctypes
import errno
import json
import os
import re
import secrets
import select
import socket
import struct
import subprocess
import sys
import time

IP = "/usr/sbin/ip"
NFT = "/usr/sbin/nft"
TCP = socket.SOCK_STREAM
UDP = socket.SOCK_DGRAM
NET = "/proc/self/ns/net"


def require(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def nft(*args, data=None):
    proc = subprocess.run([NFT, "-n", *args], input=data, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, timeout=3, env={"TZ": "UTC", "LC_ALL": "C"})
    if proc.returncode:
        # Only print the error class/location. No plans, identifiers or addresses.
        for line in proc.stderr.decode().splitlines()[:6]:
            if ": Error:" in line:
                print(line.split(": Error:")[0], line.split(": Error:")[1].split(":")[0][:85],
                      file=sys.stderr)
        raise RuntimeError("nft command failed")
    return proc.stdout


@contextlib.contextmanager
def network(pid):
    libc = ctypes.CDLL(None, use_errno=True)
    with open(NET, "rb", buffering=0) as router, open(f"/proc/{pid}/ns/net", "rb", buffering=0) as dest:
        require(libc.setns(dest.fileno(), 0x40000000) == 0, "enter test network")
        try:
            yield
        finally:
            require(libc.setns(router.fileno(), 0x40000000) == 0, "restore test network")


def topology(pids):
    uid = open("/proc/self/uid_map").read().split()
    require(os.environ.get("ICESLAB_AWGPORTS_DNAT_SMOKE") == "1" and os.geteuid() == 0 and
            len(uid) == 3 and uid[0] == "0" and int(uid[1]) > 0 and uid[2] == "1", "uid map")
    require(os.stat("/proc/self/ns/user").st_ino != int(os.environ["ICESLAB_AWGPORTS_PARENT_USER"]),
            "parent user")
    nets = {os.stat(NET).st_ino, int(os.environ["ICESLAB_AWGPORTS_PARENT_NET"])}
    require(len(nets) == 2 and len(pids) == 4, "router namespace")

    def check(devices):
        require({name for _, name in socket.if_nameindex()} == devices, "wrong interfaces")
        for family in ("-4", "-6"):
            require(not subprocess.check_output([IP, family, "route", "show", "default"]), "default route")

    check({"lo", "rsa0", "rsb0", "roa0", "rob0", "br0"})
    for pid, iface in zip(pids, ("pa0", "pb0", "oa0", "ob0")):
        require(pid.isdecimal(), "pid")
        with network(pid):
            nets.add(os.stat(NET).st_ino)
            check({"lo", iface})
    require(len(nets) == 6, "namespace reuse")
    require(not nft("list", "tables").strip(), "nonempty initial ruleset")


class Path:
    def __init__(self, stack, pids, owner, offset, kind, public_owner=None, repeat=None, listener_stack=None, panel=False, upstream=False, routed=False):
        self.stack = stack
        self.observer = pids[(0 if repeat else owner)+2]
        self.source = repeat[0] if repeat else ("198.51.100.2", "198.51.100.3")[owner]
        self.initial_port = repeat[1] if repeat else 0
        external = owner if public_owner is None else public_owner
        self.target = (("198.51.100.11", "198.51.100.12")[external], 24011+offset)
        self.private = (("10.77.0.2", "10.77.0.6")[owner], 31011+offset+owner*1000)
        if panel:
            self.target = ("1.1.1.1" if upstream else "10.77.0.11", 24011+offset)
            self.private = ("10.66.66.2", (24011 if os.getenv("ICESLAB_E4_PORT_ROUTER") == "1" else 31011)+offset)
            if routed:
                require(upstream and self.private[1] == self.target[1], "wrong router port")
                self.private = ("192.168.10.2", self.target[1])
        self.kind = kind
        self.routed = routed
        with network(pids[owner]):
            self.listener = self.make(self.private, listener_stack)
            if kind == TCP:
                self.listener.listen(8)
        self.client, self.server = self.connect()
        self.local = self.client.getsockname()
        if not upstream:
            self.exchange(self.client, self.server)

    def make(self, addr, owner=None):
        s = (owner or self.stack).enter_context(socket.socket(socket.AF_INET, self.kind))
        s.settimeout(1)
        s.bind(addr)
        return s

    def dialer(self):
        with network(self.observer):
            port, self.initial_port = self.initial_port, 0
            return self.make((self.source, port))

    def connect(self):
        client = self.dialer()
        client.connect(self.target)
        if self.kind == TCP:
            conn, addr = self.listener.accept()
            self.stack.enter_context(conn)
            conn.settimeout(1)
            require(addr == client.getsockname() and conn.getsockname() == self.private, "peer tuple")
        else:
            conn = self.listener
        return client, conn

    def send(self, client, server):
        incoming, outgoing = secrets.token_bytes(32), secrets.token_bytes(32)
        client.sendall(incoming)
        if self.kind == TCP:
            server.sendall(outgoing)
        else:
            server.sendto(outgoing, client.getsockname())
        return incoming, outgoing

    def exchange(self, client, server):
        if self.routed and self.kind == UDP:
            # The request must cross the tunnel and create the inner DNAT
            # tuple before the LAN application sends its first reply.
            incoming = secrets.token_bytes(32)
            client.sendall(incoming)
            data, source = server.recvfrom(64)
            require(data == incoming and source == client.getsockname(), "LAN UDP source")
            outgoing = secrets.token_bytes(32)
            server.sendto(outgoing, source)
            require(client.recvfrom(64) == (outgoing, self.target), "LAN UDP reply")
            return
        incoming, outgoing = self.send(client, server)
        if self.kind == UDP:
            require(server.recvfrom(64) == (incoming, client.getsockname()), "UDP destination")
            require(client.recvfrom(64) == (outgoing, self.target), "UDP return address")
        else:
            require(client.getpeername() == self.target and server.getpeername() == client.getsockname(),
                    "TCP endpoints")
            for s, expected in ((server, incoming), (client, outgoing)):
                require(s.recv(32, socket.MSG_WAITALL) == expected, "TCP marker")

    def live(self):
        require(self.client.getsockname() == self.local, "reconnected")
        self.exchange(self.client, self.server)
        client, server = self.connect()
        require(client.getsockname() != self.local, "reused source")
        self.exchange(client, server)

    def blocked(self):
        require(self.client.getsockname() == self.local, "changed source")
        self.send(self.client, self.server)
        fresh = self.dialer()
        require(fresh.getsockname() != self.local, "same source")
        if self.kind == TCP:
            fresh.setblocking(False)
            try:
                fresh.connect(self.target)
            except BlockingIOError:
                pass
            else:
                raise RuntimeError("revoked SYN connected")
        else:
            fresh.connect(self.target)
            fresh.sendall(secrets.token_bytes(32))
        return {self.client, self.server, self.listener, fresh}, fresh if self.kind == TCP else None


TABLE = r"ice_port_[0-9a-f]{32}_[1-9][0-9]*"


def rejected(batch, errors=(b"File exists",)):
    late = subprocess.run([NFT, "-f", "-"], input=batch, capture_output=True,
                          timeout=3, env={"TZ": "UTC", "LC_ALL": "C"})
    require(late.returncode == 1 and any(reason in late.stderr for reason in errors),
            "missing expected nft refusal")


def retired(table):
    rows = json.loads(nft("-j", "-a", "list", "table", "ip", table))["nftables"]
    owner, = [row["table"] for row in rows if "table" in row]
    require(owner["name"] == table, "retirement identity")
    require(not any("hook" in row.get("chain", {}) or "rule" in row or
                    (row.get("set", {}).get("name", "").startswith("permit_")
                     and row["set"].get("elem")) for row in rows), "retired hooks or permit")
    return owner["handle"]


def permit(table, active, identity=None, *, lifetime=20):
    rows = json.loads(nft("-j", "-a", "list", "table", "ip", table))["nftables"]
    owner, = [row["table"] for row in rows if "table" in row]
    gate, = [row["set"] for row in rows if re.fullmatch("permit_[0-9a-f]{32}", row.get("set", {}).get("name", ""))]
    require(owner["name"] == gate["table"] == table and gate["flags"] == ["timeout"]
            and gate["type"] == "iface_index", "wrong kernel permit")
    current = (owner["handle"], gate["handle"], socket.if_nametoindex("br0"))
    require(identity is None or identity == current, "replaced table or permit")
    if active:
        item, = gate["elem"]
        elem = item["elem"]
        require(str(elem["val"]) in ("br0", str(current[-1])) and
                0 <= elem["expires"] <= elem["timeout"] <= lifetime, "unexpected timer or uplink")
    else:
        require(not gate.get("elem", []), "permit still present")
    return current


def counters(table):
    rows = json.loads(nft("-j", "list", "table", "ip", table))["nftables"]
    drops = []
    for row in rows:
        if "rule" in row and "drop" in row["rule"]["expr"][-1]:
            drops.append(row["rule"]["expr"][-2]["counter"]["packets"])
    require(len(drops) == 4, "missing drop counters")
    return drops


def quiet(group, seconds):
    watch, syn = group
    require(not any(select.select(list(watch), list(syn), list(watch), max(0, seconds))),
            "late data, EOF or connect")


def denied(paths, tables, survivors=()):
    before = [counters(t) for t in tables]
    watch, syn = set(), set()
    for path in paths:
        sockets, pending = path.blocked()
        watch.update(sockets)
        if pending is not None:
            syn.add(pending)
    for path in survivors:
        path.live()
    quiet((watch, syn), 1.35)
    for prior, table in zip(before, tables):
        # New requests die in INPUT. Old tuples still hit FORWARD after DNAT.
        local, forward, reverse, _ = [x-y for x, y in zip(counters(table), prior)]
        count = len(paths)//2
        require(min(local, forward, reverse) >= count, "missing per-direction denial")
    return watch, syn


def transit_timeouts():
    # Only after topology() verified the new namespace and local links.
    # Shorten idle timeouts here only. Never flush the conntrack table.
    base = "/proc/sys/net/netfilter/nf_conntrack_"

    def count():
        with open(base+"count", encoding="ascii") as f:
            return int(f.read())

    # This router is transit-only. Reject unrelated local traffic before
    # confirmation (including multicast); never bypass tracking on a flow.
    nft("-f", "-", data=b"""create table inet transit
add chain inet transit incoming { type filter hook input priority 10; policy drop; }
add chain inet transit outgoing { type filter hook output priority 10; policy drop; }
add rule inet transit incoming counter drop
add rule inet transit outgoing counter drop
""")
    require(count() == 0, "nonempty router namespace")
    for state in ("tcp_timeout_established", "tcp_timeout_close", "tcp_timeout_time_wait",
                  "udp_timeout", "udp_timeout_stream"):
        with open(base+state, "w", encoding="ascii") as f:
            f.write("5\n")
    return count


def close_streams(paths):
    # End the test senders after proving held denial. Drop retransmits
    # from these test sockets before transferring the public address.
    for p in paths:
        if p.kind == TCP:
            p.client.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
            p.server.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
            p.client.close()
            p.server.close()


def await_empty(count, original, pids, *, idle_since=None):
    # Idle records can survive timeout until a lookup triggers collection.
    # Re-probe exactly the old tuples with the gate CLOSED; no socket
    # may connect. Only the kernel count and agent read-back permit reuse.
    deadline = time.monotonic()+23
    while count() and time.monotonic() < deadline:
        # The router's independent LAN probes can run during the first
        # idle interval. Never refresh a tuple by looking it up too early.
        if idle_since is None:
            time.sleep(6)
        else:
            time.sleep(max(0, idle_since + 6 - time.monotonic()))
            idle_since = None
        print("T15 pending before lookup", count(), flush=True)
        with contextlib.ExitStack() as batch, network(pids[2]):
            sockets, pending = [], []
            for kind, local, target in original:
                s = batch.enter_context(socket.socket(socket.AF_INET, kind))
                s.bind(local)
                sockets.append(s)
                if kind == UDP:
                    s.connect(target)
                    s.send(secrets.token_bytes(32))
                else:
                    s.setblocking(False)
                    try:
                        s.connect(target)
                    except BlockingIOError:
                        pending.append(s)
                    else:
                        raise RuntimeError("old tuple opened")
            quiet((sockets, pending), 0.3)
        print("T15 pending after lookup", count(), flush=True)
    require(count() == 0, "conntrack still busy")


def reuse(stack, pids, read, phase):
    count = transit_timeouts()
    old, original, listeners = [], [], []
    for owner in range(2):
        names, plans, grants = [], [], []
        for _ in range(2):
            verb, name, data = read().split()
            require(verb == "PLAN" and re.fullmatch(TABLE, name) and name not in names, "reuse plan")
            plans.append(base64.b64decode(data, validate=True))
            names.append(name)
        nft("-f", "-", data=b"".join(plans))
        identities = {name: permit(name, False) for name in names}
        phase("prepared")
        for _ in names:
            verb, data = read().split()
            require(verb == "ARM", "reuse grant")
            grants.append(base64.b64decode(data, validate=True))
        nft("-f", "-", data=b"".join(grants))
        for name in names:
            permit(name, True, identities[name], lifetime=48)
        with contextlib.ExitStack() as peers:
            paths = [Path(peers, pids, owner, i, kind, public_owner=0,
                          repeat=original[j][1] if owner else None, listener_stack=stack)
                     for j, (i, kind) in enumerate(((0, TCP), (0, UDP), (1, TCP), (1, UDP)))]
            if owner:
                require([(p.kind, p.local, p.target) for p in paths] == original,
                        "external tuples changed")
            # Same public IP and port numbers. Different private endpoints.
            for action in old:
                rejected(action)
            for path in paths:
                path.exchange(path.client, path.server)
            require(count() == 4, "missing live mappings")
            phase("withdraw")
            for name in names:
                verb, data = read().split()
                require(verb == "CLOSE", "withdraw")
                nft("-f", "-", data=base64.b64decode(data, validate=True))
                permit(name, False, identities[name])
            phase("closed")
            require(read() == "RETAINED" and count() >= 4, "early port reuse")
            denied(paths, names)
            print(f"T15 owner {owner+1}: 4 live mappings, closed gates, release refused", flush=True)
            if owner:
                # All old listeners must still be accepting but have received
                # neither a single SYN completing nor a single UDP payload.
                for sock, kind in zip(listeners, (TCP, UDP, TCP, UDP)):
                    require(sock.fileno() >= 0 and sock.getsockname()[1] in (31011, 31012),
                            "old listener lost")
                    if kind == TCP:
                        require(sock.getsockopt(socket.SOL_SOCKET, socket.SO_ACCEPTCONN), "old TCP closed")
                quiet((listeners, []), 0.35)
                print("T15 reuse: exact original tuples, old listeners live and silent", flush=True)
            listeners = [p.listener for p in paths]
            original = [(p.kind, p.local, p.target) for p in paths]
            close_streams(paths)
        await_empty(count, original, pids)
        phase("drained")
        removals = []
        for name in names:
            verb, data = read().split()
            require(verb == "DRAIN", "drain refusal")
            removals.append(base64.b64decode(data, validate=True))
            permit(name, False, identities[name])
        require(count() == 0, "mapping reappeared before hook removal")
        nft("-f", "-", data=b"".join(removals))
        for command in removals:
            rejected(command, (b"File exists", b"No such file", b"does not exist"))
        for name in names:
            require(retired(name) == identities[name][0], "wrong retired table")
        require(count() == 0, "flow during cleanup")
        old = plans+grants
        print("T15 conntrack zero confirmed, hooks removed, tombstones retained", flush=True)
        phase("removed")


def guarded_gate(generation, batches, *, stale=False, drain=False):
    # NETLINK_NETFILTER, only for the fixed gate and cleanup operations in this
    # isolated fixture. NFNL_BATCH_GENID makes a stale write fail in-kernel.
    require(0 < generation < 2**32, "invalid generation")

    def attr(kind, value):
        return struct.pack("=HH", len(value)+4, kind)+value+b"\0"*(-len(value) % 4)

    def name(kind, value):
        return attr(kind, value.encode("ascii")+b"\0")

    seq = 0
    pending = set()

    def message(kind, flags, attrs, *, control=False):
        nonlocal seq
        seq += 1
        if flags & 4:
            pending.add(seq)
        resource = struct.pack("!BBH", 0 if control else socket.AF_INET, 0, 10 if control else 0)
        return struct.pack("=IHHII", 20+len(attrs), kind, 1 | flags, seq, 0)+resource+attrs

    packet = message(16, 0, attr(1, struct.pack("!I", generation)), control=True)
    for batch in batches:
        lines = batch.decode("ascii").splitlines()
        while lines:
            if drain:
                m = re.fullmatch(r"create chain ip ("+TABLE+r") (drained_[0-9a-f]{32})", lines.pop(0))
                require(m, "drain marker")
                table = m[1]
                owner = name(1, table)
                packet += message(0xa03, 0x604, owner+name(3, m[2]))
                witness = re.fullmatch(r"delete chain ip "+table+r" (withdrawn_[0-9a-f]{32})", lines.pop(0))
                require(witness, "missing witness")
                packet += message(0xa05, 4, owner+name(3, witness[1]))
                for chain in ("publish", "local_guard", "forwarded", "translated"):
                    require(lines.pop(0) == "delete chain ip "+table+" "+chain, "wrong removal")
                    packet += message(0xa08, 4, owner+name(2, chain))
                    packet += message(0xa05, 4, owner+name(3, chain))
                continue
            m = re.fullmatch(r"(create|add) chain ip ("+TABLE+r") activated", lines.pop(0))
            require(m, "lifecycle marker")
            create, table = m.groups()
            owner = name(1, table)
            packet += message(0xa03, 0x404 | (0x200 if create == "create" else 0), owner+name(3, "activated"))
            if create == "create":
                gate = re.fullmatch(r"add element ip "+table+r" (permit_[a-f0-9]{32}) \{ (\d+) timeout (\d+)ms \}", lines.pop(0))
                require(gate and int(gate[2]) == socket.if_nametoindex("br0") and
                        0 < int(gate[3]) <= 45000, "invalid activation")
                key = attr(0x8001, attr(1, struct.pack("=I", int(gate[2]))))
                element = attr(0x8001, key+attr(4, struct.pack("!Q", int(gate[3]))))
                packet += message(0xa0c, 0x404, owner+name(2, gate[1])+attr(0x8003, element))
            else:
                gate = re.fullmatch(r"flush set ip "+table+r" permit_([a-f0-9]{32})", lines.pop(0))
                require(gate and lines.pop(0) == "add chain ip "+table+" withdrawn_"+gate[1], "invalid closure")
                packet += message(0xa0e, 4, owner+name(2, "permit_"+gate[1]))
                packet += message(0xa03, 0x404, owner+name(3, "withdrawn_"+gate[1]))
    require(pending, "empty batch")
    packet += message(17, 0, b"", control=True)
    with socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, 12) as channel:
        channel.settimeout(2)
        channel.sendto(packet, (0, 0))
        while pending:
            reply, peer = channel.recvfrom(65536)
            require(peer == (0, 0), "non-kernel reply")
            while reply:
                size, kind, _, ack, _, status = struct.unpack_from("=IHHIIi", reply)
                require(20 <= size <= len(reply) and kind == 2, "unexpected reply")
                if stale and ack == 1 and status == -85:  # ERESTART
                    return
                require(not stale and status == 0 and ack in pending, "transaction status "+str(status))
                pending.remove(ack)
                reply = reply[(size+3) & ~3:]


def handover(stack, pids, install, restore, transaction, receipt, count):
    require(count() == 0, "unexpected mapping after ARM ordering")
    kinds = ((0, TCP), (0, UDP), (1, TCP), (1, UDP))
    _, _, crash, digest, plans, stamps, arms = install("a")
    with contextlib.ExitStack() as peers:
        a = [Path(peers, pids, 0, i, kind, listener_stack=stack) for i, kind in kinds]
        original = [(path.kind, path.local, path.target) for path in a]
        listeners = [path.listener for path in a]
        require(count() == 4, "missing original mappings")
        crash(True)
        for path in a:
            path.exchange(path.client, path.server)
        receipt("pending")
        for path in a:
            path.exchange(path.client, path.server)
        read, _, crash_close = restore("restore", digest)
        action, gen, data = read().split()
        require(action == "CLOSE", "missing withdrawal")
        guarded_gate(int(gen), [base64.b64decode(data, validate=True)])
        crash_close(True)
        for name in plans:
            permit(name, False, stamps[name])
        # Nobody holds the original sockets after SIGKILL. A conflicting
        # last UDP port must roll back every earlier TCP and UDP bind.
        with socket.socket(socket.AF_INET, UDP) as conflict:
            conflict.bind(("198.51.100.11", 24012))
            read, _, finish = restore("conflict", digest)
            require(read() == "CONFLICT", "conflicting port accepted")
            finish()
            for kind, _, addr in original[:-1]:
                with socket.socket(socket.AF_INET, kind) as probe:
                    probe.bind(addr)
        read, phase, finish = restore("drain", digest)
        require(read() == "RETAINED" and count() >= 4, "early cleanup")
        for kind, _, addr in original:
            with socket.socket(socket.AF_INET, kind) as probe:
                try:
                    probe.bind(addr)
                except OSError as exc:
                    require(exc.errno == errno.EADDRINUSE, "wrong bind denial")
                else:
                    raise RuntimeError("unheld cleanup range")
        denied(a, list(plans))
        print("T15 recovered closed ports: conflict rolled back, 4 held, old and new denied", flush=True)
        close_streams(a)
    await_empty(count, original, pids)
    phase("drained")
    action, gen, data = read().split()
    require(action == "DRAIN" and count() == 0, "unexpected cleanup")
    removal = base64.b64decode(data, validate=True)
    guarded_gate(int(gen), [removal], drain=True)
    # Lose the cleanup ACK itself, after the kernel consumed both witnesses.
    finish(True)
    for name in plans:
        require(retired(name) == stamps[name][0], "wrong tombstone")
        permit(name, False, stamps[name])
    guarded_gate(int(gen), [removal], stale=True, drain=True)
    # Keep the original table, gate, and every other chain unchanged.
    # A generic or mismatched marker cannot prove our own cleanup.
    table = next(iter(plans))
    marker = removal.decode("ascii").splitlines()[0].split()[-1]
    require(re.fullmatch("drained_[a-f0-9]{32}", marker), "missing attempt")
    forged = "drained_"+secrets.token_hex(16)
    require(forged != marker, "colliding control")
    nft("rename", "chain", "ip", table, marker, forged)
    permit(table, False, stamps[table])
    read, _, finish = restore("fabricated", digest)
    require(read() == "REFUSED", "foreign cleanup marker accepted")
    finish()
    receipt("forged")
    nft("rename", "chain", "ip", table, forged, marker)
    print("T15 cleanup attempt mismatch rejected on original handles", flush=True)
    read, _, finish = restore("readback", digest)
    require(read() == "CLEAN" and count() == 0, "unconfirmed cleanup")
    finish()
    print("T15 removal ACK lost: fresh pair confirmed tombstones, no reapply", flush=True)
    receipt("confirmed", marker[8:])
    require(count() == 0, "receipt changed conntrack")
    read, phase, finish, _, current, live, _ = install("successor")
    require(set(plans).isdisjoint(current), "reused reservation")
    for old in list(plans.values())+arms:
        rejected(old)
    b = [Path(stack, pids, 1, i, kind, public_owner=0, repeat=original[j][1])
         for j, (i, kind) in enumerate(kinds)]
    require([(path.kind, path.local, path.target) for path in b] == original, "changed tuples")
    for path in b:
        path.live()
    for listener, (_, kind) in zip(listeners, kinds):
        require(listener.fileno() >= 0 and listener.getsockname()[1] in (31011, 31012), "lost peer")
        if kind == TCP:
            require(listener.getsockopt(socket.SOL_SOCKET, socket.SO_ACCEPTCONN), "old TCP closed")
    quiet((listeners, []), 0.4)
    phase("exit")
    nft("-f", "-", data=b"".join(transaction(read, "CLOSE") for _ in current))
    phase("closed")
    finish()
    for name in current:
        permit(name, False, live[name])
    quiet((listeners, []), 0.2)
    print("T15 crash handover: 4 original tuples and fresh TCP/UDP to B only", flush=True)


def recover(binary, pids, stack, panel_count):
    # In restart mode only synthetic authority IDs survive in the observer.
    # A's intent digest travels directly over a private child-to-child socket.
    transfer = os.environ.get("ICESLAB_DNAT_MODE") == "handover"
    restart = transfer or os.environ.get("ICESLAB_DNAT_MODE") == "restart"
    panel = transfer and bool(os.environ.get("ICESLAB_E4_PORT_BRIDGE"))
    authority = ",".join(secrets.token_hex(16) for _ in range(5))
    if transfer:
        root = os.path.dirname(binary)
        for name in ("controller", "agent"):
            os.mkdir(os.path.join(root, name), 0o700)
        # Independent fixture inputs for the writer and HTTP client. Never
        # transfer the controller's anchor or the agent's journal contents.
        inputs = ",".join([*(secrets.token_hex(16) for _ in range(8)), str(int(time.time())+45)])

    def receipt(stage, attempt=""):
        test = "TestAWGPortKernelReceipt"
        env = dict(os.environ, ICESLAB_DNAT_AUTHORITY=authority, ICESLAB_DNAT_INPUTS=inputs,
                   ICESLAB_DNAT_HTTP=stage, ICESLAB_DNAT_ATTEMPT=attempt,
                   GORACE="atexit_sleep_ms=0")
        run = subprocess.run([os.path.join(root, "server.test"), "-test.run", "^"+test+"$",
                              "-test.v", "-test.count=1", "-test.timeout=18s"],
                             stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                             timeout=22, env=env, check=False)
        lines = run.stdout.splitlines()
        if not (run.returncode == 0 and len(lines) == 3 and lines[0] == "=== RUN   "+test and
                re.fullmatch(r"--- PASS: "+test+r" \([0-9.]+s\)", lines[1]) and lines[2] == "PASS"):
            where = re.findall(r"awg_port_kernel_linux_test\.go:[0-9]+", run.stdout)
            raise RuntimeError("receipt "+stage+" "+",".join(where))
        print("T15 kernel mTLS TCP/UDP "+stage, flush=True)


    successor = ",".join([secrets.token_hex(16), *authority.split(",")[1:3],
                          secrets.token_hex(16), secrets.token_hex(16)])

    def launch(role, expected="", channel=None):
        scope = successor if role in ("nextpin", "successor") else authority
        env = dict(os.environ, ICESLAB_DNAT_ROLE=role, ICESLAB_DNAT_AUTHORITY=scope)
        env.pop("ICESLAB_DNAT_CHANNEL", None)
        env.pop("ICESLAB_DNAT_EXPECTED", None)
        env.pop("ICESLAB_DNAT_INPUTS", None)
        if panel:
            env.pop("ICESLAB_DNAT_AUTHORITY", None)
            env["GORACE"] = "atexit_sleep_ms=0"
        elif transfer and role == "a":
            env["ICESLAB_DNAT_INPUTS"] = inputs
        if expected:
            require(not restart, "supervisor supplied recovery digest")
            env["ICESLAB_DNAT_EXPECTED"] = expected
        descriptors = ()
        if channel is not None:
            descriptors = (channel.fileno(),)
            env["ICESLAB_DNAT_CHANNEL"] = str(descriptors[0])
        child = subprocess.Popen([binary, "-test.run", "^TestAWGPortDNATIsolated$", "-test.v",
                                  "-test.count=1", "-test.timeout=52s"], stdin=subprocess.PIPE,
                                 stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                                 env=env, pass_fds=descriptors)

        def stop():
            if child.poll() is None:
                child.kill()
            child.wait(timeout=3)

        stack.callback(stop)

        def read():
            line = child.stdout.readline().rstrip()
            require(line and not line.startswith(("--- SKIP", "--- FAIL")), "helper failed: "+role)
            return line

        def phase(name):
            child.stdin.write(name+"\n")
            child.stdin.flush()

        def finish(crash=False):
            if crash:
                require(child.poll() is None, "premature exit")
                child.kill()
                require(child.wait(timeout=3) == -9 and not child.stdout.read(), "missing SIGKILL")
            else:
                require(re.fullmatch(r"--- PASS: TestAWGPortDNATIsolated \([0-9.]+s\)", read()) and
                        read() == "PASS" and child.wait(timeout=3) == 0 and not child.stdout.read(), "helper status")

        require(read() == "=== RUN   TestAWGPortDNATIsolated", "wrong helper")
        return read, phase, finish

    def paired(role, control_role):
        left, right = socket.socketpair()
        with left, right:
            control_read, control_phase, control_finish = launch(control_role, channel=left)
            read, phase, finish = launch(role, channel=right)

        def result(crash=False):
            require(control_read() == "CONTROL "+control_role, "controller status")
            finish(crash)
            if not crash:
                control_phase("done")
            control_finish(crash)

        return read, phase, result

    def restore(role, digest):
        if restart:
            require(digest is None, "agent digest escaped")
            return paired(role, "lookup")
        return launch(role, digest)

    def transaction(read, label):
        action, payload = read().split()
        require(action == label, "wrong transaction")
        return base64.b64decode(payload, validate=True)

    def install(role):
        linked = restart and role in ("a", "rejected", "successor")
        control_role = {"rejected": "refuse", "successor": "nextpin"}.get(role, "pin")
        read, phase, finish = paired(role, control_role) if linked else launch(role)
        if panel:
            stage = read()
            if not stage.startswith("PREPARED "):
                raise RuntimeError("node preparation "+",".join(re.findall(r"recovery_lab_linux_test\.go:[0-9]+", stage)))
            name = stage.split()[1]
            require(linked and stage == "PREPARED "+name and re.fullmatch(TABLE, name), "wrong node preparation")
            plans = {name: None}
        else:
            raw = transaction(read, "PREPARE")
            chunks = raw.split(b"create table ip ")
            require(len(chunks) == 3 and not chunks[0], "wrong publication count")
            plans = {}
            for chunk in chunks[1:]:
                name = chunk.splitlines()[0].decode("ascii")
                require(re.fullmatch(TABLE, name) and name not in plans, "plan identity")
                plans[name] = b"create table ip "+chunk
            nft("-f", "-", data=raw)
        stamps = {name: permit(name, False) for name in plans}
        if panel and os.environ.get("ICESLAB_DNAT_PROTO") == "race":
            phase("prepared")
            result = read()
            if result != "REFUSED":
                where = re.findall(r"(?:controller|recovery|panel)_lab_linux_test\.go:[0-9]+", result)
                bridge = os.environ["ICESLAB_E4_PORT_BRIDGE"]
                stages = tuple(os.path.isfile(os.path.join(bridge, "race."+suffix))
                               for suffix in ("intent", "prepared", "refused"))
                raise RuntimeError("missing stale pin refusal "+",".join(where)+" stages="+str(stages))
            finish()
            for name in plans:
                permit(name, False, stamps[name])
            return
        if role in ("spoof", "rejected"):
            if role == "spoof":
                table = next(iter(plans))
                nft("-f", "-", data=("flush map ip "+table+" targets\n").encode())
            phase("prepared")
            require(read() == "REFUSED", "untrusted activation")
            for name in plans:
                permit(name, False, stamps[name])
            finish()
            nft("-f", "-", data="".join("delete table ip "+t+"\n" for t in plans).encode())
            return
        phase("prepared")
        if panel:
            result = read()
            if result != "ARMED":
                raise RuntimeError("node activation "+",".join(re.findall(r"recovery_lab_linux_test\.go:[0-9]+", result)))
            permit(name, True, stamps[name], lifetime=30)
            return read, phase, finish, None, plans, stamps, []
        if linked:
            action, generation = read().split()
            require(action == "PINNED", "unconfirmed controller")
            expected = None
        else:
            action, expected, generation = read().split()
            require(action == "INTENT" and re.fullmatch("[0-9a-f]{64}", expected), "missing intent")
        arms = [transaction(read, "ARM") for _ in plans]
        guarded_gate(int(generation), arms)
        for name in plans:
            permit(name, True, stamps[name], lifetime=45)
        return read, phase, finish, expected, plans, stamps, arms

    if panel:
        import runpy
        lab = runpy.run_path(os.path.join(root, "port_lab.py"))
        lab["exchange"](sys.modules[__name__], root, stack, pids, install, restore, panel_count)
        return
    if transfer:
        count = transit_timeouts()
        read, _, finish = launch("arm-order")
        result = read()
        if result != "ARM-ORDER-CHECKED":
            raise RuntimeError("ARM order "+",".join(re.findall(r"(?:activate|recovery)_lab_linux_test\.go:[0-9]+", result)))
        finish()
        print("T15 ARM: lost result closed, pending recovery idempotent, preemptive close, duplicate and replacement refused, live owner released after close", flush=True)
        handover(stack, pids, install, restore, transaction, receipt, count)
        return
    install("spoof")
    print("T15 changed destination map rejected before checkpoint", flush=True)
    if restart:
        install("rejected")
        print("T15 changed reservation refused before activation, both gates empty", flush=True)
    _, _, crash_a, digest, plans, stamps, arms = install("a")
    read_b, phase_b, finish_b, _, neighbor, b_stamps, _ = install("b")
    a = [Path(stack, pids, 0, i, kind) for i in (0, 1) for kind in (TCP, UDP)]
    b = [Path(stack, pids, 1, 0, kind) for kind in (TCP, UDP)]
    for path in a+b:
        path.live()
    crash_a(True)
    for name in plans:
        permit(name, True, stamps[name], lifetime=45)
    for path in a+b:
        path.live()
    print("T15 crash before ACK: held and fresh TCP/UDP still live for A and B", flush=True)
    if restart:
        anchor = os.path.join(os.path.dirname(binary), "controller", "anchor")
        for fault in ("missing", "stale"):
            if fault == "missing":
                os.rename(anchor, anchor+".held")
            read, _, finish = paired("untrusted", fault)
            require(read() == "REFUSED", "adopted stale or missing controller state")
            finish()
            if fault == "missing":
                os.rename(anchor+".held", anchor)
            for name in plans:
                permit(name, True, stamps[name], lifetime=45)
            for path in a+b:
                path.live()
        print("T15 both processes killed: missing and stale authority refused, A and B still live", flush=True)
    read, _, crash_close = restore("restore", digest)
    action, gen, data = read().split()
    require(action == "CLOSE", "expected closure")
    close = base64.b64decode(data, validate=True)
    guarded_gate(int(gen), [close])
    crash_close(True)
    for name in plans:
        permit(name, False, stamps[name])
    blocked = denied(a, list(plans), b)
    read, _, finish = restore("confirm", digest)
    require(read() == "CONFIRMED", "missing readback")
    finish()
    for name, arm in zip(plans, arms):
        rejected(plans[name])
        rejected(arm)
        permit(name, False, stamps[name])
    for name in neighbor:
        permit(name, True, b_stamps[name], lifetime=45)
    for path in b:
        path.live()
    quiet(blocked, 0.25)
    print("T15 crash after withdrawal: A denied, retry read-only, B unchanged", flush=True)
    # Negative control in the disposable router only. Replace the exact
    # table atomically with the same instance but no lifecycle chains.
    # A blind withdrawal would leave a visible marker on the replacement.
    replaced = next(iter(plans))
    nft("-f", "-", data=("delete table ip "+replaced+"\n").encode()+plans[replaced])
    changed = permit(replaced, False)
    require(changed[0] != stamps[replaced][0], "no replacement")
    guarded_gate(int(gen), [close], stale=True)
    read, _, finish = restore("foreign", digest)
    require(read() == "REFUSED", "replacement accepted")
    finish()
    permit(replaced, False, changed)
    rows = json.loads(nft("-j", "list", "table", "ip", replaced))["nftables"]
    require({r["chain"]["name"] for r in rows if "chain" in r} ==
            {"publish", "local_guard", "forwarded", "translated"}, "foreign chain mutation")
    print("T15 kernel rejected stale generation, replacement untouched", flush=True)
    quiet(blocked, 0.25)
    for path in b:
        path.live()
    phase_b("exit")
    nft("-f", "-", data=b"".join(transaction(read_b, "CLOSE") for _ in neighbor))
    phase_b("closed")
    finish_b()
    print("T15 recovery: same-name replacement rejected, neighbor cleanup verified", flush=True)


def run(binary, pids, stack):
    topology(pids)
    # Block local input/output before the first conntrack rule. Otherwise
    # background traffic during observer setup can invalidate the empty lab.
    panel = os.environ.get("ICESLAB_DNAT_MODE") == "handover" and os.environ.get("ICESLAB_E4_PORT_BRIDGE")
    panel_count = transit_timeouts() if panel else None
    # Lab-only default deny. Ordinary forwarding must never make a direct
    # request to a private endpoint look like a successful translation.
    nft("-f", "-", data=b"""create table ip boundary
add chain ip boundary forward_guard { type filter hook forward priority 0; policy drop; }
add rule ip boundary forward_guard ct status dnat accept
""")
    if os.environ.get("ICESLAB_DNAT_MODE") in ("recover", "restart", "handover"):
        recover(binary, pids, stack, panel_count)
        return
    child = subprocess.Popen([binary, "-test.run", "^TestAWGPortDNATIsolated$", "-test.v",
                              "-test.count=1", "-test.timeout=55s"], stdin=subprocess.PIPE,
                             stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)

    def stop():
        if child.poll() is None:
            child.kill()
        child.wait(timeout=2)

    stack.callback(stop)

    def read():
        line = child.stdout.readline().rstrip()
        require(line and not line.startswith(("--- SKIP", "--- FAIL")), "claim helper failed")
        return line

    def phase(name):
        child.stdin.write(name+"\n")
        child.stdin.flush()

    require(read() == "=== RUN   TestAWGPortDNATIsolated", "wrong helper")
    if os.environ.get("ICESLAB_DNAT_MODE") == "reuse":
        reuse(stack, pids, read, phase)
        require(re.fullmatch(r"--- PASS: TestAWGPortDNATIsolated \([0-9.]+s\)", read()) and
                read() == "PASS" and child.wait(timeout=2) == 0 and not child.stdout.read(), "reuse helper")
        print("T15 reuse: new peer confirmed on both ports and transports", flush=True)
        return
    prior = []
    missing = (b"No such file or directory", b"No such file", b"does not exist")
    for installed in (False, False, True, True):
        prefix, table, cutoff, plan, arm, cancel = read().split()
        require(prefix == "PRIOR" and re.fullmatch(TABLE, table), "old reservation")
        plan, arm, cancel = (base64.b64decode(x, validate=True) for x in (plan, arm, cancel))
        if installed:
            nft("-f", "-", data=plan)
            permit(table, False)
        phase("invalidate")
        require(read() == "BLOCKED", "stale authority or early release")
        nft("-f", "-", data=cancel)
        handle = retired(table)
        rejected(plan)
        rejected(arm, (b"File exists",) if installed else missing)
        require(time.time() < int(cutoff) and retired(table) == handle, "stale control")
        prior.append((table, handle, plan, arm, int(cutoff), installed))
        phase("retired")
    print("T15 early cancellation: before and after preparation, no live hooks", flush=True)
    names, deadlines, batch = [], [], b""
    for _ in range(4):
        prefix, name, deadline, plan = read().split()
        require(prefix == "PLAN" and re.fullmatch(TABLE, name)
                and name not in names, "unexpected plan")
        names.append(name)
        deadlines.append(int(deadline))
        batch += base64.b64decode(plan, validate=True)
    require(deadlines[0] == deadlines[1] > deadlines[2] == deadlines[3], "wrong deadlines")
    nft("-f", "-", data=batch)
    identities = {name: permit(name, False) for name in names}
    phase("prepared")
    opens, closes, cancels, foreign_closes = [], [], [], []
    for name in names:
        action, grant, cancel, wrong, stale = read().split()
        require(action == "ARM", "missing authorization")
        opens.append(base64.b64decode(grant, validate=True))
        cancels.append(base64.b64decode(cancel, validate=True))
        foreign_closes.append(base64.b64decode(stale, validate=True))
        rejected(base64.b64decode(wrong, validate=True), missing)
        permit(name, False, identities[name])
    nft("-f", "-", data=b"".join(opens))
    for i, name in enumerate(names):
        rejected(cancels[i])
        rejected(foreign_closes[i], missing)
        permit(name, True, identities[name])
    a = [Path(stack, pids, 0, i, kind) for i in (0, 1) for kind in (TCP, UDP)]
    b = [Path(stack, pids, 1, 0, kind) for kind in (TCP, UDP)]
    for table, handle, plan, arm, cutoff, installed in prior:
        rejected(plan)
        rejected(arm, (b"File exists",) if installed else missing)
        require(retired(table) == handle and time.time() < cutoff, "stale replay after reuse")
        for path in b:
            path.live()
    print("T15 replay: same IP and port under B, old owner refused", flush=True)
    for path in a+b:
        path.live()
    print("T15 active: A=4 B=2 held and fresh bidirectional paths", flush=True)
    # Negative control. No NAT rules remain for A, yet conntrack still
    # translates all its old TCP and UDP tuples on this live kernel.
    nft("-f", "-", data="".join(f"flush chain ip {t} publish\n" for t in names[:2]).encode())
    for path in a+b:
        path.exchange(path.client, path.server)
    print("T15 NAT-only removal: A=4 mappings still live", flush=True)
    # Restore both publishing chains before revocation. Denial must not
    # depend on the earlier NAT-only control.
    restored = [line for line in batch.splitlines(keepends=True)
                if any(line.startswith(f"add rule ip {t} publish ".encode()) for t in names[:2])]
    require(len(restored) == 2, "missing original rules")
    nft("-f", "-", data=b"".join(restored))
    for path in a:
        path.live()
    phase("cancel")
    for name in names[:2]:
        action, deny = read().split()
        require(action == "CLOSE", "expected cancellation")
        closes.append(base64.b64decode(deny, validate=True))
        permit(name, True, identities[name])
    phase("before-close")
    require(read() == "PINNED", "socket freed with live permit")
    revoke = b"".join(closes)
    nft("-f", "-", data=revoke)
    nft("-f", "-", data=revoke)
    for grant in opens[:2]:
        rejected(grant)
    for i, name in enumerate(names):
        permit(name, i >= 2, identities[name])
    closed = denied(a, names[:2], b)
    phase("closed")
    require(read() == "HELD", "lost claim")
    print("T15 withdrawal: A denied both ways and fresh, B live", flush=True)
    require(2 < deadlines[2]-time.time() < 13, "expiry window")
    quiet(closed, deadlines[2]-time.time()-1.5)
    for name in names[2:]:
        permit(name, True, identities[name])
    for path in b:
        path.live()
    require(time.time() < deadlines[2], "late positive control")
    quiet(closed, deadlines[2]-time.time()+0.5)
    for name in names:
        permit(name, False, identities[name])
    denied(b, names[2:])
    # Retain the original sockets throughout B's expiry. A second send()
    # could sit behind unacknowledged data and never reach the router.
    quiet(closed, 0.25)
    phase("expired")
    require(re.fullmatch(r"--- PASS: TestAWGPortDNATIsolated \([0-9.]+s\)", read()) and
            read() == "PASS" and child.wait(timeout=2) == 0 and not child.stdout.read(), "helper status")
    print("T15 expiry: B denied both ways and fresh, A still denied", flush=True)


if __name__ == "__main__":
    with contextlib.ExitStack() as cleanup:
        run(sys.argv[1], sys.argv[2:], cleanup)
