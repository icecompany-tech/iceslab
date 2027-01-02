"""T14 isolated inner-IP packet probes. Run via test-e4-awg-fence.sh only."""

import base64
import errno
import hashlib
import json
import os
import re
import select
import socket
import subprocess
import sys
import time
from contextlib import ExitStack, contextmanager
from pathlib import Path


def require(condition, reason):
    if not condition:
        raise SystemExit("FAIL AWG device fence: " + reason)


@contextmanager
def in_netns(fd):
    with open("/proc/self/ns/net", "rb") as home:
        os.setns(fd, os.CLONE_NEWNET)
        try:
            yield
        finally:
            os.setns(home.fileno(), os.CLONE_NEWNET)


def check_links(expected):
    links = {name for _, name in socket.if_nameindex()}
    require(links == expected, "unexpected links")
    for family in ("-4", "-6"):
        routes = subprocess.check_output(
            ["/usr/sbin/ip", family, "route", "show", "table", "all", "default"], timeout=3
        )
        require(not routes.strip(), "unexpected default route")


def plan(binary):
    name = "TestAWGDeviceFenceLab"
    result = subprocess.run(
        [binary, "-test.v", "-test.run", f"^{name}$", "-test.timeout", "10s"],
        stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=15, text=True,
    )
    lines = result.stdout.splitlines()
    events = [line.strip() for line in lines if line.strip().startswith(("=== ", "--- "))]
    require(result.returncode == 0 and len(events) == 2 and
            events[0] == "=== RUN   " + name and events[1].startswith("--- PASS: " + name + " (")
            and lines[-1] == "PASS", "Go test missing, skipped, duplicated or failed")
    plans = [line.split() for line in lines if line.startswith("FENCE ")]
    require(len(plans) == 1 and len(plans[0]) == 4, "expected one synthetic plan")
    _, first, neighbor, encoded = plans[0]
    return int(first), int(neighbor), base64.b64decode(encoded, validate=True)


def nft(*args, batch=None):
    return subprocess.run(
        ["/usr/sbin/nft", *args], input=batch, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
        env={"LC_ALL": "C", "TZ": "UTC"}, timeout=4,
    )


def drops():
    result = nft("-j", "-nn", "list", "table", "inet", "iceslab_awg0_devices")
    require(result.returncode == 0, "table missing")
    counts = {"guard_iif": 0, "guard_oif": 0}
    for item in json.loads(result.stdout)["nftables"]:
        if "rule" not in item:
            continue
        rule = item["rule"]
        if rule["expr"][-1] == {"drop": None}:
            counts[rule["chain"]] += sum(e["counter"]["packets"] for e in rule["expr"] if "counter" in e)
    return counts


def endpoint(stack, namespace, address, kind):
    with in_netns(namespace):
        s = stack.enter_context(socket.socket(socket.AF_INET, kind))
        s.settimeout(1)
        s.bind((address, 0))
        return s


def flows(stack, peer, router, remote, kinds=(socket.SOCK_STREAM, socket.SOCK_DGRAM)):
    # The sockets retain their creating namespace. Keep both ends open for
    # the entire test, including TCP sessions established before installation.
    pairs = []
    for last in (11, 12, 13):
        for ns, ip in ((router, "10.77.0.1"), (remote, "192.0.2.2")):
            for kind in kinds:
                source = endpoint(stack, peer, f"10.77.0.{last}", kind)
                target = endpoint(stack, ns, ip, kind)
                if kind == socket.SOCK_STREAM:
                    target.listen(1)
                    source.connect(target.getsockname())
                    conn, addr = target.accept()
                    target = stack.enter_context(conn)
                    target.settimeout(1)
                    require(addr == source.getsockname(), "wrong routed peer")
                else:
                    source.connect(target.getsockname())
                    target.connect(source.getsockname())
                pairs.append((last, source, target))
    return pairs


def probe(pairs, allowed, phase):
    pending = {}
    denied = []
    for last, client, upstream in pairs:
        for tx, rx in ((client, upstream), (upstream, client)):
            marker = os.urandom(16)
            try:
                tx.sendall(marker)
            except PermissionError as err:
                # Local postrouting DROP can be returned synchronously.
                # Require the actual kernel drop as well as peer silence.
                require(err.errno == errno.EPERM and last not in allowed and
                        tx.getsockname()[0] == "10.77.0.1" and rx.getpeername()[0] == "10.77.0.1",
                        f"{phase}: unexpected send refusal")
            if last in allowed:
                pending[rx] = marker
            else:
                denied.append(rx)
    sent = (time.time(), time.monotonic())
    for rx, marker in pending.items():
        data = rx.recv(len(marker), socket.MSG_WAITALL)
        require(data == marker, f"{phase}: missing or incorrect control")
    if denied:
        # Even EOF is a failure. All negative sockets were live at baseline.
        ready, _, errors = select.select(denied, [], denied, 0.45)
        require(not ready and not errors, f"{phase}: closed flow received data or failed")
    print(f"{phase} directions allowed={len(pending)} blocked={len(denied)}", flush=True)
    return sent


def fresh_tcp(peer, router, remote, allowed, phase):
    """Probe new TCP handshakes in both directions on both paths."""
    with ExitStack() as stack:
        denied = []
        for ns, ip in ((router, "10.77.0.1"), (remote, "192.0.2.2")):
            for last in (11, 12, 13):
                a = (peer, f"10.77.0.{last}")
                b = (ns, ip)
                for source, target in ((a, b), (b, a)):
                    server = endpoint(stack, *target, socket.SOCK_STREAM)
                    server.listen(1)
                    client = endpoint(stack, *source, socket.SOCK_STREAM)
                    client.settimeout(0.20 if last not in allowed else 1)
                    try:
                        client.connect(server.getsockname())
                    except (socket.timeout, PermissionError) as err:
                        require(last not in allowed, phase + ": control connect failed")
                        if isinstance(err, PermissionError):
                            require(err.errno == errno.EPERM and source == (router, "10.77.0.1"),
                                    phase + ": unexpected TCP refusal")
                        denied.append(server)
                        continue
                    require(last in allowed, phase + ": new TCP connection admitted")
                    conn, actual = server.accept()
                    with conn:
                        conn.settimeout(1)
                        require(actual == client.getsockname(), phase + ": control source changed")
                        for sender, receiver in ((client, conn), (conn, client)):
                            data = os.urandom(16)
                            sender.sendall(data)
                            require(receiver.recv(16, socket.MSG_WAITALL) == data, phase + ": new TCP data")


        # Keep every refused listener open through the final probe, then
        # check them together to catch late completions and socket errors.
        if denied:
            ready, _, errors = select.select(denied, [], denied, 0.45)
            require(not ready and not errors, phase + ": late TCP connection or error")


def scheduler_probes(proc, check, outage, pairs):
    bridge = Path(os.environ["ICESLAB_E4_AWG_BRIDGE_DIR"])
    require(re.fullmatch(r"/tmp/iceslab-awg-scheduler\.[A-Za-z0-9]{8}/bridge", str(bridge))
            and bridge.resolve(strict=True) == bridge, "scheduler bridge path")
    for directory in (bridge.parent, bridge):
        info = directory.stat()
        require(directory.is_dir() and info.st_uid == 0 and info.st_mode & 0o777 == 0o700,
                "private scheduler directory required")
    require(not any(bridge.iterdir()), "stale scheduler bridge")

    def signal(path):
        with path.open("xb"):
            pass

    # Leave the bridge empty for panel bootstrap. Each .checked is written
    # by the node only after verifying the actual peer set and request count.
    signal(bridge.parent / "topology.ready")
    phases = [("lease-active", {11, 12}), ("lease-renewed", {11, 12}), ("lease-reduced", {12})]
    if outage:
        phases.extend([("lease-isolated", {12}), ("lease-last-live", {12}),
                       ("lease-expired", set()), ("lease-replayed", set())])
    phases.append(("lease-withdrawn", set()))
    for phase, allowed in phases:
        deadline = time.monotonic() + (130 if phase == "lease-last-live" else 65)
        marker = bridge / (phase + ".checked")
        while not marker.exists():
            if proc.poll() is not None:
                locations = re.findall(rb"([a-z_]+_test\.go:[0-9]+):", proc.stdout.read(8192))
                require(False, phase + ": node exited " + " ".join(loc.decode() for loc in locations))
            require(time.monotonic() < deadline, phase + ": missing node check")
            time.sleep(0.05)
        for item in (bridge / phase, marker):
            info = item.lstat()
            require(item.is_file() and not item.is_symlink() and info.st_uid == 0
                    and info.st_mode & 0o777 == 0o600, "unsafe scheduler marker")
        if outage and phase == "lease-isolated":
            until = bridge / (phase + ".until")
            require(not until.is_symlink() and until.is_file(), phase + ": missing cutoff")
            cutoff = int(until.read_text())
            remaining = cutoff - time.time()
            require(30 < remaining <= 120, phase + ": invalid remaining time")
            mono_cutoff = time.monotonic() + remaining
        if phase == "lease-expired":
            wall, mono = time.time() - cutoff, time.monotonic() - mono_cutoff
            require(0 <= min(wall, mono) < 3 and abs(wall - mono) <= 5,
                    phase + ": missing second cutoff window")
        check(allowed, phase)
        if phase == "lease-last-live":
            require(time.time() < cutoff and time.monotonic() < mono_cutoff, phase + ": late live control")
        signal(bridge / (phase + ".probed"))
        if phase == "lease-last-live":
            # Real time and the monotonic timer may diverge. A probe at
            # the later boundary alone could hide a missing early deny.
            while True:
                wall, mono = time.time() - cutoff, time.monotonic() - mono_cutoff
                require(abs(wall - mono) <= 5 and max(wall, mono) < 2,
                        "lease-first-cutoff: clock or sampling bound")
                if max(wall, mono) >= 0.25:
                    break
                time.sleep(0.05)
            before = drops()
            # Timestamp the actual send interval, excluding counter reads
            # and the receiver silence window. With closely spaced timers
            # there may be no observable gap. Never claim two distinct
            # deadline observations in that case.
            start = time.time() - cutoff, time.monotonic() - mono_cutoff
            sent_wall, sent_mono = probe(pairs, set(), "lease-first-cutoff")
            finish = sent_wall - cutoff, sent_mono - mono_cutoff
            require(0 <= max(start) <= max(finish) < 2
                    and all(x <= y for x, y in zip(start, finish)),
                    "lease-first-cutoff: missed send window")
            if min(start) < 0 and min(finish) < 0 and (start[0] < 0) == (finish[0] < 0):
                observation = "between"
            else:
                require(max(abs(w - m) for w, m in (start, finish)) <= 0.5,
                        "lease-first-cutoff: distinct deadlines missed")
                observation = "combined"
            print("lease-cutoff observation=" + observation, flush=True)
            after = drops()
            require(all(after[k] >= before[k] + 6 for k in before),
                    "lease-first-cutoff: missing flow drops")
    signal(bridge / "lease-finish")


def driver(binary, pairs, peer, router, remote, scheduler):
    name = "TestE4AWGDeviceMTLS" if scheduler else "TestAWGDeviceFenceDriver"
    path = Path(binary)
    env = os.environ.copy()
    if scheduler:
        require(not any(k.startswith("PG") for k in env)
                and "ICESLAB_PRODUCT_ACCESS_TEST_DATABASE_URL" not in env, "database environment")
        env["ICESLAB_E4_AWG_GENERATION"] = "lease"
        env["ICESLAB_AWG_FENCE_DRIVER"] = "1"
    else:
        require(env.get("ICESLAB_AWG_FENCE_DRIVER") == "1", "driver not selected")
    require(path.is_absolute() and path.name == "server.test" and not path.is_symlink()
            and path.is_file() and path.stat().st_uid == 0 and path.stat().st_mode & 0o777 == 0o700
            and path.parent.stat().st_uid == 0 and path.parent.stat().st_mode & 0o777 == 0o700,
            "private binary required")
    with path.open("rb") as test:
        require(hashlib.file_digest(test, "sha256").hexdigest() == os.environ.get("ICESLAB_AWG_FENCE_SHA256"),
                "test binary changed")
    fresh_tcp(peer, router, remote, {11, 12, 13}, "baseline")
    outage = scheduler and env.get("ICESLAB_E4_AWG_OUTAGE") == "1"
    budget = "255s" if outage else "160s" if scheduler else "55s"
    proc = subprocess.Popen(
        [binary, "-test.v", "-test.run", f"^{name}$", "-test.timeout", budget, "-test.count=1"], env=env,
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, bufsize=0,
    )

    def event(phase, command=None):
        if command is not None:
            proc.stdin.write((command + "\n").encode("ascii"))
        require(select.select([proc.stdout], [], [], 12)[0], "timeout waiting for " + phase)
        line = proc.stdout.readline(512).decode("ascii", "replace").strip()
        if phase == "active":
            # startAWGDevicesTestServer probes the listening socket once,
            # before TLS. Permit only its loopback EOF and no test event.
            if re.fullmatch(r"(?:\d{4}/\d\d/\d\d \d\d:\d\d:\d\d )?http: TLS handshake error from 127\.0\.0\.1:\d+: EOF", line):
                require(select.select([proc.stdout], [], [], 12)[0], "no lease after readiness")
                line = proc.stdout.readline(512).decode("ascii", "replace").strip()
            match = re.fullmatch(r"DRIVER active (\d+) (\d+) (\d+)", line)
            if match:
                return tuple(map(int, match.groups()))
        elif phase == "pass":
            if re.fullmatch(r"--- PASS: " + name + r" \([0-9.]+s\)", line):
                return
        elif line == phase:
            return
        # Never expose a raw response, packet or key on failure.
        loc = re.search(r"([a-z_]+_test\.go:[0-9]+):", line)
        reason = next((word for word in ("TLS handshake", "http:", "panic:", "FAIL", "flag provided", "WARNING", "driver", "ERROR", "permission denied", "timeout", "test timed out") if word in line), "unclassified")
        require(False, "unexpected test event at " + phase + (" " + loc[1] if loc else " " + reason))

    def check(allowed, phase):
        before = drops()
        probe(pairs, allowed, phase)
        mid = drops()
        # TCP may have unacknowledged bytes from a previous deny and wait
        # for its retransmit timer. Require UDP drops for both paths, then
        # independent fresh SYN drops for both paths and directions.
        count = 2 * (3 - len(allowed))
        require(all(mid[k] >= before[k] + count for k in mid), phase + ": missing flow drops")
        fresh_tcp(peer, router, remote, allowed, phase)
        after = drops()
        require(all(after[k] >= mid[k] + count for k in after), phase + ": missing SYN drops")
        print(f"{phase} fresh TCP allowed={4*len(allowed)} blocked={2*count}", flush=True)

        if outage:
            with ExitStack() as stack:
                udp = flows(stack, peer, router, remote, (socket.SOCK_DGRAM,))
                probe(udp, allowed, phase + " fresh UDP")
            final = drops()
            require(all(final[k] >= after[k] + count for k in final), phase + ": missing fresh UDP drops")

    try:
        for kind in ("net", "user", "mnt"):
            current = os.readlink("/proc/self/ns/" + kind)
            require(os.readlink(f"/proc/{proc.pid}/ns/{kind}") == current, "driver namespace")
        event("=== RUN   " + name)
        if scheduler:
            scheduler_probes(proc, check, outage, pairs)
        else:
            first, renewed, neighbor = event("active")
            require(time.time()+3 < first < renewed < neighbor < time.time()+121, "invalid cutoffs")
            check({11, 12}, "driver-active")
            event("DRIVER renewed", "renew")
            require(time.time() < first, "renewal too late")
            time.sleep(max(0, first+0.20-time.time()))
            require(first <= time.time() < renewed, "renewed window")
            check({11, 12}, "driver-renewed")
            event("DRIVER replayed", "replay")
            check({11, 12}, "driver-replayed")
            require(time.time() < renewed, "control expired")
            # No Go call, daemon sweep or explicit withdrawal before these probes.
            wait = max(0, renewed+0.25-time.time())
            start = time.monotonic()
            time.sleep(wait)
            require(time.time() >= renewed and time.monotonic()-start >= wait,
                    f"clock changed before expiry (wall delta={time.time()-renewed:.3f}s, "
                    f"monotonic delta={time.monotonic()-start-wait:.3f}s)")
            check({12}, "driver-no-panel")
            event("DRIVER expired", "expire")
            check({12}, "driver-stale")
            event("DRIVER revoked", "revoke")
            check(set(), "driver-revoked")
            require(time.time() < neighbor, "neighbor expired before revoke check")
        event("pass", None if scheduler else "finish")
        event("PASS")
        require(proc.wait(timeout=5) == 0 and proc.stdout.read(1) == b"", "unexpected driver exit")
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5)
        proc.stdin.close()
        proc.stdout.close()
    if scheduler:
        print("PASS TestE4AWGDeviceMTLS scheduler v3 mTLS + nftables veth")
        return
    print("PASS AWG v3 mTLS + nft on veth: renewal, exact receipt, independent expiry, revoke, fresh TCP")


def run(binary, peer_pid, exit_pid, mode):
    require(mode in ("on-time", "delayed", "driver", "scheduler"), "unrecognised installation mode")
    require(os.geteuid() == 0 and os.environ.get("ICESLAB_AWG_FENCE_LAB") == "1", "runner required")
    for kind in ("net", "user", "mnt"):
        parent = os.environ.get("parent_" + kind)
        require(parent and os.readlink("/proc/self/ns/" + kind) != parent, "parent namespace")
    if not hasattr(os, "setns") or not hasattr(os, "CLONE_NEWNET"):
        print("BLOCKED: Python with os.setns required", file=sys.stderr)
        raise SystemExit(77)
    with ExitStack() as stack:
        fds = []
        for pid, names in (("self", {"lo", "awg0", "out0"}), (str(int(peer_pid)), {"lo", "peer0"}),
                           (str(int(exit_pid)), {"lo", "exit0"})):
            proc = Path("/proc", pid, "ns")
            require(os.readlink(proc / "user") == os.readlink("/proc/self/ns/user"), "foreign process")
            fd = stack.enter_context(open(proc / "net", "rb")).fileno()
            fds.append(fd)
            with in_netns(fd):
                check_links(names)
        require(len({os.fstat(fd).st_ino for fd in fds}) == 3, "distinct network namespaces required")
        router, peer, remote = fds
        pairs = flows(stack, peer, router, remote)
        probe(pairs, {11, 12, 13}, "before")
        if mode in ("driver", "scheduler"):
            driver(binary, pairs, peer, router, remote, mode == "scheduler")
            return
        first, neighbor, batch = plan(binary)
        require(time.time() + 3 < first < neighbor < time.time() + 121, "unsafe test window")
        if mode == "delayed":
            # First install in a new namespace AFTER A's cutoff. A's
            # relative timeout still has over 8s to run in this case.
            time.sleep(max(0, first + 0.25 - time.time()))
            require(time.time() >= first, "clock changed during delay")
        installed = time.monotonic()
        require(nft("-f", "-", batch=batch).returncode == 0, "kernel rejected rules")
        if mode == "on-time":
            probe(pairs, {11, 12}, "leased")
            before = drops()
            require(min(before.values()) >= 4 and time.time() < first, "missing initial drops or late control")
            # No background process, renewals or ruleset edits during expiry.
            time.sleep(max(0, first + 0.25 - time.time()))
        else:
            before = {"guard_iif": 0, "guard_oif": 0}
        probe(pairs, {12}, "expired-" + mode)
        if mode == "delayed":
            require(time.monotonic() - installed < 5, "relative timer could mask late admission")
        after = drops()
        require(all(after[k] >= before[k] + 8 for k in after), "insufficient bidirectional kernel drops")
        require(nft("-f", "-", batch=batch).returncode != 0, "replay replaced existing table")
        probe(pairs, {12}, "replayed")
        require(time.time() < neighbor, "neighbor expired during test")
    print("PASS AWG inner IPv4 fence: TCP+UDP local+forward both directions, expired peer, live neighbor")


if __name__ == "__main__":
    run(*sys.argv[1:])
