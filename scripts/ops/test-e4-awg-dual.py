"""Private three-client test, entered only after the shared TUN runner's guards."""
import contextlib
import errno
import json
import os
from pathlib import Path
import re
import select
import runpy
import socket
import subprocess
import time

SINK = "198.51.100.2"
A, B, C = ADDRESSES = ("10.66.66.2", "10.77.77.2", "10.66.66.3")
NAMES = ("awga", "awgb", "awgc")
AB = os.environ.get("ICESLAB_E4_AWG_AB") == "1"
if AB:
    A, B = ADDRESSES = ("10.66.66.2", "10.66.66.3")
    NAMES = ("awga", "awgb")


def require(condition):
    if not condition:
        raise ValueError()


def topology(t, stack, work, pids, fds, profiles):
    ip = t.ip
    t.links({"lo"})
    for fd in fds:
        with t.net(fd):
            t.links({"lo"})
    ip("addr", "add", "192.0.2.1/32", "dev", "lo")
    engines = [t.engine(stack, work / "engine", p.iface, p.host + "/24", p) for p in profiles]
    for i, (name, addr) in enumerate(zip(NAMES, ADDRESSES, strict=True)):
        p = profiles[i % len(profiles)]
        out, peer = f"out{i}", f"peer{i}"
        gateway, outer = f"192.0.2.{5 + 4*i}", f"192.0.2.{6 + 4*i}"
        ip("link", "add", out, "type", "veth", "peer", "name", peer)
        ip("link", "set", peer, "netns", str(pids[i]))
        ip("addr", "add", gateway + "/30", "dev", out)
        ip("link", "set", out, "up")
        ip("route", "add", outer + "/32", "dev", out, "src", "192.0.2.1")
        with t.net(fds[i]):
            ip("link", "set", "lo", "up")
            ip("addr", "add", outer + "/30", "dev", peer)
            ip("link", "set", peer, "up")
            ip("route", "add", "192.0.2.1/32", "via", gateway)
            engines.append(t.engine(stack, work / "engine", name, addr + "/32", p))
            ip("route", "add", SINK + "/32", "dev", name, "src", addr)
            t.links({"lo", peer, name})
            require(json.loads(ip("-j", "route", "get", SINK))[0]["dev"] == name)
        require(json.loads(ip("-j", "route", "get", addr))[0]["dev"] == p.iface)
    if AB:
        lab = runpy.run_path(str(Path(__file__).with_name("test-e4-awg-ab.py")))
        lab["connect_exit"](t, pids, fds)
    else:
        ip("link", "add", "obs0", "type", "veth", "peer", "name", "sink0")
        ip("link", "set", "sink0", "netns", str(pids[-1]))
        ip("addr", "add", "198.51.100.1/30", "dev", "obs0")
        ip("link", "set", "obs0", "up")
        with t.net(fds[-1]):
            ip("link", "set", "lo", "up")
            ip("addr", "add", SINK + "/30", "dev", "sink0")
            ip("link", "set", "sink0", "up")
            ip("route", "add", "10.77.0.0/24", "via", "198.51.100.1")
            t.links({"lo", "sink0"})
    t.links({"lo", "out0", "out1", "obs0", "awg0"} if AB else
            {"lo", "out0", "out1", "out2", "obs0", "awg0", "awg3"})
    Path("/proc/sys/net/ipv4/ip_forward").write_text("1\n")
    return engines


def mirror(t, path, expected, first, link=None):
    # AB uses the exit agent's kernel SNAT for the buyer. Only ordinary
    # translation and the older dual fixture are installed by the runner.
    actual = expected
    if path is not None:
        t.private(path)
        require(path.stat().st_size <= 512)
        actual = json.loads(path.read_bytes())
        require(actual == expected)
    else:
        require(AB and first and link)
    # Keep the same NAT hooks and conntrack observer through the empty
    # policy. Removing the last NAT table can lose the established return
    # mapping before the final deny probe reaches the AWG egress filter.
    if first:
        rules = ["create table ip dual_observer",
                 "add chain ip dual_observer out { type nat hook postrouting priority srcnat; }",
                 "add chain ip dual_observer replies { type filter hook forward priority filter; }"]
        if link:
            rules.extend(["add chain ip dual_observer incoming { type filter hook forward priority -20; }",
                          f'add rule ip dual_observer incoming iifname "uplink" ip daddr {A} '
                          'udp length 265 ct state established counter'])
        for addr in ADDRESSES:
            origin = "uplink" if link else "obs0"
            rules.append(f'add rule ip dual_observer replies iifname "{origin}" ip daddr {addr} '
                         'udp length 265 ct state established counter')
    else:
        rules = ["flush chain ip dual_observer out"]
    for src, dest in actual.items():
        if link:
            if src == A:
                require(dest == "10.77.0.11")
                continue
            require(src == B and dest == "198.51.100.1")
            rules.append(f'add rule ip dual_observer out iifname "plain0" oifname "uplink" ip saddr {B} snat to {dest}')
        else:
            rules.append(f'add rule ip dual_observer out oifname "obs0" ip saddr {src} snat to {dest}')
    subprocess.run(["/usr/sbin/nft", "-f", "-"], input=("\n".join(rules)+"\n").encode("ascii"),
                   check=True, timeout=2, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def clients(t, bridge, profiles):
    installed = {}
    for i, addr in enumerate(ADDRESSES):
        profile = profiles[i % len(profiles)]
        path = bridge / ("abc"[i] + ".conf")
        t.private(path)
        require(path.stat().st_size <= 16384)
        secret, remote = t.parse(path.read_bytes(), addr, profile)
        t.uapi(NAMES[i], t.settings(secret, profile) + t.add_peer(remote[addr]) +
               ["allowed_ip=0.0.0.0/0", "allowed_ip=::/0", "endpoint=" + profile.endpoint,
                "persistent_keepalive_interval=25"])
        installed[addr] = remote
    if AB:
        require(installed[A][A] == installed[B][B])
    else:
        require(installed[A][A] == installed[C][C] != installed[B][B])
    return installed


def counters(t, profiles, servers, installed):
    result = {}
    for profile, (_, peers) in zip(profiles, servers, strict=True):
        current = t.readback(profile.iface, peers, profile)
        for addr in current:
            local = t.readback(NAMES[ADDRESSES.index(addr)], installed[addr], profile)[addr]
            result[addr] = current[addr], local
    return result


def bound(t, stack, fd, addr, kind, name):
    with t.net(fd):
        sock = stack.enter_context(socket.socket(socket.AF_INET, kind))
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, name.encode("ascii") + b"\0")
        sock.bind((addr, 0))
        sock.settimeout(2)
        return sock


def observer(t, stack, fd, addr, kind):
    if AB and addr == A:
        return bound(t, stack, fd, "198.51.100.6", kind, "sink0")
    return bound(t, stack, fd, SINK, kind, "sink0")


def stream(t, stack, fds, i, allowed):
    with observer(t, stack, fds[-1], ADDRESSES[i], socket.SOCK_STREAM) as listener:
        listener.listen(1)
        client = bound(t, stack, fds[i], ADDRESSES[i], socket.SOCK_STREAM, NAMES[i])
        client.connect(listener.getsockname())
        conn, source = listener.accept()
        stack.enter_context(conn)
        conn.settimeout(2)
        require(source[0] == allowed[ADDRESSES[i]])
        return client, conn


def open_datagrams(t, stack, fds, routes):
    # Retain the exact NAT tuple so that a reverse denial cannot pass
    # simply because the observer no longer has a destination to probe.
    pairs = {}
    for i, addr in enumerate(ADDRESSES):
        if addr not in routes:
            continue
        remote = observer(t, stack, fds[-1], addr, socket.SOCK_DGRAM)
        client = bound(t, stack, fds[i], addr, socket.SOCK_DGRAM, NAMES[i])
        payload = os.urandom(128)
        client.sendto(payload, remote.getsockname())
        received, source = remote.recvfrom(512)
        require(received == payload and source[0] == routes[addr])
        pairs[addr] = client, remote, source
    return pairs


def reply_counts(chain="replies"):
    data = subprocess.run(["/usr/sbin/nft", "-j", "-nn", "list", "chain", "ip", "dual_observer", chain],
                          stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, check=True, timeout=2)
    counts = [expr["counter"]["packets"] for entry in json.loads(data.stdout)["nftables"]
              if "rule" in entry for expr in entry["rule"]["expr"] if "counter" in expr]
    return dict(zip(ADDRESSES if chain == "replies" else (A,), counts, strict=True))


def check_datagrams(t, pairs, routes, profiles, fds):
    def replies(chain="replies"):
        with t.net(fds[-2]) if AB else contextlib.nullcontext():
            return reply_counts(chain)

    silent = []
    before = replies()
    # Once the personal entry is closed, its reverse datagram must
    # reach forward but cannot reach the downstream AWG device filter.
    entry_closed = AB and A not in routes
    if AB:
        incoming = replies("incoming")[A]
    for p in profiles:
        blocked = set(p.clients) - routes.keys()
        device_denied = blocked - ({A} if entry_closed else set())
        if device_denied:
            drops = t.drops(iface=p.iface)
        for addr in p.clients:
            client, remote, mapped = pairs[addr]
            forward, reverse = os.urandom(256), os.urandom(257)
            remote.sendto(reverse, mapped)
            client.sendto(forward, remote.getsockname())
            if addr in blocked:
                silent.extend((remote, client))
            else:
                require(client.recvfrom(512) == (reverse, remote.getsockname()))
                require(remote.recvfrom(512) == (forward, mapped))
        if device_denied:
            # A successful sendto does not mean the peer namespace has
            # already handed the packets to the router. Never resend.
            deadline = time.monotonic() + .5
            while t.drops(iface=p.iface) < drops + len(device_denied):
                if time.monotonic() >= deadline:
                    observed = replies()
                    require(all(observed[addr] == before[addr] + 1 for addr in device_denied))
                    raise ValueError()
                time.sleep(.01)
    if AB:
        deadline = time.monotonic() + .5
        while replies("incoming")[A] == incoming:
            require(time.monotonic() < deadline)
            time.sleep(.01)
        require(replies("incoming")[A] == incoming + 1)
    after = replies()
    require(all(after[addr] == before[addr] + int(not (entry_closed and addr == A)) for addr in ADDRESSES))
    return silent


def traffic(t, stack, fds, routes, held, datagrams, profiles):
    # Established TCP sockets keep their initial conntrack translation.
    # The moved address is independently checked on fresh UDP and TCP.
    denied = check_datagrams(t, datagrams, routes, profiles, fds)
    fresh = {}
    for i, addr in enumerate(ADDRESSES):
        dest = observer(t, stack, fds[-1], addr, socket.SOCK_DGRAM)
        client = bound(t, stack, fds[i], addr, socket.SOCK_DGRAM, NAMES[i])
        payload = os.urandom(256)
        client.sendto(payload, dest.getsockname())
        if addr not in routes:
            listener = observer(t, stack, fds[-1], addr, socket.SOCK_STREAM)
            listener.listen(1)
            attempt = bound(t, stack, fds[i], addr, socket.SOCK_STREAM, NAMES[i])
            attempt.setblocking(False)
            require(attempt.connect_ex(listener.getsockname()) == errno.EINPROGRESS)
            denied.extend([dest, listener])
            continue
        data, src = dest.recvfrom(512)
        require(data == payload and src[0] == routes[addr])
        reply = os.urandom(257)
        dest.sendto(reply, src)
        require(client.recvfrom(512) == (reply, dest.getsockname()))
        fresh[addr] = stream(t, stack, fds, i, routes)
    t.held_traffic(fresh, routes)
    t.held_traffic(held, routes)
    if denied:
        ready, _, errors = select.select(denied, [], denied, .35)
        require(not ready and not errors)


def run(t, stack, work, test, pids, fds):
    bridge = work / "bridge"
    profiles = (t.Profile("awg0", "10.66.66.1", (A, C), 51820),
                t.Profile("awg3", "10.77.77.1", (B,), 51821))
    if AB:
        profiles = (t.Profile("awg0", "10.66.66.1", (A, B), 51820),)
    engines = topology(t, stack, work, pids, fds, profiles)
    paired = None
    if os.environ.get("ICESLAB_E4_AWG_PAIRED") == "1":
        lab = runpy.run_path(str(Path(__file__).with_name("test-e4-awg-paired.py")))
        with t.net(fds[-2]) if AB else contextlib.nullcontext():
            paired = lab["start"](t, stack, work, test, fds[-1])
    listener = stack.enter_context(socket.socket(socket.AF_UNIX))
    listener.bind(str(work / "tunnel.sock"))
    (work / "tunnel.sock").chmod(0o600)
    listener.listen(1)
    name = "TestE4AWGDeviceMTLS"
    node = t.start(stack, [str(test), "-test.v", "-test.run", f"^{name}$", "-test.timeout", "160s", "-test.count=1"],
                   dict(os.environ, ICESLAB_E4_AWG_GENERATION="lease" if AB else "dual-lease", ICESLAB_AWG_FENCE_DRIVER="1"), True)
    t.mark(work / "topology.ready")
    servers = [None] * len(profiles)

    def apply(wanted):
        for i, profile in enumerate(profiles):
            servers[i] = t.configure(listener, node, servers[i], set(profile.clients) & wanted, profile)

    def overlap(vless_source, addr=A):
        # Exercise both directions before the sink answers the open VLESS
        # request. A fresh UDP tuple avoids relying solely on a NAT cache.
        require(held[addr][1].getpeername()[0] == vless_source)
        t.held_traffic({addr: held[addr]}, {addr})
        i = ADDRESSES.index(addr)
        with contextlib.ExitStack() as temporary:
            dest = observer(t, temporary, fds[-1], addr, socket.SOCK_DGRAM)
            client = bound(t, temporary, fds[i], addr, socket.SOCK_DGRAM, NAMES[i])
            nonce = os.urandom(128)
            client.sendto(nonce, dest.getsockname())
            data, peer = dest.recvfrom(512)
            require(data == nonce and peer[0] == vless_source)
            reply = os.urandom(128)
            dest.sendto(reply, peer)
            require(client.recvfrom(512) == (reply, dest.getsockname()))

    def probe_revocations(recovered):
        # Start each stage only once the private observer is listening.
        # Check the exact side and gate state before releasing the handler.
        name = "ab-crash" if recovered else "ab-before"
        path = bridge / (name + ".sock")
        with socket.socket(socket.AF_UNIX, socket.SOCK_SEQPACKET) as sync:
            sync.bind(str(path))
            path.chmod(0o600)
            sync.listen(1)
            sync.settimeout(5)
            t.mark(bridge / ("ab-crash.verified" if recovered else "ab-before.probed"))
            for side in ("entry", "exit"):
                for state in (("recovered",) if recovered else ("open", "closed")):
                    with sync.accept()[0] as request:
                        request.settimeout(2)
                        prefix = f"{side}/{state}:".encode("ascii")
                        challenge = request.recv(64)
                        require(len(challenge) == len(prefix) + 32 and challenge.startswith(prefix))
                        require(not (bridge / ("ab-crash.reconciled" if recovered else "ab-pause")).exists())
                        before = counters(t, profiles, servers, installed)
                        with t.net(fds[-2]):
                            base = reply_counts()
                        echo = lab["survivor_probes"](t, fds, held, datagrams, bound, stream,
                                                     survivor, challenge)
                        with t.net(fds[-2]):
                            require(reply_counts() == {A: base[A], B: base[B] + 2})
                        after = counters(t, profiles, servers, installed)
                        require(before.keys() == after.keys() == both.keys())
                        for old, new in zip(before[B], after[B], strict=True):
                            require(new[0] >= started and new[1] > old[1] and new[2] > old[2])
                        require(node.poll() is None and all(p.poll() is None for p in engines))
                        require(echo == challenge and request.send(echo) == len(challenge))
                        print(f"ab-revoke {side} {state} B held=TCP+UDP fresh=TCP+UDP replies=2", flush=True)

    started = int(time.time())
    apply({A})
    apply({A, B})
    link = None
    if AB:
        prefix = "ab"
        first = "active"
        both = {A: "10.77.0.11", B: "198.51.100.1"}
        survivor = {B: both[B]}
        lab = runpy.run_path(str(Path(__file__).with_name("test-e4-awg-ab.py")))
        link = lab["setup"](t, stack, bridge, node, pids, fds)
        with t.net(fds[-2]):
            mirror(t, None, both, True, link)
        installed = clients(t, bridge, profiles)
        t.wait_until(lambda: all(row[0] >= started for pair in counters(t, profiles, servers, installed).values()
                                 for row in pair), node, timeout=8)
        datagrams = open_datagrams(t, stack, fds, both)
        held = {addr: stream(t, stack, fds, i, both) for i, addr in enumerate(ADDRESSES)}
        with contextlib.ExitStack() as temporary:
            traffic(t, temporary, fds, both, held, datagrams, profiles)
        lab["prove_snat"](t, fds[-2], link, held, datagrams, 1)
        before = counters(t, profiles, servers, installed)
        probe_revocations(False)
        lab["pause"](t, bridge, node, fds, held, datagrams, bound, stream, survivor)
        after = counters(t, profiles, servers, installed)
        require(before.keys() == after.keys() == both.keys() and all(p.poll() is None for p in engines))
        for old, new in zip(before[B], after[B], strict=True):
            require(new[1] > old[1] and new[2] > old[2])
        print("ab-pause peers=2 held-denied=1 new-denied=1 fallback-denied=1 survivor=1 tuples=8", flush=True)
        t.mark(bridge / "ab-pause.probed")
        revision = 2
        if os.environ.get("ICESLAB_E4_AWG_AB_INTERRUPT") == "1":
            revision = 3
            stages = [("configured", "probed"), ("closed", "verified")]
            if os.environ.get("ICESLAB_E4_AWG_AB_BUSY") == "1":
                stages.insert(1, ("busy", "busy-probed"))
            for state, signal in stages:
                before = counters(t, profiles, servers, installed)
                lab["interrupted"](t, bridge, node, fds, held, datagrams, bound, stream, survivor, state)
                after = counters(t, profiles, servers, installed)
                require(before.keys() == after.keys() == both.keys() and all(p.poll() is None for p in engines))
                for old, new in zip(before[B], after[B], strict=True):
                    require(new[0] >= started and new[1] > old[1] and new[2] > old[2])
                print(f"ab-interrupted {state} entry-denied=4 survivor=TCP+UDP", flush=True)
                t.mark(bridge / ("ab-interrupted." + signal))
        lab["checkpoint"](t, bridge, node, "resumed.configured")
        lab["checkpoint"](t, bridge, node, "resumed.exit.configured")
        datagrams.update(open_datagrams(t, stack, fds, {A: both[A]}))
        held[A] = stream(t, stack, fds, 0, both)
        lab["prove_snat"](t, fds[-2], link, held, datagrams, revision)
        stages = [("active", both), ("refused", both), ("awg-off", survivor),
                  ("private-off", survivor), ("clean", {})]
    else:
        prefix = "dual"
        first = "triple"
        stages = [(phase, {addr: f"10.77.0.{s}" for addr, s in zip(ADDRESSES, suffixes) if s})
                  for phase, suffixes in (("triple", (11, 13, 12)), ("moved", (11, 13, 14)),
                                          ("reduced", (11, 13)), ("v3", (None, 13)), ("clean", ()))]
    for phase, expected in stages:
        if not AB and phase == "clean":
            apply({B})  # explicit reissue before final withdrawal
        if phase not in ("moved", "active", "refused", "private-off"):
            apply(set(expected))
        marker = bridge / f"{prefix}-{phase}.configured"
        t.wait_until(marker.exists, node)
        t.private(marker)
        with t.net(fds[-2]) if AB else contextlib.nullcontext():
            mirror(t, bridge / f"{prefix}-{phase}.json", expected, phase == first and not AB, link)
        if phase == first and not AB:
            installed = clients(t, bridge, profiles)
            t.wait_until(lambda: all(row[0] >= started for pair in counters(t, profiles, servers, installed).values()
                                     for row in pair), node, timeout=8)
            datagrams = open_datagrams(t, stack, fds, expected)
            held = {addr: stream(t, stack, fds, i, expected) for i, addr in enumerate(ADDRESSES)}
        if paired and phase not in ("clean", "private-off"):
            paired(phase, overlap if A in expected else None, (lambda ip: overlap(ip, B)) if AB else None)
        before = counters(t, profiles, servers, installed)
        require(before.keys() == expected.keys())
        with contextlib.ExitStack() as temporary:
            traffic(t, temporary, fds, expected, held, datagrams, profiles)
        after = counters(t, profiles, servers, installed)
        for addr in expected:
            for old, new in zip(before[addr], after[addr], strict=True):
                require(new[0] >= started and new[1] > old[1] and new[2] > old[2])
        require(all(p.poll() is None for p in engines) and node.poll() is None)
        n = len(expected)
        print(f"{prefix}-{phase} peers={n} UDP={n} TCP={n} held={n} denied={len(ADDRESSES)-n}", flush=True)
        t.mark(bridge / f"{prefix}-{phase}.probed")
        if AB and phase == "refused" and os.environ.get("ICESLAB_E4_AWG_AB_CRASH") == "1":
            for side in ("", ".exit"):
                lab["checkpoint"](t, bridge, node, "crash" + side + ".killed")
            joint = os.environ.get("ICESLAB_E4_AWG_AB_JOINT") == "1"
            if joint:
                lab["checkpoint"](t, bridge, node, "restart.joint.down")
                lab["checkpoint"](t, bridge, node, "crash.offline")
                require(not (bridge / "ab-crash.live").exists())
                stopped = counters(t, profiles, servers, installed)
                paired("joint", overlap, lambda ip: overlap(ip, B))
            # No executor is running. Only the time-limited kernel rules remain.
            with contextlib.ExitStack() as temporary:
                traffic(t, temporary, fds, both, held, datagrams, profiles)
            # Keep another confirmed pair for the post-replay probes. Pending
            # retransmissions from the first denial cannot satisfy these tuples.
            again = {A: stream(t, stack, fds, 0, both), B: held[B]}
            udp_again = open_datagrams(t, stack, fds, {A: both[A]})
            udp_again[B] = datagrams[B]
            t.held_traffic(again, both)
            if joint:
                live = counters(t, profiles, servers, installed)
                require(stopped.keys() == live.keys() == both.keys())
                require(node.poll() is None and all(p.poll() is None for p in engines))
                for addr in both:
                    for old, new in zip(stopped[addr], live[addr], strict=True):
                        require(new[0] >= started and new[1] > old[1] and new[2] > old[2])
                after = live
            t.mark(bridge / "ab-crash.live")
            if os.environ.get("ICESLAB_E4_AWG_AB_EXPIRY") == "1":
                require(joint)
                lab["checkpoint"](t, bridge, node, "crash.offline.checked")
                # Use a separate established pair per negative phase. No
                # retransmission can satisfy a counter on a later tuple.
                exp_tcp = {A: stream(t, stack, fds, 0, both), B: held[B]}
                exp_udp = open_datagrams(t, stack, fds, {A: both[A]})
                exp_udp[B] = datagrams[B]

                late_tcp = {A: stream(t, stack, fds, 0, both), B: held[B]}
                late_udp = open_datagrams(t, stack, fds, {A: both[A]})
                late_udp[B] = datagrams[B]

                def last_live():
                    # Verify every existing NAT mapping in both directions
                    # before the blackout probes, including the two held
                    # pairs reserved for recovery and replay.
                    with contextlib.ExitStack() as tmp:
                        for streams, packets in ((held, datagrams), (again, udp_again),
                                                 (exp_tcp, exp_udp), (late_tcp, late_udp)):
                            traffic(t, tmp, fds, both, streams, packets, profiles)
                    require(all(p.poll() is None for p in engines))

                stopped_check, window = lab["wait_for_cutoff"](t, bridge, node, fds[-2], link, last_live)
                before_expiry_probe = counters(t, profiles, servers, installed)
                lab["pause"](t, bridge, node, fds, exp_tcp, exp_udp, bound, stream, survivor, crash="expiry", sent=window(False))
                lab["pause"](t, bridge, node, fds, late_tcp, late_udp, bound, stream, survivor, crash="late", sent=window(True))
                paired("expired", None, lambda ip: overlap(ip, B))
                after = counters(t, profiles, servers, installed)
                require(before_expiry_probe.keys() == after.keys() == both.keys())
                for old, new in zip(before_expiry_probe[B], after[B], strict=True):
                    require(new[1] > old[1] and new[2] > old[2])
                require(all(p.poll() is None for p in engines))
                stopped_check()
                print("ab-expiry timers=2 last-live=2 windows=2 entry-denied=12 exit-denied=4 survivor=TCP+UDP", flush=True)
                t.mark(bridge / "ab-crash.elapsed")
                lab["checkpoint"](t, bridge, node, "crash.elapsed.checked")
            lab["pause"](t, bridge, node, fds, held, datagrams, bound, stream, survivor, crash=True)
            if joint:
                lab["checkpoint"](t, bridge, node, "crash.offline.checked")
                require(not (bridge / "ab-restart.joint.verified").exists())
                paired("isolated", None, lambda ip: overlap(ip, B))
            final = counters(t, profiles, servers, installed)
            require(final.keys() == both.keys() and all(p.poll() is None for p in engines))
            for old, new in zip(after[B], final[B], strict=True):
                require(new[1] > old[1] and new[2] > old[2])
            t.mark(bridge / "ab-crash.probed")
            lab["pause"](t, bridge, node, fds, again, udp_again, bound, stream, survivor, crash="replay")
            replayed = counters(t, profiles, servers, installed)
            require(replayed.keys() == both.keys() and all(p.poll() is None for p in engines))
            for old, new in zip(final[B], replayed[B], strict=True):
                require(new[1] > old[1] and new[2] > old[2])
            print("ab-crash killed=2 live=2 restored-closed=2 tuples=8 replay=8 survivor=1", flush=True)
            probe_revocations(True)
        if paired and phase in ("v3", "awg-off"):
            paired("withdrawn", None, (lambda ip: overlap(ip, B)) if AB else None)
    lines = node.communicate(timeout=10)[0].decode("ascii").splitlines()
    require(node.returncode == 0 and len(lines) == 3 and lines[0] == "=== RUN   " + name)
    require(re.fullmatch(r"--- PASS: " + name + r" \([0-9.]+s\)", lines[1]) and lines[-1] == "PASS")
    return engines
