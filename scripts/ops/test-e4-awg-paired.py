"""Local observer for the explicit paired VLESS + AWG namespace test."""
import os
import re
import select
import socket
import time

XRAY = "8255dd939c34cf966cc91517b6324dd3c8d0bcf49ffac8beca049a38c46845ed"


def start(t, stack, work, test, sink_fd):
    folder = work / "paired"
    t.private(folder, 0o700, True)
    t.require(not any(folder.iterdir()))
    t.binary(work / "xray", XRAY)
    if os.environ.get("ICESLAB_E4_AWG_AB") != "1":
        t.ip("addr", "add", "10.77.0.11/32", "dev", "lo")
    with t.net(sink_fd):
        listener = stack.enter_context(socket.socket(socket.AF_INET, socket.SOCK_STREAM))
        listener.setsockopt(socket.SOL_SOCKET, socket.SO_BINDTODEVICE, b"sink0\0")
        listener.bind(("198.51.100.2", 28082))
        listener.listen(8)
        listener.settimeout(5)
    name = "TestLivePairedSourceBridge"
    env = dict(os.environ, ICESLAB_E4_BRIDGE_DIR=str(folder), XRAY_BIN=str(work / "xray"),
               ICESLAB_DIRECT_PRODUCT_PARENT_NET_NS=os.environ["parent_net"],
               ICESLAB_DIRECT_PRODUCT_PARENT_USER_NS=os.environ["parent_user"])
    agent = t.start(stack, [str(test), "-test.v", "-test.run", f"^{name}$",
                            "-test.count=1", "-test.timeout=150s"], env, True)

    def probe(phase, overlap, second=None):
        source = None if phase == "withdrawn" else "10.77.0.11"
        t.require((overlap is not None) == (phase in ("triple", "moved", "reduced", "active", "refused", "joint")))
        t.require((second is not None) == (os.environ.get("ICESLAB_E4_AWG_AB") == "1"))
        challenge = os.urandom(16).hex()
        request = folder / ("probe-" + phase)
        checked = folder / (request.name + ".checked")
        t.require(not request.exists() and not checked.exists())
        pending = folder / (request.name + ".pending")
        with pending.open("xb") as f:
            f.write(challenge.encode("ascii"))
        pending.rename(request)
        expected = [("ordinary", "198.51.100.1"), ("subscriber", "198.51.100.1")]
        if source:
            expected.insert(0, ("personal", source))
        for label, address in expected:
            conn, peer = listener.accept()
            with conn:
                conn.settimeout(2)
                t.require(peer[0] == address)
                data = b""
                while b"\r\n\r\n" not in data:
                    chunk = conn.recv(2048)
                    t.require(chunk and len(data) + len(chunk) <= 8192)
                    data += chunk
                token = (label + "-" + challenge).encode("ascii")
                t.require(data.startswith(b"GET /" + token + b" HTTP/1.1\r\n"))
                if label == "personal" and overlap is not None:
                    overlap(peer[0])
                if label == "subscriber" and second is not None:
                    second(peer[0])
                conn.sendall(b"HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: " +
                             str(len(token)).encode("ascii") + b"\r\n\r\n" + token)
        until = time.monotonic() + 4
        while not checked.exists():
            t.require(time.monotonic() < until)
            time.sleep(.01)
        t.private(checked)
        if not source:
            output = agent.communicate(timeout=8)[0].decode("ascii").splitlines()
            if agent.returncode:
                for line in output:
                    match = re.match(r"^\s*([a-z0-9_]{1,80}_test\.go:[0-9]{1,6}):", line)
                    if match:
                        print(match[1], flush=True)
            t.require(agent.returncode == 0 and len(output) == 3 and output[0] == "=== RUN   " + name)
            t.require(re.fullmatch(r"--- PASS: " + name + r" \([0-9.]+s\)", output[1]) and output[2] == "PASS")
            t.private(folder / "done")
        # In the last phase reap the agent and Xray children before testing
        # silence. A queued late connection must still fail the proof.
        readable, _, errors = select.select([listener], [], [listener], .5 if not source else .1)
        t.require(not readable and not errors)
        extra = " control-overlap=1" if second is not None else ""
        print(f"paired-{phase} VLESS={int(bool(source))} ordinary=1 subscriber=1 foreign=0 concurrent={int(overlap is not None)}{extra}", flush=True)

    return probe
