"""AWG profile refresh, called only inside the isolated TUN pair."""
import concurrent.futures
import contextlib
import json
import os
import select
import subprocess
import threading
import time


def outer_count():
    raw = subprocess.run(["/usr/sbin/nft", "-nn", "-j", "list", "chain", "ip", "endpoint_probe", "incoming"],
                         check=True, timeout=2, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
    count, = [expr["counter"]["packets"] for row in json.loads(raw.stdout)["nftables"] if "rule" in row
              for expr in row["rule"]["expr"] if "counter" in expr]
    return count


def refresh(t, phase, bridge, fds, pairs, streams, installed, node):
    # Use existing A sockets throughout B's cutover. A timeout, EOF or
    # altered byte must also fail the main thread.
    a = t.CLIENTS[0]
    stop = threading.Event()
    ticks = []

    def control():
        sender, receiver = pairs[a]
        while not stop.is_set():
            t.held_traffic({a: streams[a]}, {a})
            payload = os.urandom(120)
            sender.sendall(payload)
            t.require(receiver.recv(256) == payload)
            receiver.sendall(payload)
            t.require(sender.recv(256) == payload)
            ticks.append(time.monotonic())
            stop.wait(.025)

    with concurrent.futures.ThreadPoolExecutor(max_workers=1) as pool:
        future = pool.submit(control)
        try:
            t.wait_until(lambda: bool(ticks), node, timeout=3)
            change(t, phase, bridge, fds, installed, node, ticks)
            end = time.monotonic()
            t.wait_until(lambda: ticks[-1] > end, node, timeout=3)
        finally:
            stop.set()
            future.result(timeout=4)
    t.require(len(ticks) >= 3 and max(y-x for x, y in zip(ticks, ticks[1:])) < 2)


def change(t, phase, bridge, fds, installed, node, ticks):
    _, b = t.CLIENTS
    name, remote = installed[b][:2]
    moved = t.SINGLE._replace(endpoint_ip="192.0.2.17")

    def read(file, profile=moved):
        path = bridge / file
        t.private(path)
        t.require(path.stat().st_size <= 16384)
        return t.parse(path.read_bytes(), b, profile)

    secret, original = read("b.conf", t.SINGLE)
    t.require(original == remote and read("changed.conf") == (secret, original))
    if phase == "endpoint":
        before = t.readback(*installed[b])[b]
        # B has only a /32 route to its advertised outer host. Remove it,
        # keep A on the old address and send B replies from the new address.
        t.ip("addr", "add", moved.endpoint_ip + "/32", "dev", "lo")
        with t.net(fds[1]):
            t.ip("route", "del", t.SINGLE.endpoint_ip + "/32", "via", "192.0.2.9")
            t.ip("route", "add", moved.endpoint_ip + "/32", "via", "192.0.2.9")
            t.links({"lo", "peer1", name})
            routes = json.loads(t.ip("-j", "-4", "route", "show", "table", "all", "match", t.SINGLE.endpoint_ip))
            t.require(not routes)
            t.require(json.loads(t.ip("-j", "route", "get", moved.endpoint_ip))[0]["dev"] == "peer1")
        # A fresh application datagram must not reach the node through
        # the old endpoint. Keep this socket out of the subsequent probes.
        t.require(t.readback(*installed[b])[b][0] == before[0])
        with contextlib.ExitStack() as probes:
            client, server = t.flows(probes, fds)[b]
            at = len(ticks)
            client.sendall(os.urandom(256))
            ready, _, errors = select.select([server], [], [server], .5)
            t.require(not ready and not errors and len(ticks) > at)
        t.require(t.readback(*installed[b])[b][0] == before[0])
        t.ip("route", "replace", "192.0.2.10/32", "dev", "out1", "src", moved.endpoint_ip)
        t.uapi(name, ["public_key=" + remote[b][0], "endpoint=" + moved.endpoint])
        installed[b] = (name, remote, moved)
        after = t.readback(*installed[b])[b]
        t.require(before[0] > 0 and all(x <= y for x, y in zip(before, after, strict=True)))
        print("AWG endpoint changed, old route absent, credentials preserved", flush=True)
        return

    # Local stale router profile. Replace the actual peer, including its
    # session, so an old authenticated session cannot mask a wrong key.
    bad_secret, bad = read("stale.conf")
    t.require(secret == bad_secret and bad[b][0] != remote[b][0] and bad[b][1] == remote[b][1])
    t.require(read("restored.conf") == (secret, original))

    def install(peer, keepalive=True):
        fields = t.settings(secret) + ["replace_peers=true"] + t.add_peer(peer[b])
        fields += ["allowed_ip=0.0.0.0/0", "allowed_ip=::/0", "endpoint=" + moved.endpoint]
        if keepalive:
            fields.append("persistent_keepalive_interval=25")
        t.uapi(name, fields)

    # Detach the old session before binding a different source port.
    # A delayed packet from it must never satisfy the incoming proof.
    def source_port():
        value, = [line.split("=", 1)[1] for line in t.uapi(name) if line.startswith("listen_port=")]
        return int(value)

    old_port = source_port()
    t.require(0 < old_port <= 65535)
    port = 24124 if old_port == 24123 else 24123
    t.uapi(name, ["replace_peers=true"])
    t.readback(name, {}, moved)
    t.uapi(name, [f"listen_port={port}"])
    t.require(source_port() == port)
    install(bad, keepalive=False)
    t.require([line for line in t.uapi(name) if line.startswith("public_key=")] ==
              ["public_key=" + bad[b][0]])

    rules = ("create table ip endpoint_probe\n"
             "add chain ip endpoint_probe incoming { type filter hook input priority filter; }\n"
             'add rule ip endpoint_probe incoming iifname "out1" ip saddr 192.0.2.10 '
             f'ip daddr 192.0.2.17 udp sport {port} udp dport 51820 counter\n')
    subprocess.run(["/usr/sbin/nft", "-f", "-"], input=rules.encode("ascii"), check=True, timeout=2,
                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    before = outer_count()
    t.require(before == 0)
    t.uapi(name, ["public_key=" + bad[b][0], "persistent_keepalive_interval=25"])
    t.require(source_port() == port and t.readback(name, bad, moved)[b][0] == 0)
    with contextlib.ExitStack() as probes:
        client, server = t.flows(probes, fds)[b]
        at = len(ticks)
        client.sendall(os.urandom(256))
        server.sendall(os.urandom(257))
        ready, _, errors = select.select([client, server], [], [client, server], .65)
        t.require(not ready and not errors and t.readback(name, bad, moved)[b][0] == 0)
        t.require(outer_count() > before and len(ticks) > at)
    start = int(time.time())
    install(original)
    t.wait_until(lambda: t.readback(*installed[b])[b][0] >= start, node, timeout=8)
    print("AWG incompatible key denied, neighbor live, profile reimported", flush=True)
