"""Operator pair extension of the isolated DNAT lab. No database credentials."""
import contextlib
import errno
import json
import os
import re
import secrets
import socket
import stat
import struct
import subprocess
import time
import uuid


def exchange(lab, root, stack, pids, install, restore, count):
    require = lab.require
    directory = os.environ["ICESLAB_E4_PORT_BRIDGE"]
    require(not any(k.startswith("PG") or k.endswith("DATABASE_URL") for k in os.environ), "database env")
    require(re.fullmatch(r"/tmp/iceslab-t15-[A-Za-z0-9]{8}/bridge", directory) and
            os.path.realpath(directory) == directory, "bridge")
    for d in (directory, os.path.dirname(directory)):
        info = os.lstat(d)
        require(info.st_uid == os.geteuid() and info.st_mode == stat.S_IFDIR | 0o700, "permissions")
    require(not os.listdir(directory), "stale bridge")

    def signal(name, data=b""):
        with open(os.path.join(directory, name), "xb") as f:
            f.write(data)

    def wait(name, seconds=15):
        end = time.monotonic()+seconds
        while time.monotonic() < end:
            require(not os.path.lexists(os.path.join(directory, "panel.failed")), "panel failed before "+name)
            try:
                info = os.lstat(os.path.join(directory, name))
            except FileNotFoundError:
                time.sleep(0.025)
                continue
            require(info.st_mode == stat.S_IFREG | 0o600 and info.st_uid == os.geteuid() and
                    info.st_nlink == 1 and info.st_size == 0, "bad stage")
            return
        if name == "urgent.open":
            for mark in os.listdir(directory):
                if re.fullmatch(r"urgent-error\.\d{3}\.-?[0-9]+", mark):
                    raise RuntimeError("urgent OPEN status.remaining_ms "+mark)
        if name == "session.refused":
            for mark in os.listdir(directory):
                if re.fullmatch(r"open-error\.\d{3}\.(true|false)\.\d+\.(true|false)", mark):
                    raise RuntimeError("OPEN status.denied.checks.expired "+mark)
        raise RuntimeError("timeout "+name)

    # Add only the two exact fixture addresses, never a default route.
    def ip(*args):
        subprocess.run([lab.IP, *args], check=True, timeout=3, capture_output=True)
    ip("addr", "add", "10.77.0.11/32", "dev", "br0")
    routed = os.getenv("ICESLAB_E4_PORT_ROUTER") == "1"
    remote = os.getenv("ICESLAB_E4_PORT_WITHDRAW") == "1"
    dispatch = os.getenv("ICESLAB_E4_PORT_INSTALL") == "1"
    require(not dispatch or remote, "install requires withdrawal")
    require(not remote or routed, "remote withdrawal requires AWG router")
    if routed:
        ip("addr", "add", "10.77.0.12/32", "dev", "br0")
        for peer in ("10.66.66.2", "10.66.66.3"):
            ip("route", "add", peer+"/32", "via", "10.77.0.2", "dev", "rsa0")
    else:
        ip("route", "add", "10.66.66.2/32", "dev", "rsa0")
        with lab.network(pids[0]):
            ip("addr", "add", "10.66.66.2/32", "dev", "pa0")
    with lab.network(pids[2]):
        ip("route", "add", "10.77.0.11/32", "via", "198.51.100.1", "dev", "oa0")
    activate = os.environ.get("ICESLAB_E4_PORT_ACTIVATE") == "1"
    if activate:
        # No route to the internet. The initial route for the fixture IP
        # ends on loopback. Only an OUTPUT translation can reach the veth.
        with lab.network(pids[2]):
            require({n for _, n in socket.if_nameindex()} == {"lo", "oa0"} and
                    not subprocess.check_output([lab.IP, "route", "show", "default"]),
                    "unisolated observer")
            ip("route", "add", "1.1.1.1/32", "dev", "lo")
            lab.nft("-f", "-", data=b"""create table ip upstream
add chain ip upstream fixture { type nat hook output priority -100; policy accept; }
add rule ip upstream fixture ip daddr 1.1.1.1 tcp dport 24011-24012 counter dnat to 10.77.0.11
add rule ip upstream fixture ip daddr 1.1.1.1 udp dport 24011-24012 counter dnat to 10.77.0.11
""")

            if routed:
                ip("route", "add", "8.8.8.8/32", "dev", "lo")
                ip("route", "add", "10.77.0.12/32", "via", "198.51.100.1", "dev", "oa0")
                lab.nft("-f", "-", data=b"""create table ip neighbor
add chain ip neighbor fixture { type nat hook output priority -100; policy accept; }
add rule ip neighbor fixture ip daddr 8.8.8.8 tcp dport 24011-24012 counter dnat to 10.77.0.12
add rule ip neighbor fixture ip daddr 8.8.8.8 udp dport 24011-24012 counter dnat to 10.77.0.12
""")

    def observe(proto, peers, kind):
        wait(proto+".sent", 6)
        file = os.path.join(directory, proto+".probe")
        st = os.lstat(file)
        require(st.st_mode == stat.S_IFREG | 0o600 and st.st_nlink == 1 and
                st.st_uid == os.geteuid() and 0 < st.st_size < 2048, "probe file")
        with open(file, "rb") as src:
            data = json.load(src)
        # Create fresh sockets after the challenge, including the first
        # application payload on each new connection.
        streams = [lab.Path(peers, peer_pids, 0, i, kind, panel=True, upstream=True) for i in range(2)]
        require(data["Transport"] == proto and len(data["Ports"]) == len(streams) == 2,
                "probe scope")
        values = []
        def addr(pair):
            return f"{pair[0]}:{pair[1]}"
        for path, pair in zip(streams, data["Ports"]):
            require(addr(path.target) == pair["Public"] and addr(path.private) == pair["Peer"],
                    "probe addresses")
            client, server = path.client, path.server
            require(client.getsockname() == path.local, "connection changed")
            outgoing = uuid.UUID(pair["ToPeer"]).bytes
            incoming = uuid.UUID(pair["ToObserver"]).bytes
            require(incoming != outgoing, "duplicate marker")
            client.sendall(outgoing)
            if path.kind == lab.UDP:
                received, source = server.recvfrom(64)
                server.sendto(incoming, source)
                returned, reply = client.recvfrom(64)
            else:
                received, source = server.recv(16, socket.MSG_WAITALL), server.getpeername()
                server.sendall(incoming)
                returned, reply = client.recv(16, socket.MSG_WAITALL), client.getpeername()
            require(received == outgoing and returned == incoming, "challenge mismatch")
            values.append(dict(Transport=proto, Observer=addr(client.getsockname()), Source=addr(source),
                               Receiver=addr(server.getsockname()), Reply=addr(reply),
                               AtPeer=str(uuid.UUID(bytes=received)), AtObserver=str(uuid.UUID(bytes=returned))))
        signal(proto+".reply", json.dumps(values).encode("ascii"))
        signal(proto+".observed")
        return streams

    require(count() == 0, "nonempty router after observer setup")
    signal("lab-ready")
    peer_pids = pids
    if routed:
        import runpy
        require(activate and os.path.ismount("/run"), "router guard")
        wait("profiles.ready", 180)
        module = runpy.run_path(os.path.join(root, "test-e4-awg-router-link.py"))
        router = module["Router"](stack, directory, pids)
        peer_pids = router.peers
        signal("tunnel.live")
    wait("issued", 180)
    started = time.monotonic()

    def elapsed(stage):
        if os.getenv("ICESLAB_E4_PORT_SCHEDULED") == "1":
            print("T15 elapsed_ms", stage, int((time.monotonic()-started)*1000), flush=True)
    test = "TestAWGPortPanelKernel"
    server = subprocess.Popen([os.path.join(root, "server.test"), "-test.run", "^"+test+"$",
                               "-test.v", "-test.count=1", "-test.timeout=48s"],
                              env=dict(os.environ, GORACE="atexit_sleep_ms=0"),
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    def stop():
        if server.poll() is None:
            server.kill()
        server.wait(timeout=3)
    stack.callback(stop)
    wait("listening", 6)
    tables, drains, markers = {}, {}, {}
    protocols = ("tcp", "udp")
    def table_names():
        names = json.loads(lab.nft("-j", "list", "tables"))["nftables"]
        return {r["table"]["name"] for r in names if "table" in r and
                re.fullmatch(lab.TABLE, r["table"]["name"])}

    def check_disabled(name):
        stamp = lab.permit(name, False)
        rows = json.loads(lab.nft("-j", "list", "table", "ip", name))["nftables"]
        require(sum(bool(r.get("chain", {}).get("hook")) for r in rows) == 4 and
                not any(r.get("chain", {}).get("name") == "activated" for r in rows),
                "preparation opened prematurely")
        return stamp

    if dispatch:
        previous = set()
        for proto in protocols:
            wait(proto+".disabled", 6)
            names = table_names()
            require(previous < names and len(names) == len(previous)+1, "missing closed table")
            name, = names-previous
            previous = names
            stamp = check_disabled(name)
            signal(proto+".checked")
            wait(proto+".armed", 6)
            lab.permit(name, True, stamp, lifetime=30)
            tables[proto] = name, stamp
        if os.getenv("ICESLAB_E4_PORT_SCHEDULED") == "1":
            print("T15 River: two disabled prepares, distinct TCP and UDP gates opened", flush=True)
        else:
            print("T15 mTLS: two disabled prepares, wrong intent denied, both armed once, replay refused", flush=True)
    else:
        for proto in protocols:
            os.environ["ICESLAB_DNAT_PROTO"] = proto
            _, _, crash, digest, plans, stamps, _ = install("a")
            require(digest is None and len(plans) == 1, "unverified dispatch")
            name, = plans
            tables[proto] = (name, stamps[name])
            crash(True)
    require(tables["tcp"][0] != tables["udp"][0], "shared table")
    challenges = []
    with contextlib.ExitStack() as peers:
        lost = os.environ.get("ICESLAB_E4_PORT_LOSS") == "1"
        export_loss = os.environ.get("ICESLAB_E4_PORT_EXPORT_LOSS") == "1"
        require(not (lost and export_loss) and (activate or not (lost or export_loss)), "invalid permit test")
        tcp, stamp = tables["tcp"]

        def drop_tcp():
            # Remove just the TCP element, preserving the table,
            # activation witness and UDP mapping.
            lab.permit(tcp, True, stamp, lifetime=30)
            rows = json.loads(lab.nft("-j", "-a", "list", "table", "ip", tcp))["nftables"]
            gate, = [r["set"] for r in rows if "set" in r and r["set"]["handle"] == stamp[1]]
            require(gate["table"] == tcp and re.fullmatch("permit_[a-f0-9]{32}", gate["name"]),
                    "wrong permit")
            lab.nft("flush", "set", "ip", tcp, gate["name"])
            lab.permit(tcp, False, stamp)
            rows = json.loads(lab.nft("-j", "-a", "list", "table", "ip", tcp))["nftables"]
            chains = [r["chain"]["name"] for r in rows if "chain" in r]
            require(chains.count("activated") == 1 and
                    not any(k.startswith("withdrawn_") for k in chains), "unexpected withdrawal")

        if activate:
            require(count() == 0, "existing mapping before challenge")
            signal("live")
            elapsed("armed")
            paths = observe("tcp", peers, lab.TCP)
            if lost or export_loss:
                wait("permit.ready", 5)
                drop_tcp()
                signal("permit.lost")
            paths.extend(observe("udp", peers, lab.UDP))
            with lab.network(pids[2]):
                rows = json.loads(lab.nft("-j", "list", "table", "ip", "upstream"))["nftables"]
                packets = [expr["counter"]["packets"] for row in rows
                           for expr in row.get("rule", {}).get("expr", []) if "counter" in expr]
                require(packets == [2, 2], "upstream NAT")
            if routed:
                wait("owner.ready", 6)
                elapsed("exported")
                # The daemon must find the WAN ports free. Do not reuse
                # the verification sockets as client traffic.
                challenges = [(p.kind, p.local, p.target) for p in paths]
                lab.close_streams(paths)
                for p in paths:
                    p.listener.close()
                    p.client.close()
                    p.server.close()
                paths = router.install(lab, peers)
                require(not any((p.kind, p.local, p.target) in challenges for p in paths),
                        "challenge tuple reused")
                with lab.network(pids[2]):
                    rows = json.loads(lab.nft("-j", "list", "table", "ip", "upstream"))["nftables"]
                    packets = [expr["counter"]["packets"] for row in rows
                               for expr in row.get("rule", {}).get("expr", []) if "counter" in expr]
                    require(packets == [4, 4], "missing new upstream traffic")
                router.isolation_probe(lab, paths, tables)
                signal("router.isolated")
                signal("router.probed")
                elapsed("routed")
            wait("activation.checked", 6)
            if not lost and not routed:
                print("T15 private owner export:", "refused after TCP gate loss" if export_loss else "TCP only", flush=True)
            if not routed:
                print("T15 isolated upstream:", "TCP rolled back" if lost else "TCP active",
                      "late UDP activation refused", flush=True)
        else:
            paths = [lab.Path(peers, pids, 0, i, kind, panel=True)
                     for kind in (lab.TCP, lab.UDP) for i in range(2)]
            signal("live")
        original = [(path.kind, path.local, path.target) for path in paths]
        if routed:
            original.extend(challenges)
            require(len(paths) == 4 and 4 <= count() <= 8, "missing router mappings")
        else:
            require(count() == 4, "missing packet mappings")
        wait("revoked", 6)
        for path in paths:
            if not (lost or export_loss) or path.kind == lab.UDP:
                path.exchange(path.client, path.server)
        if not (lost or export_loss or remote):
            drop_tcp()
        signal("empty")
        wait("empty.checked", 6)
        if remote:
            # Neither the harness nor the watcher may write the exit gates.
            for path in paths:
                path.exchange(path.client, path.server)
            for name, identity in tables.values():
                lab.permit(name, True, identity, lifetime=30)
            signal("withdraw.ready")
            wait("withdraw.closed", 6)
            for name, identity in tables.values():
                lab.permit(name, False, identity)
                rows = json.loads(lab.nft("-j", "list", "table", "ip", name))["nftables"]
                require(sum("hook" in r.get("chain", {}) for r in rows) == 4 and
                        sum(bool(re.fullmatch("withdrawn_[a-f0-9]{32}", r.get("chain", {}).get("name", "")))
                            for r in rows) == 1, "missing close or early removal")
            require(count() >= 4, "no held connections at withdrawal")
        else:
            for path in paths:
                if path.kind == lab.UDP:
                    path.exchange(path.client, path.server)
            for proto in protocols:
                os.environ["ICESLAB_DNAT_PROTO"] = proto
                name, identity = tables[proto]
                lab.permit(name, proto == "udp", identity, lifetime=30)
                read, phase, finish = restore("restore", None)
                action, generation = read().split()
                require(action == "CLOSED" and int(generation) > 0, "missing kernel close")
                if not routed and activate:
                    phase("applied")
                    require(read() == "CLOSE-VERIFIED", "close confirmation and read-only replay")
                finish(routed or not activate)
                lab.permit(name, False, identity)
        signal("closed")
        elapsed("closed")
        wait("closed.checked", 6)
        for proto in (() if remote else protocols):
            os.environ["ICESLAB_DNAT_PROTO"] = proto
            read, phase, finish = restore("drain" if proto == "tcp" else "drain-stale", None)
            require(read() == "RETAINED" and count() >= 4, "early cleanup")
            drains[proto] = read, phase, finish
        lab.denied(paths, [tables[p][0] for p in protocols])
        lab.close_streams(paths)
        # Stop the original TCP senders after the complete denial check.
        # The following probes use independent sockets on the AWG entry.
        idle_since = time.monotonic()
        if routed and not router.live_lan:
            router.close(peers, paths)
            signal("router.denied")
    print("T15 PG revoke:", len(paths), "held and fresh paths denied, reservations retained", flush=True)
    lab.await_empty(count, original, pids, idle_since=idle_since)
    elapsed("drained")
    if remote:
        signal("withdraw.idle")
        wait("withdraw.drained", 8)
        for proto, (name, identity) in tables.items():
            require(lab.retired(name) == identity[0], "replaced table")
            lab.permit(name, False, identity)
            rows = json.loads(lab.nft("-j", "list", "table", "ip", name))["nftables"]
            marker, = [r["chain"]["name"] for r in rows
                       if re.fullmatch("drained_[a-f0-9]{32}", r.get("chain", {}).get("name", ""))]
            signal(proto+".attempt", marker[8:].encode("ascii"))
    else:
        for proto in protocols:
            read, phase, finish = drains[proto]
            phase("drained")
            if proto == "udp":
                # TCP removal advanced NFNL generation. The old UDP transaction
                # cannot write anything. Re-open its existing journal and check
                # both ownership and conntrack again before proposing removal.
                require(read() == "STALE", "UDP ignored concurrent generation")
                finish()
                os.environ["ICESLAB_DNAT_PROTO"] = proto
                read, phase, finish = restore("drain-fresh", None)
                print("T15 stale UDP removal rejected after TCP, new readback", flush=True)
            action, generation, marker = read().split()
            require(action == "DRAINED" and int(generation) > 0 and count() == 0, "unexpected drain")
            if not routed and activate:
                phase("removed")
                require(read() == "DRAIN-VERIFIED", "drain confirmation and read-only replay")
            finish(routed or not activate)
            name, identity = tables[proto]
            require(lab.retired(name) == identity[0], "wrong kernel table")
            lab.permit(name, False, identity)
            require(re.fullmatch("drained_[a-f0-9]{32}", marker), "wrong cleanup marker")
            forged = "drained_"+secrets.token_hex(16)
            require(forged != marker, "marker collision")
            markers[proto] = marker, forged
        if not routed and activate:
            print("T15 TCP/UDP: close and drain returned, read-only replay verified", flush=True)
        for proto in protocols:
            marker, forged = markers[proto]
            lab.nft("rename", "chain", "ip", tables[proto][0], marker, forged)
        signal("forged")
        wait("forged.checked")
        for proto in protocols:
            marker, forged = markers[proto]
            lab.nft("rename", "chain", "ip", tables[proto][0], forged, marker)
            signal(proto+".attempt", marker[8:].encode("ascii"))
            if routed and proto == "tcp":
                # Keep the mismatched UDP marker through the first River pass.
                signal("partial")
                wait("partial.checked")
    require(count() == 0, "late mapping")
    signal("clean")
    elapsed("clean")
    def verify_server():
        out, _ = server.communicate(timeout=16)
        lines = out.splitlines()
        if not (server.returncode == 0 and len(lines) == 3 and lines[0] == "=== RUN   "+test and
                re.fullmatch(r"--- PASS: "+test+r" \([0-9.]+s\)", lines[1]) and lines[2] == "PASS"):
            where = re.findall(r"awg_port_panel_linux_test\.go:[0-9]+", out)
            facts = re.findall(r"install counts arm=\d+ commit=\d+ confirmed=\d+ open=\d+|(?:recovery|install) statuses \[[0-9 ]+\]", out)
            raise RuntimeError("kernel receipt "+",".join(where+facts))
        wait("observed")

    if not dispatch:
        verify_server()
    require(count() == 0, "mapping after confirmation")
    if remote:
        print("T15 River: four crossed withdrawals refused, both gates closed, both receipts verified after drain", flush=True)
    else:
        print("T15 mTLS permits: 2 live, 4 swapped proofs refused, empty TCP refused with UDP live, 2 closed refused", flush=True)
        if routed:
            print("T15 River: TCP released, UDP retained, new worker confirms UDP only", flush=True)
        else:
            print("T15 kernel receipts: 4 conflicts, 2 confirmations, no replay RPC", flush=True)
    if dispatch:
        for stage in ("prepare", "arm"):
            early = stage == "arm" and os.getenv("ICESLAB_E4_PORT_URGENT") == "1"
            if early:
                wait("urgent.open", 6)
                name, = table_names()-previous
                stamp = lab.permit(name, True, lifetime=30)
                router.check_neighbor()
                begin = time.monotonic()
                signal("urgent.observed")
            wait(stage+".lost", 6)
            names = table_names()
            new, = names-previous
            if early:
                require(new == name and names == previous | {name}, "changed installation")
                if os.getenv("ICESLAB_E4_PORT_MISSED") == "1":
                    wait("urgent.missed", .25)
                    lab.permit(name, True, stamp, lifetime=30)
                    require(count() == 0, "unexpected mapping before recovery")
                    router.check_neighbor()
                    signal("urgent.live")
                    signal(stage+".inspected")
                    wait("urgent.pending", 3)
                    wait("urgent.closed", 5)
                else:
                    wait("urgent.closed", .25)
                require(lab.retired(name) == stamp[0] and count() == 0, "handler left OPEN live")
                print("T15 OPEN reply loss to retirement_ms", int((time.monotonic()-begin)*1000), flush=True)
                lab.permit(name, False, stamp)
                router.witness.retired_tcp(pids[2], paths)
                require(lab.retired(name) == stamp[0] and count() == 0, "unexpected retired path")
                signal("urgent.denied")
                print("T15 retired OPEN: two fresh SYNs dropped on exit, zero at AWG and LAN, neighbor live", flush=True)
            else:
                name = new
                stamp = check_disabled(name) if stage == "prepare" else lab.permit(name, True, lifetime=30)
            previous = names
            if early and os.getenv("ICESLAB_E4_PORT_MISSED") == "1":
                wait("urgent.recovered", 6)
            else:
                signal(stage+".inspected")
            wait(stage+".clean", 6)
            require(lab.retired(name) == stamp[0] and count() == 0, "lost response cleanup")
            signal(stage+".retired")
            elapsed(stage)
        print("T15 lost PREPARE and OPEN results: both retired separately without reissue", flush=True)
    if os.getenv("ICESLAB_E4_PORT_SCHEDULED") == "1":
        # Either the lookup process or the ARM session is lost. Both
        # reserved sockets must stay held until the independent cleanup.
        wait("outage.staged", 6)
        current = table_names()
        outage, = current-previous
        require(previous < current, "lost earlier tables during outage")
        previous = current
        stamp = check_disabled(outage)

        open_loss = os.getenv("ICESLAB_E4_PORT_OPEN_LOSS") == "1"
        udp_outage = os.getenv("ICESLAB_E4_PORT_LIVE_UDP") == "1"
        if udp_outage:
            require(router.live_lan and router.witness.protocol == "udp" and
                    os.getenv("ICESLAB_E4_PORT_SESSION_AFTER") == "6", "wrong UDP setup")

        def held(expected):
            for port in (24011, 24012):
                with socket.socket(socket.AF_INET, lab.UDP if udp_outage else lab.TCP) as sock:
                    try:
                        sock.bind(("10.77.0.11", port))
                    except OSError as error:
                        require(expected and error.errno == errno.EADDRINUSE, "outage bind error")
                    else:
                        require(not expected, "unguarded outage port")

        def generation():
            # Read-only NFT_MSG_GETGEN in the isolated exit network namespace.
            with socket.socket(socket.AF_NETLINK, socket.SOCK_RAW, 12) as channel:
                channel.settimeout(.4)
                channel.sendto(struct.pack("=IHHIII", 20, 0xa10, 1, 1, 0, 0), (0, 0))
                data, source = channel.recvfrom(4096)
            require(source == (0, 0) and len(data) >= 28 and
                    struct.unpack_from("=IH", data) == (len(data), 0xa0f) and
                    struct.unpack_from("=I", data, 8)[0] == 1 and
                    struct.unpack_from("=HH", data, 20) == (8, 1), "invalid generation reply")
            value = struct.unpack_from("!I", data, 24)[0]
            require(0 < value < 2**32-2, "invalid initial generation")
            return value

        held(True)
        initial = generation()
        after = int(os.getenv("ICESLAB_E4_PORT_SESSION_AFTER", "0"))
        closed_ack = after in (4, 6) and not open_loss
        if open_loss:
            require(after == 6 and router.live_lan, "invalid OPEN mode")
        if after:
            router.witness.prepare(pids[2], count)
            if router.live_lan:
                with contextlib.ExitStack() as controls:
                    router.lan_checks(controls, paths)
                router.witness.expect(router.witness.expected)
                signal("router.lan-before")
        signal("outage.disabled")
        if after:
            pending = after >= 2
            wait("session.submitted" if pending else "session.before-submit", 5)

            def check_submission():
                lab.permit(outage, False, stamp)
                rows = json.loads(lab.nft("-j", "list", "table", "ip", outage))["nftables"]
                gate, = [r["set"]["name"] for r in rows
                         if re.fullmatch("permit_[a-f0-9]{32}", r.get("set", {}).get("name", ""))]
                names = [r["chain"]["name"] for r in rows if "chain" in r and "hook" not in r["chain"]]
                expected = ["pending_"+gate.removeprefix("permit_")] if pending else []
                require(names == expected and generation() == initial+int(pending), "wrong closed submission")

            check_submission()
            router.witness.observe(count, outage, defer_wait=open_loss)
            if router.live_lan:
                with contextlib.ExitStack() as controls:
                    router.lan_checks(controls, paths)
                router.witness.expect(router.witness.expected)
                signal("router.lan-during")
            check_submission()
            signal("session.pending-closed" if pending else "session.blocked")
            if open_loss:
                # Exact drops, neighbor, LAN and pending rule were already
                # verified. Keep watching the same sockets during refusal.
                router.witness.check_late()
        session_loss = os.getenv("ICESLAB_E4_PORT_SESSION_LOSS") == "1"
        if session_loss:
            # The mTLS handler has the status, but has not written the
            # response. No River withdrawal can have closed the gate yet.
            wait("session.returned", 6)
            if open_loss:
                phases, = [s for s in os.listdir(directory) if re.fullmatch(r"open-ms(?:\.-?[0-9]+){4}", s)]
                wait(phases)
                print("T15 OPEN remaining_ms arrival/disconnect/probes/return", *phases.split(".")[1:], flush=True)
            if closed_ack:
                wait("session.ready-closed", 1)
                check_submission()
                held(True)
                signal("session.sealed")
            elif not os.path.exists(os.path.join(directory, "session.open")):
                wait("session.refused", 1)
                lab.permit(outage, False, stamp)
                require(generation() == initial+(2 if after >= 2 else 1),
                        "gate not sealed before handler reply")
                held(True)
                signal("session.sealed")
        wait("session.withdrawn" if session_loss else "outage.restarted", 6)
        if session_loss and os.path.exists(os.path.join(directory, "session.open")):
            lab.permit(outage, True, stamp, lifetime=30)
            raise RuntimeError("permit opened after the installer session disappeared")
        lab.permit(outage, False, stamp)
        changes = generation()-initial
        require(changes == (2 if open_loss or after in (2, 3, 5) else 1), "unexpected outage commits")
        print("T15 outage: prior affirmative checks", after, "kernel commits", changes, flush=True)
        rows = json.loads(lab.nft("-j", "list", "table", "ip", outage))["nftables"]
        chains = [row["chain"] for row in rows if "chain" in row]
        require(sum("hook" in c for c in chains) == 4, "early removal")
        if closed_ack:
            # The failed transaction cannot open a closed submission.
            # It remains pending until the separate withdrawal worker runs.
            check_submission()
        else:
            require(sum(bool(re.fullmatch("withdrawn_[a-f0-9]{32}", c["name"])) for c in chains) == 1,
                    "missing outage close")
            require(not any(c["name"].startswith("pending_") for c in chains), "pending marker survived close")
        held(True)
        if after:
            router.witness.drain(count, outage)
        # Use the same observer and upstream translation as the live case.
        # The upstream IP exists only on lo in this isolated namespace.
        with lab.network(pids[2]):
            require(not subprocess.check_output([lab.IP, "route", "show", "default"]), "observer default route")
            def upstream_counts():
                rules = json.loads(lab.nft("-j", "list", "table", "ip", "upstream"))["nftables"]
                return [v["counter"]["packets"] for row in rules
                        for v in row.get("rule", {}).get("expr", []) if "counter" in v]
            before = upstream_counts()
        if not udp_outage:
            for offset in range(2):
                drops = lab.counters(outage)
                with contextlib.ExitStack() as probes:
                    with lab.network(pids[2]):
                        syn = probes.enter_context(socket.socket(socket.AF_INET, lab.TCP))
                        syn.bind(("198.51.100.2", 0))
                        syn.setblocking(False)
                        require(syn.connect_ex(("1.1.1.1", 24011+offset)) == errno.EINPROGRESS,
                                "outage SYN not attempted")
                    lab.quiet(([syn], [syn]), 0.15)
                    final = lab.counters(outage)
                    require(final[0] > drops[0] and final[1:] == drops[1:] and count() == 0,
                            "outage SYN not denied at exit")
            with lab.network(pids[2]):
                require(upstream_counts() == [before[0]+2, before[1]], "outage observer paths")
        if after:
            router.witness.expect(router.witness.expected)
            router.check_neighbor()
            if router.live_lan:
                with contextlib.ExitStack() as controls:
                    router.close(controls, paths)
                router.witness.expect(router.witness.expected)
                signal("router.lan-after")
                signal("router.denied")
                print("T15 LAN: 3 x 2 TCP + 2 UDP via AWG and miniupnpd while exit closed", flush=True)
            if udp_outage:
                router.witness.sent(3)
                signal("session.udp.checked")
                print("T15 UDP: 6 sent, 6 exit drops, 0 at entry, AWG device and LAN, neighbor live", flush=True)
            else:
                signal("session.syn.checked")
                print("T15 observation: 0 SYN at entry and AWG device, 0 LAN,",
                      "2 old and 2 fresh denied after close, neighbor live during and after", flush=True)
        signal("outage.denied")
        wait("outage.clean", 6)
        require(lab.retired(outage) == stamp[0] and count() == 0, "outage premature reuse")
        held(False)
        signal("outage.retired")
        elapsed("session-clean" if session_loss else "restarted")
        if session_loss:
            proto = "UDP" if udp_outage else "TCP"
            print(f"T15 installer session lost: 2 fresh {proto} drops, both sockets held until cleanup", flush=True)
        else:
            print("T15 lookup offline at ARM: 2 fresh TCP drops, sockets retained through restart, released after cleanup", flush=True)
    wait("race-issued")
    if dispatch:
        racing, = table_names()-previous
        check_disabled(racing)
        require(not any(n.endswith((".plan", ".intent", ".pinned")) for n in os.listdir(directory)),
                "file dispatch detected")
    else:
        os.environ["ICESLAB_DNAT_PROTO"] = "race"
        install("a")
    with contextlib.ExitStack() as listeners:
        peers = []
        for offset in range(2):
            with lab.network(peer_pids[0]):
                peer = listeners.enter_context(socket.socket(socket.AF_INET, lab.UDP))
                peer.bind(("10.66.66.2", (24011 if routed else 31011)+offset))
                peers.append(peer)
            with lab.network(pids[2]):
                probe = listeners.enter_context(socket.socket(socket.AF_INET, lab.UDP))
                probe.bind(("198.51.100.2", 0))
                probe.sendto(secrets.token_bytes(32), ("10.77.0.11", 24011+offset))
        lab.quiet((peers, []), 0.4)
    signal("race-closed")
    elapsed("replaced")
    if dispatch:
        verify_server()
    if os.getenv("ICESLAB_E4_PORT_SCHEDULED") == "1":
        print("T15 interrupted before pin, no ARM, UDP replacement closed", flush=True)
    else:
        print("T15 revoke won before pin, no ARM, UDP replacement closed", flush=True)
