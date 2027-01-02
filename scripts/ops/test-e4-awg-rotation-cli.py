#!/usr/bin/python3 -I
"""Private, synthetic U3 fixtures only. No shell or host AWG operations."""
import os
from pathlib import Path
import socket
import sys
import time


def run(op, target, *args):
    root = Path(os.environ["ICESLAB_ROTATION_LAB"])
    conf = Path(os.environ["ICESLAB_ROTATION_CONF"])
    if op == "strip" and not args and Path(target) in (conf / "awg0.conf", conf / "awg3.conf"):
        sys.stdout.buffer.write(Path(target).read_bytes())
        return
    if target not in ("awg0", "awg3"):
        raise ValueError()
    if op == "up" and not args:
        data = (conf / (target + ".conf")).read_bytes()
    elif op == "syncconf" and args == ("/proc/self/fd/0",):
        data = sys.stdin.buffer.read(16385)
    elif op == "set" and len(args) == 3 and args[0] == "peer" and args[2] == "remove":
        data = args[1].encode("ascii")
        op = "remove"
    elif op == "show" and args in ((), ("public-key",), ("listen-port",), ("allowed-ips",)):
        data = b""
        op = args[0] if args else "healthy"
    else:
        raise ValueError()
    with socket.socket(socket.AF_UNIX) as conn:
        conn.settimeout(2)
        limit = time.monotonic() + 6
        while True:
            try:
                conn.connect(str(root / (target + ".sock")))
                break
            except FileNotFoundError:
                if op != "up" or time.monotonic() >= limit:
                    raise
                time.sleep(.03)
        conn.sendall(op.encode("ascii") + b"\n" + data)
        conn.shutdown(socket.SHUT_WR)
        with conn.makefile("rb") as reader:
            response = reader.read(8192)
        if not response.startswith(b"OK\n"):
            raise ValueError()
        sys.stdout.buffer.write(response[3:])


if __name__ == "__main__":
    try:
        run(*sys.argv[1:])
    except Exception:
        sys.exit(1)
