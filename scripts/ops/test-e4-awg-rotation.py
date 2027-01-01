#!/usr/bin/env python3
"""Account rotation via node adapter or offline replay of synthetic exports."""
import contextlib
import importlib.util
import json
import os
from pathlib import Path
import select
import socket
import subprocess
import sys
import time
import traceback

sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("tunnel", Path(__file__).with_name("test-e4-awg-tunnel.py"))
lab = importlib.util.module_from_spec(spec)
spec.loader.exec_module(lab)
require = lab.require


def child(stack, parent):
    proc = subprocess.Popen(["unshare", "-n", "sleep", "150"], stdin=subprocess.DEVNULL)
    stack.callback(lab.stop, proc)
    path = f"/proc/{proc.pid}/ns/net"
    deadline = time.monotonic() + 3
    while os.readlink(path) == parent:
        require(proc.poll() is None and time.monotonic() < deadline)
        time.sleep(.02)
    fd = os.open(path, os.O_RDONLY)
    stack.callback(os.close, fd)
    return proc.pid, fd


def denied(fds, client, held, udp):
    # Both old streams and newly initiated traffic must miss a real receiver.
    with contextlib.ExitStack() as stack:
        attempts = [held, udp, lab.flows(stack, fds)[client]]
        listener = lab.bound(stack, lab.HOST, socket.SOCK_STREAM)
        listener.listen(1)
        with lab.net(fds[0]):
            dial = lab.bound(stack, client, socket.SOCK_STREAM)
        dial.settimeout(.6)
        for pair in attempts:
            pair[0].sendall(os.urandom(97))
        try:
            dial.connect(listener.getsockname())
        except TimeoutError:
            pass
        else:
            raise ValueError()
        sinks = [pair[1] for pair in attempts] + [listener]
        ready, _, errors = select.select(sinks, [], sinks, .8)
        require(not ready and not errors)


def exercise(stack, work, samples, names, fds, gen):
    prefix = "10.67.0." if gen else "10.66.0."
    lab.HOST = prefix + "1"
    driver = None
    if samples is None:
        lab.CLIENTS = (prefix + "2", prefix + "3")
    else:
        a, b, second, third = samples["Records"]
        lab.CLIENTS = tuple(row["Addresses"][gen] for row in (a, b))
        if gen:
            os.environ["ICESLAB_E4_AWG_BRIDGE_DIR"] = str(work)
            with (work / "geometry.json").open("x") as f:
                json.dump(samples["Geometry"], f)
    ca, cb = lab.CLIENTS
    require(ca != cb and all(ip.startswith(prefix) and ip != lab.HOST for ip in lab.CLIENTS))
    p = lab.Profile(lab.IFACE, lab.HOST, lab.CLIENTS, 51820 + gen)
    engines = lab.topology(stack, work, names, fds)
    if samples is None:
        import runpy
        bridge = runpy.run_path(str(Path(__file__).with_name("test-e4-awg-rotation-driver.py")))
        driver = bridge["Driver"](lab, work, stack, p)
        a, b = driver.stage(2)
        second = third = None
    roster = {ca: (lab.key(a["Public"]), None), cb: (lab.key(b["Public"]), None)}
    if driver is None:
        server = lab.settings(lab.key(samples["Servers"][gen]), p) + [f"listen_port={p.port}"]
        for addr, pair in roster.items():
            server += lab.add_peer(pair) + ["allowed_ip=" + addr + "/32"]
        lab.uapi(p.iface, server)
    require(all(row == (0, 0, 0) for row in lab.readback(p.iface, roster, p).values()))

    def install(row, addr, name):
        require(row["Addresses"][gen] == addr)
        secret, remote = lab.parse(row["Files"][gen].encode("ascii"), addr, p)
        lab.uapi(name, lab.settings(secret, p) + lab.add_peer(remote[addr]) +
                 ["allowed_ip=0.0.0.0/0", "allowed_ip=::/0", "endpoint=" + p.endpoint,
                  "persistent_keepalive_interval=25"])
        lab.readback(name, remote, p)
        return remote

    def healthy(since_a):
        end = time.monotonic() + 10
        while True:
            current = lab.readback(p.iface, roster, p)
            if current[ca][0] >= since_a and current[cb][0] >= start:
                break
            require(time.monotonic() < end and all(e.poll() is None for e in engines))
            time.sleep(.05)
        before = lab.readback(p.iface, roster, p)
        with contextlib.ExitStack() as trial:
            lab.traffic(fds, lab.flows(trial, fds), set(lab.CLIENTS))
        after = lab.readback(p.iface, roster, p)
        for addr in roster:
            require(all(after[addr][i] > before[addr][i] for i in (1, 2)))

    start = int(time.time())
    remote = install(a, ca, "awga")
    neighbor = install(b, cb, "awgb")
    healthy(start)
    tcp, udp = lab.open_streams(stack, fds), lab.flows(stack, fds)

    def verify_held(addrs):
        for streams in tcp, udp:
            lab.held_traffic({ip: streams[ip] for ip in addrs}, set(addrs))

    def fresh_neighbor():
        with contextlib.ExitStack() as trial:
            con = lab.flows(trial, fds)
            lab.held_traffic({cb: con[cb]}, {cb})
            with lab.bound(trial, lab.HOST, socket.SOCK_STREAM) as listener:
                listener.listen(1)
                with lab.net(fds[1]):
                    peer = lab.bound(trial, cb, socket.SOCK_STREAM)
                peer.connect(listener.getsockname())
                conn, src = listener.accept()
                with conn:
                    conn.settimeout(3)
                    require(src == peer.getsockname())
                    lab.held_traffic({cb: (peer, conn)}, {cb})

    verify_held([ca, cb])
    phases = (second, third, None) if driver is not None else (second, third)
    for index, row in enumerate(phases):
        removed = index == 2
        if index:
            # Keep B's original sockets. Pair the current A key with proven live streams.
            tcp[ca] = lab.open_streams(stack, fds)[ca]
            udp[ca] = lab.flows(stack, fds)[ca]
            verify_held([ca, cb])
        if driver is not None:
            driver.done(index + 2)
            if index == 0:
                driver.link("rotated")
                verify_held([ca, cb])
                healthy(start)
                driver.done("rotated")
            if index == 0 and driver.partial:
                pending = driver.stage("pending")
                require(pending["Addresses"][gen] == ca)
                proposed = (lab.key(pending["Public"]), None)
                require(proposed != roster[ca])
                if gen and driver.keys.get(ca) == roster[ca]:
                    # Prove stale delivery without using the file as evidence.
                    verify_held([ca, cb])
                    healthy(start)
                    print("FAIL rotation old key still delivering on awg3 during pending", flush=True)
                    raise ValueError()
                expected = {cb: roster[cb]}
                if not gen:
                    expected[ca] = proposed
                snapshot = lab.readback(p.iface, expected, p)
                previous = lab.readback("awga", remote, p)[ca]
                denied(fds, ca, tcp[ca], udp[ca])
                require(lab.readback("awga", remote, p)[ca][2] > previous[2])
                verify_held([cb])
                fresh_neighbor()
                live = lab.readback(p.iface, expected, p)
                require(all(live[cb][i] > snapshot[cb][i] for i in (1, 2)))
                driver.done("pending")
            rows = driver.stage(index + 3)
            require(rows[0] == a and rows[1] == b)
            row = rows[-1]
            if index == 0 and driver.partial:
                require(row["Public"] == pending["Public"] and row["Addresses"] == pending["Addresses"])
        old = roster[ca]
        if removed:
            require(not row["Public"] and not any(row["Files"]) and not any(row["Addresses"]))
            del roster[ca]
        else:
            roster[ca] = (lab.key(row["Public"]), None)
            require(old != roster[ca])
        if driver is None:
            lab.uapi(p.iface, lab.add_peer(old) + ["remove=true"] + lab.add_peer(roster[ca]) +
                     ["allowed_ip=" + ca + "/32"])
        before = lab.readback(p.iface, roster, p)
        require(ca not in before if removed else before[ca] == (0, 0, 0))
        previous = lab.readback("awga", remote, p)[ca]
        require(previous[0] >= start)
        denied(fds, ca, tcp[ca], udp[ca])
        require(lab.readback("awga", remote, p)[ca][2] > previous[2])
        verify_held([cb])
        fresh_neighbor()
        after = lab.readback(p.iface, roster, p)
        require(ca not in after if removed else after[ca] == (0, 0, 0))
        require(all(after[cb][i] > before[cb][i] for i in (1, 2)))
        require(all(e.poll() is None for e in engines))
        for s in tcp[ca] + udp[ca]:
            s.close()
        require(lab.readback("awgb", neighbor, p)[cb][0] >= start)
        if removed:
            break
        since_a = int(time.time())
        remote = install(row, ca, "awga")
        healthy(since_a)
        verify_held([cb])
    if driver is not None:
        driver.done(5)
        restored = driver.stage(6)
        require(restored[:5] == rows and restored[5] == restored[3])
        roster[ca] = (lab.key(restored[5]["Public"]), None)
        lab.readback(p.iface, roster, p)
        # Reopen with the saved file, forcing a fresh client handshake.
        lab.uapi("awga", lab.add_peer(remote[ca]) + ["remove=true"])
        since_a = int(time.time())
        install(restored[3], ca, "awga")
        healthy(since_a)
        verify_held([cb])
        tcp[ca] = lab.open_streams(stack, fds)[ca]
        udp[ca] = lab.flows(stack, fds)[ca]
        verify_held([ca, cb])
        driver.done(6)
        driver.link("revoked")
        verify_held([ca, cb])
        healthy(since_a)
        driver.done("revoked")
    return engines


def main():
    work = Path(os.environ["ICESLAB_ROTATION_LAB"])
    require(os.geteuid() == 0 and lab.ORDERED and work.parent == Path("/tmp"))
    lab.binary(work / "engine", lab.ORDERED_ENGINE)
    samples = None
    if os.environ.get("ICESLAB_ROTATION_AGENT") != "1":
        source = work / "samples.json"
        lab.private(source)
        require(source.stat().st_size <= 131072)
        samples = json.loads(source.read_bytes())
    parent = os.readlink("/proc/self/ns/net")
    require(parent != os.environ["ICESLAB_ROTATION_PARENT"])
    with contextlib.ExitStack() as stack:
        pids, fds = zip(child(stack, parent), child(stack, parent), strict=True)
        require(len({parent, *(os.readlink(f"/proc/self/fd/{fd}") for fd in fds)}) == 3)
        with contextlib.ExitStack() as live:
            engines = exercise(live, work, samples, pids, fds, int(lab.AWG3))
            require(all(e.poll() is None for e in engines))
        lab.links({"lo", "out0", "out1"})
        for i, fd in enumerate(fds):
            with lab.net(fd):
                lab.links({"lo", f"peer{i}"})
            lab.ip("link", "del", f"out{i}")
            with lab.net(fd):
                lab.links({"lo"})
    lab.links({"lo"})
    offset = 36 if lab.AWG3 else 32
    for proc in engines:
        require(proc.returncode == 0 and proc.stdout.read(256) ==
                f"initial offset=16\nfirst TUN read offset={offset}\n".encode("ascii"))
    print("PASS rotation", lab.IFACE, "two key changes, old denied, new live, B held and fresh TCP/UDP")


if __name__ == "__main__":
    try:
        main()
    except Exception as error:
        frames = [f"{Path(f.filename).name}:{f.lineno}" for f in traceback.extract_tb(error.__traceback__)]
        print("FAIL rotation", type(error).__name__, *frames)
        sys.exit(1)
