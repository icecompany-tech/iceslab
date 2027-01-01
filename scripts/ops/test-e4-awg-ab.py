"""Private A/B traffic checks for a paused personal route, with AWG still online."""
import contextlib
import datetime
import errno
import json
import os
import re
import select
import socket
import struct
import subprocess
import time

TARGET = "198.51.100.6"
BUYER = "10.66.66.2"
OTHER = "10.66.66.3"


def checkpoint(t, bridge, node, name):
    path = bridge / ("ab-" + name)
    t.wait_until(path.exists, node, timeout=20)
    t.private(path)


def connect_exit(t, pids, fds):
    # Separate ordinary and personal paths. Only the exit has the personal
    # IPv4 address. Both clients and Xray share the same downstream observer.
    ip = t.ip
    ip("link", "add", "obs0", "type", "veth", "peer", "name", "plain0")
    ip("link", "set", "plain0", "netns", str(pids[-2]))
    ip("addr", "add", "192.0.2.17/30", "dev", "obs0")
    ip("link", "set", "obs0", "up")
    ip("route", "add", "198.51.100.2/32", "via", "192.0.2.18", "dev", "obs0")
    with t.net(fds[-2]):
        t.links({"lo", "plain0"})
        ip("link", "set", "lo", "up")
        ip("addr", "add", "192.0.2.18/30", "dev", "plain0")
        ip("link", "set", "plain0", "up")
        ip("route", "add", OTHER + "/32", "via", "192.0.2.17", "dev", "plain0")
        ip("link", "add", "uplink", "type", "veth", "peer", "name", "sink0")
        ip("link", "set", "sink0", "netns", str(pids[-1]))
        ip("addr", "add", "198.51.100.1/30", "dev", "uplink")
        ip("addr", "add", "10.77.0.11/32", "dev", "uplink")
        ip("link", "set", "uplink", "up")
        ip("route", "add", TARGET + "/32", "dev", "uplink", "src", "198.51.100.1")
        t.links({"lo", "plain0", "uplink"})
        with open("/proc/sys/net/ipv4/ip_forward", "w") as f:
            f.write("1\n")
    with t.net(fds[-1]):
        ip("link", "set", "lo", "up")
        ip("addr", "add", "198.51.100.2/30", "dev", "sink0")
        ip("addr", "add", TARGET + "/32", "dev", "sink0")
        ip("link", "set", "sink0", "up")
        ip("route", "add", "10.77.0.11/32", "via", "198.51.100.1")
        t.links({"lo", "sink0"})


def setup(t, stack, bridge, node, pids, fds):
    checkpoint(t, bridge, node, "link.request")
    path = bridge / "ab-link"
    t.private(path)
    name = path.read_text("ascii")
    t.require(re.fullmatch(r"ng[0-9a-f]{12}", name))
    ip = t.ip
    ip("link", "add", name, "type", "veth", "peer", "name", "exitpeer")
    stack.callback(ip, "link", "del", name)
    ip("link", "set", "exitpeer", "netns", str(pids[-2]))
    ip("addr", "add", "172.23.0.0/31", "dev", name)
    ip("link", "set", name, "mtu", "1400", "up")
    ip("route", "add", TARGET + "/32", "via", "172.23.0.1", "dev", name)
    with t.net(fds[0]):
        ip("route", "add", TARGET + "/32", "dev", "awga", "src", BUYER)
        t.require(json.loads(ip("-j", "route", "get", TARGET))[0]["dev"] == "awga")
    with t.net(fds[-2]):
        ip("link", "set", "exitpeer", "name", name)
        ip("addr", "add", "172.23.0.1/31", "dev", name)
        ip("link", "set", name, "mtu", "1400", "up")
        ip("route", "add", BUYER + "/32", "via", "172.23.0.0", "dev", name)
        t.links({"lo", "plain0", "uplink", name})
        for dst, dev in ((TARGET, "uplink"), (BUYER, name), (OTHER, "plain0")):
            t.require(json.loads(ip("-j", "route", "get", dst))[0]["dev"] == dev)
    t.links({"lo", "out0", "out1", "obs0", "awg0", name})
    device = json.loads(ip("-j", "-d", "link", "show", name))[0]
    t.require(device["linkinfo"]["info_kind"] == "veth")
    t.mark(bridge / "ab-link.ready")
    checkpoint(t, bridge, node, "before.configured")
    checkpoint(t, bridge, node, "before.exit.configured")
    return name


def prove_snat(t, exit_fd, link, held, datagrams, revision):
    # Observe the original and translated tuples on the exit, in both
    # directions. No NAT, verdict or packet rewriting in these rules.
    tcp, accepted = held[BUYER]
    udp, remote, udp_peer = datagrams[BUYER]
    table = f"ab_translation_{revision}"
    rules = [f"create table ip {table}"]
    for chain, hook, priority in (("original", "forward", -20), ("translated", "postrouting", 310),
                                  ("reply", "prerouting", -150), ("returned", "forward", 0)):
        rules.append(f"add chain ip {table} {chain} {{ type filter hook {hook} priority {priority}; }}")
    for proto, client, target, observed in (("tcp", tcp, accepted, accepted.getpeername()),
                                             ("udp", udp, remote, udp_peer)):
        src = client.getsockname()
        dest = target.getsockname()
        t.require(src[0] == BUYER and dest[0] == TARGET and observed[0] == "10.77.0.11")
        for chain, interface, a, b in (
                ("original", f'iifname "{link}" oifname "uplink"', src, dest),
                ("translated", f'oifname "uplink" ct status snat ct original ip saddr {BUYER}', observed, dest),
                ("reply", 'iifname "uplink"', dest, observed),
                ("returned", f'iifname "uplink" oifname "{link}" ct status snat', dest, src)):
            rule = (f"add rule ip {table} {chain} {interface} ip saddr {a[0]} ip daddr {b[0]} "
                    f"{proto} sport {a[1]} {proto} dport {b[1]}")
            if proto == "tcp":
                rule += " tcp flags & psh == psh"
            rules.append(rule + " counter")

    def counters():
        with t.net(exit_fd):
            data = subprocess.run(["/usr/sbin/nft", "-j", "-nn", "list", "table", "ip", table],
                                  check=True, timeout=2, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        values = [e["rule"]["expr"][-1]["counter"]["packets"]
                  for e in json.loads(data.stdout)["nftables"] if "rule" in e]
        t.require(len(values) == 8)
        return values

    with t.net(exit_fd):
        subprocess.run(["/usr/sbin/nft", "-f", "-"], input=("\n".join(rules)+"\n").encode("ascii"),
                       check=True, timeout=2, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    t.require(not any(counters()))
    t.held_traffic({BUYER: held[BUYER]}, {BUYER})
    nonce, reply = os.urandom(121), os.urandom(123)
    udp.sendto(nonce, remote.getsockname())
    t.require(remote.recvfrom(512) == (nonce, udp_peer))
    remote.sendto(reply, udp_peer)
    t.require(udp.recvfrom(512) == (reply, remote.getsockname()))
    t.require(min(counters()) > 0)
    print(f"ab-snat revision={revision} TCP=4 UDP=4", flush=True)


def observe(t, flows, reverse, table, partial=False):
    # Match the tuple as seen at forward (before SNAT / after DNAT).
    # Each new SYN has its own counter, so retransmits cannot mask a missing attempt.
    t.require(len(flows) == len(set(flows)) == (2 if reverse else 4 if partial else 6))
    rules = [f"create table ip {table}"]
    for chain, priority in (("before", -20), ("after", 0)):
        rules.append(f"add chain ip {table} {chain} {{ type filter hook forward priority {priority}; }}")
        for proto, source, dest, fresh in flows:
            t.require({source[0], dest[0]} in ({BUYER, TARGET}, {BUYER, "198.51.100.2"}))
            t.require((dest[0] == BUYER) == reverse)
            interface = "uplink" if reverse else "awg0"
            match = (f'iifname "{interface}" ip saddr {source[0]} ip daddr {dest[0]} '
                     f'{proto} sport {source[1]} {proto} dport {dest[1]}')
            if proto == "tcp":
                flag = "syn" if fresh else "psh"
                match += f" tcp flags & {flag} == {flag}"
            rules.append(f"add rule ip {table} {chain} {match} counter")
    subprocess.run(["/usr/sbin/nft", "-f", "-"], input=("\n".join(rules)+"\n").encode("ascii"),
                   check=True, timeout=2, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)


def trace(t, expected, table):
    data = subprocess.run(["/usr/sbin/nft", "-j", "-nn", "list", "table", "ip", table],
                          check=True, timeout=2, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    counts = {"before": [], "after": []}
    for item in json.loads(data.stdout)["nftables"]:
        if "rule" in item:
            rule = item["rule"]
            counts[rule["chain"]].append(rule["expr"][-1]["counter"]["packets"])
    t.require(all(len(values) == expected for values in counts.values()))
    return counts


def survivor_probes(t, fds, held, datagrams, bound, stream, control, challenge=b""):
    with contextlib.ExitStack() as tmp:
        t.require(held[OTHER][1].getpeername()[0] == control[OTHER])
        # The same ordinary device and the same NAT mapping must still work.
        t.held_traffic({OTHER: held[OTHER]}, control)
        t.held_traffic({OTHER: stream(t, tmp, fds, 1, control)}, control)
        c, r, peer = datagrams[OTHER]
        for fresh in (False, True):
            if fresh:
                c = bound(t, tmp, fds[1], OTHER, socket.SOCK_DGRAM, "awgb")
                r = bound(t, tmp, fds[-1], "198.51.100.2", socket.SOCK_DGRAM, "sink0")
            payload = challenge + os.urandom(256 - len(challenge))
            c.sendto(payload, r.getsockname())
            data, source = r.recvfrom(512)
            t.require(data == payload and source[0] == control[OTHER] and (fresh or source == peer))
            reply = data[:len(challenge)] + os.urandom(257 - len(challenge))
            r.sendto(reply, source)
            returned, src = c.recvfrom(512)
            t.require((returned, src) == (reply, r.getsockname()))
            challenge = returned[:len(challenge)]
        return challenge


def interrupted(t, bridge, node, fds, held, datagrams, bound, stream, control, state):
    # A has no usable entry, even when the exit is committed. Count every
    # distinct tuple before and after the entry gate, including the bypass.
    if state == "busy":
        checkpoint(t, bridge, node, "interrupted.busy")
    else:
        for side in ("", ".exit"):
            checkpoint(t, bridge, node, "interrupted" + side + "." + state)
    table = "ab_partial_" + state
    with contextlib.ExitStack() as tmp:
        probes, blocked, flows = [], [], []
        for target in (TARGET, "198.51.100.2"):
            for kind, proto in ((socket.SOCK_DGRAM, "udp"), (socket.SOCK_STREAM, "tcp")):
                c = bound(t, tmp, fds[0], BUYER, kind, "awga")
                r = bound(t, tmp, fds[-1], target, kind, "sink0")
                if proto == "tcp":
                    r.listen(1)
                    c.setblocking(False)
                flows.append((proto, c.getsockname(), r.getsockname(), True))
                probes.append((c, r, proto))
                blocked.append(r)
        observe(t, flows, False, table, partial=True)
        base = trace(t, 4, table)
        t.require(not any(base["before"] + base["after"]))
        for c, r, proto in probes:
            if proto == "tcp":
                t.require(c.connect_ex(r.getsockname()) == errno.EINPROGRESS)
            else:
                c.sendto(os.urandom(256), r.getsockname())
        survivor_probes(t, fds, held, datagrams, bound, stream, control)
        ready, _, errors = select.select(blocked, [], blocked, 1.35)
        end = trace(t, 4, table)
        t.require(not ready and not errors and min(end["before"]) >= 1 and not any(end["after"]))


def route_timer(t, link, link_id):
    # Read the kernel object independently of the executor and its clock.
    def nft(*args):
        result = subprocess.run(["/usr/sbin/nft", "-j", "-a", "-nn", "list", *args],
                                check=True, timeout=2, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
        return json.loads(result.stdout)["nftables"]

    names = [row["table"]["name"] for row in nft("tables")
             if row.get("table", {}).get("family") == "inet"
             and re.fullmatch("ilng_[0-9a-f]{16}_" + link_id, row["table"]["name"])]
    t.require(len(names) == 1)
    rows = nft("table", "inet", names[0])
    table, = [row["table"] for row in rows if "table" in row]
    lease, = [row["set"] for row in rows if "set" in row]
    t.require(lease["name"] == "lease" and lease["flags"] == ["timeout"]
              and lease["type"] == "iface_index" and lease["table"] == names[0])
    identity = (names[0], table["handle"], lease["handle"], socket.if_nametoindex(link))
    if not lease.get("elem", []):
        return identity, None
    item, = lease["elem"]
    elem = item["elem"]
    t.require(str(elem["val"]) in (link, str(identity[-1])) and 0 <= elem["expires"] <= elem["timeout"] <= 30)
    return identity, elem["expires"]


def wait_for_cutoff(t, bridge, node, exit_fd, link, last_live):
    path = bridge / "ab-resumed.plan"
    t.private(path)
    plan = json.loads(path.read_bytes())
    link_id = plan["linkId"].replace("-", "")
    t.require(plan["revision"] == "2" and re.fullmatch("[0-9a-f]{32}", link_id))
    until = datetime.datetime.fromisoformat(plan["validUntil"].replace("Z", "+00:00"))
    t.require(until.utcoffset() == datetime.timedelta(0))
    end = until.timestamp()
    mono, wall = time.monotonic(), time.time()
    t.require(6 < end - wall <= 29)

    def stopped():
        t.require(node.poll() is None)
        drift = abs((time.monotonic()-mono) - (time.time()-wall))
        if drift > 5:
            print(f"AB expiry drift-ms={round(drift*1000)}", flush=True)
            raise ValueError()
        for name in ("ab-crash.closed", "ab-crash.exit.closed", "ab-restart.joint.verified"):
            t.require(not (bridge / name).exists())

    def sample():
        stopped()
        left = route_timer(t, link, link_id)
        with t.net(exit_fd):
            right = route_timer(t, link, link_id)
        return left, right

    before = sample()
    t.require(all(ttl is not None and abs(ttl - (int(end)-time.time()-.5)) <= 1.5 for _, ttl in before))

    # nftables stops forwarding at the earlier of the wall cutoff
    # and its element timeout. Observe this first, then test both clocks.
    def elapsed():
        return time.time()-int(end), (time.monotonic()-mono)-(int(end)-wall)

    t.wait_until(lambda: max(elapsed()) >= -4, node, timeout=32)
    last_live()
    latest = sample()
    for (owner, ttl), (current, remaining) in zip(before, latest, strict=True):
        t.require(current == owner and remaining is not None and 0 < remaining < ttl)
        t.require(abs(remaining + elapsed()[1] + .5) <= 1.5)
    t.require(max(elapsed()) < 0)
    t.mark(bridge / "ab-crash.last")

    def window(second):
        clock = min if second else max
        # The second sample also waits for the unrounded plan deadline.
        target = end - int(end) + .25 if second else .1
        t.wait_until(lambda: clock(elapsed()) >= target, node, timeout=12)
        for (owner, _), (current, remaining) in zip(latest, sample(), strict=True):
            t.require(current == owner)
            if second:
                t.require(remaining is None)

        def sent():
            stopped()
            t.require(0 <= clock(elapsed()) < (3 if second else 1.5))
        return sent

    return stopped, window


def pause(t, bridge, node, fds, held, datagrams, bound, stream, control, crash=False, sent=None):
    table = "ab_crash" if crash else "ab_trace"
    t.require((sent is not None) == (crash in ("expiry", "late")))
    if sent is not None:
        table = "ab_" + crash
        checkpoint(t, bridge, node, "crash.last")
    elif crash == "replay":
        table = "ab_replay"
        checkpoint(t, bridge, node, "crash.checked")
        checkpoint(t, bridge, node, "crash.exit.checked")
    elif crash:
        checkpoint(t, bridge, node, "crash.closed")
        checkpoint(t, bridge, node, "crash.exit.closed")
    else:
        checkpoint(t, bridge, node, "pause.configured")
        checkpoint(t, bridge, node, "pause.exit.configured")
    with contextlib.ExitStack() as tmp:
        client, remote, mapped = datagrams[BUYER]
        tcp, server = held[BUYER]
        t.require(server.getpeername()[0] == mapped[0] == "10.77.0.11")
        flows = []
        for proto, c, r in (("tcp", tcp, server), ("udp", client, remote)):
            flows.extend(((proto, c.getsockname(), r.getsockname(), False),
                          (proto, r.getsockname(), c.getsockname(), False)))
        blocked = [client, remote, tcp, server]
        fresh_probes = []
        for target, interface in ((TARGET, "sink0"), ("198.51.100.2", "sink0")):
            dest = bound(t, tmp, fds[-1], target, socket.SOCK_DGRAM, interface)
            sender = bound(t, tmp, fds[0], BUYER, socket.SOCK_DGRAM, "awga")
            listener = bound(t, tmp, fds[-1], target, socket.SOCK_STREAM, interface)
            listener.listen(1)
            attempt = bound(t, tmp, fds[0], BUYER, socket.SOCK_STREAM, "awga")
            attempt.setblocking(False)
            flows.extend((("udp", sender.getsockname(), dest.getsockname(), True),
                          ("tcp", attempt.getsockname(), listener.getsockname(), True)))
            blocked.extend((listener, dest))
            fresh_probes.append((sender, dest, attempt, listener))
        # The buyer's outbound probes stop at entry. The two replies
        # stop one hop earlier at exit, after reverse conntrack DNAT.
        observe(t, [f for f in flows if f[1][0] == BUYER], False, table)
        with t.net(fds[-2]):
            observe(t, [f for f in flows if f[2][0] == BUYER], True, table)

        def both_sides():
            counts = trace(t, 6, table)
            with t.net(fds[-2]):
                for key, values in trace(t, 2, table).items():
                    counts[key].extend(values)
            return counts

        initial = both_sides()
        t.require(not any(initial["before"] + initial["after"]))
        # Bound the whole send interval, including both directions and all new SYNs.
        if sent:
            sent()
        # Keep both tuples open past the first TCP retransmit, without app retries.
        client.sendto(os.urandom(256), remote.getsockname())
        remote.sendto(os.urandom(257), mapped)
        for sock in held[BUYER]:
            sock.sendall(os.urandom(120))
        for sender, dest, attempt, listener in fresh_probes:
            sender.sendto(os.urandom(256), dest.getsockname())
            t.require(attempt.connect_ex(listener.getsockname()) == errno.EINPROGRESS)
        if sent:
            sent()
        survivor_probes(t, fds, held, datagrams, bound, stream, control)
        ready, _, errors = select.select(blocked, [], blocked, 1.35)
        t.require(not ready and not errors)
        end = both_sides()
        t.require(initial["after"] == end["after"])
        if min(end["before"]) < 1:
            print("AB missing tuple " + table + " " +
                  "".join("1" if count else "0" for count in end["before"]), flush=True)
            raise ValueError()
        if crash:
            return  # Later withdrawal checks still use the same sockets.
        for sock in held.pop(BUYER):
            sock.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
            sock.close()
        for sock in datagrams.pop(BUYER)[:2]:
            sock.close()
