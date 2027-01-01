"""Isolated LAN and tunnel-side veth. The approval fixture is synthetic."""
import contextlib
import ctypes
import http.client
import json
import select
import os
import secrets
import socket
import struct
import subprocess
import time
import xml.etree.ElementTree as ET

IP = "/usr/sbin/ip"
NFT = "/usr/sbin/nft"
ROUTER = "192.168.10.1"
CLIENT = "192.168.10.2"
NEIGHBOR = "192.168.10.3"
PEER = "10.66.66.2"
REMOTE = "10.66.66.1"


def check(value, stage):
    if not value:
        raise RuntimeError(stage)


def call(*args, data=None):
    r = subprocess.run(args, input=data, capture_output=True, timeout=5)
    if r.returncode != 0:
        # Never print a plan or an identifier from the generated ruleset.
        if args[0] == NFT:
            for line in r.stderr.splitlines():
                if b": Error:" in line:
                    print(line.split(b": Error:")[0][:28].decode("ascii"))
        raise RuntimeError("lab command failed: "+args[0].split("/")[-1])
    return r.stdout


def ip(*args):
    return call(IP, *args)


def nft(batch):
    call(NFT, "-f", "-", data=batch.encode("ascii"))


@contextlib.contextmanager
def network(pid):
    libc = ctypes.CDLL(None)
    with open("/proc/self/ns/net", "rb") as here, open(f"/proc/{pid}/ns/net", "rb") as there:
        check(libc.setns(there.fileno(), 0x40000000) == 0, "enter network")
        try:
            yield
        finally:
            check(libc.setns(here.fileno(), 0x40000000) == 0, "restore network")


def isolation(expected):
    check({name for _, name in socket.if_nameindex()} == expected, "unexpected interfaces")
    check(not ip("-4", "route", "show", "default") and not ip("-6", "route", "show", "default"),
          "external route")


def stop(p):
    if p.poll() is None:
        p.terminate()
    try:
        p.wait(timeout=2)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait(timeout=2)
        raise RuntimeError("child did not stop")


def link(stack, router, name, local, remote, used):
    child = subprocess.Popen(["unshare", "-n", "sleep", "75"])
    stack.callback(stop, child)
    path = f"/proc/{child.pid}/ns/net"
    deadline = time.monotonic()+3
    while os.readlink(path) in used:
        check(time.monotonic() < deadline and child.poll() is None, "missing child")
        time.sleep(.01)
    used.add(os.readlink(path))
    ip("link", "add", router, "type", "veth", "peer", "name", name)
    ip("link", "set", name, "netns", str(child.pid))
    ip("addr", "add", local+"/24", "dev", router)
    ip("link", "set", router, "up")
    with network(child.pid):
        ip("link", "set", "lo", "up")
        ip("link", "set", name, "up")
        ip("addr", "add", remote+"/24", "dev", name)
        if remote == CLIENT:
            ip("addr", "add", NEIGHBOR+"/24", "dev", name)
            ip("route", "add", REMOTE+"/32", "via", local)
        else:
            ip("route", "add", ROUTER+"/32", "via", local)
        isolation({"lo", name})
    return child.pid


def udp(pid, source, request, port=5351, timeout=.4):
    with network(pid), socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.settimeout(timeout)
        sock.bind((source, 0))
        sock.sendto(request, (ROUTER, port))
        try:
            data, addr = sock.recvfrom(4096)
        except TimeoutError:
            return None
        check(addr == (ROUTER, port), "incorrect UDP source")
        return data


def mapping(pid, opcode, port, inside, allow):
    request = struct.pack("!BBHHHI", 0, opcode, 0, inside, port, 60)
    response = udp(pid, CLIENT, request, timeout=2)
    check(response and len(response) == 16, f"missing NAT-PMP response length={len(response or b'')}")
    v, op, code, _, dest, external, lifetime = struct.unpack("!BBHIHHI", response)
    check((v, op, dest) == (0, 128+opcode, inside), "wrong mapping reply")
    if allow:
        check(code == 0 and external == port and lifetime > 0, "mapping refused")
    else:
        check(code != 0, "unapproved mapping")


def description(pid, source):
    with network(pid):
        conn = http.client.HTTPConnection(ROUTER, 5000, timeout=.35, source_address=(source, 0))
        try:
            conn.request("GET", "/rootDesc.xml")
            res = conn.getresponse()
            check(res.status == 200, "UPnP description")
            root = ET.fromstring(res.read(65536))
            for service in root.findall(".//{*}service"):
                kind = service.findtext("{*}serviceType")
                if kind and ":WANIPConnection:" in kind:
                    return kind, service.findtext("{*}controlURL")
            raise RuntimeError("missing IP service")
        except TimeoutError:
            return False
        finally:
            conn.close()


def soap(pid, control, external, inside, host=CLIENT, allowed=True):
    service, url = control
    check(url.startswith("/") and not url.startswith("//"), "unsafe control URL")
    body = (f'<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/" '
            f's:encodingStyle="http://schemas.xmlsoap.org/soap/encoding/"><s:Body>'
            f'<u:AddPortMapping xmlns:u="{service}"><NewRemoteHost></NewRemoteHost>'
            f'<NewExternalPort>{external}</NewExternalPort><NewProtocol>TCP</NewProtocol>'
            f'<NewInternalPort>{inside}</NewInternalPort><NewInternalClient>{host}</NewInternalClient>'
            '<NewEnabled>1</NewEnabled><NewPortMappingDescription>local</NewPortMappingDescription>'
            '<NewLeaseDuration>60</NewLeaseDuration></u:AddPortMapping></s:Body></s:Envelope>')
    with network(pid):
        conn = http.client.HTTPConnection(ROUTER, 5000, timeout=1, source_address=(CLIENT, 0))
        try:
            conn.request("POST", url, body=body, headers={"Content-Type": "text/xml",
                         "SOAPAction": f'"{service}#AddPortMapping"'})
            res = conn.getresponse()
            msg = res.read(65536)
            if allowed:
                check(res.status == 200 and b"AddPortMappingResponse" in msg, "UPnP mapping refused")
            else:
                check(res.status == 500 and b"UPnPError" in msg, "UPnP invalid request accepted")
        finally:
            conn.close()


def drops(chain):
    rows = json.loads(call(NFT, "-j", "list", "chain", "inet", "ice_router", chain))["nftables"]
    counters = [expr["counter"]["packets"] for item in rows for expr in item.get("rule", {}).get("expr", [])
                if "counter" in expr and any("drop" in e for e in item["rule"]["expr"])]
    check(len(counters) == 1, "missing guard")
    return counters[0]


def untrusted(pid, src):
    start = drops("trusted")
    check(not description(pid, src), "HTTP control exposed")
    check(udp(pid, src, b"\0\0", timeout=.16) is None, "NAT-PMP exposed")
    check(udp(pid, src, b'M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\n'
              b'MAN: "ssdp:discover"\r\nMX: 1\r\nST: upnp:rootdevice\r\n\r\n',
              port=1900, timeout=.16) is None, "SSDP exposed")
    check(drops("trusted") >= start+3, "missing input drops")


def endpoint(stack, pid, addr, kind):
    with network(pid):
        sock = stack.enter_context(socket.socket(socket.AF_INET, kind))
        sock.settimeout(.65)
        sock.bind(addr)
        return sock


def older_mappings(stack, lan, wan):
    # Keep two real conntrack entries through the rule change. One uses a
    # different external address, the other a different in-range port.
    ip("addr", "add", "10.66.66.3/32", "dev", "awg0")
    nft("""create table ip previous
add chain ip previous keep { type filter hook forward priority -60; policy accept; }
add rule ip previous keep ct status dnat counter
add chain ip previous old { type nat hook prerouting priority dstnat; policy accept; }
add rule ip previous old ip daddr 10.66.66.3 udp dport 24011 dnat to 192.168.10.2:24011
add rule ip previous old ip daddr 10.66.66.2 udp dport 24012 dnat to 192.168.10.2:24011
""")
    sock = endpoint(stack, lan, (CLIENT, 24011), socket.SOCK_DGRAM)
    old = []
    for target in [("10.66.66.3", 24011), (PEER, 24012)]:
        observer = endpoint(stack, wan, (REMOTE, 0), socket.SOCK_DGRAM)
        observer.connect(target)
        old.append((observer, sock, sock, target))
        exchange(old[-1])
    # Retain the base hook for conntrack but remove both creation rules.
    nft("flush chain ip previous old\n")
    for flow in old:
        exchange(flow)
    return old


def tracked_dnat():
    rows = json.loads(call(NFT, "-j", "list", "chain", "ip", "previous", "keep"))["nftables"]
    count, = [e["counter"]["packets"] for row in rows for e in row.get("rule", {}).get("expr", [])
              if "counter" in e]
    return count


def stale_denied(old):
    for observer, sock, _, _ in old:
        for src, dst in ((observer, sock), (sock, observer)):
            before, start = tracked_dnat(), drops("forward")
            if src is observer:
                src.sendall(secrets.token_bytes(24))
            else:
                src.sendto(secrets.token_bytes(24), observer.getsockname())
            ready, _, failed = select.select([dst], [], [dst], .11)
            check(not ready and not failed and drops("forward") == start+1 and
                  tracked_dnat() == before+1, "stale conntrack")
    print("T15 stale address and shifted port: both directions denied", flush=True)


def connect(stack, lan, wan, kind, port, shared):
    target = (PEER, port)
    listener = (shared if port == 24011 and kind == socket.SOCK_DGRAM else
                endpoint(stack, lan, (CLIENT, port), kind))
    if kind == socket.SOCK_STREAM:
        listener.listen(3)
    observer = endpoint(stack, wan, (REMOTE, 0), kind)
    observer.connect(target)
    if kind == socket.SOCK_STREAM:
        conn, origin = listener.accept()
        conn = stack.enter_context(conn)
        conn.settimeout(.65)
        check(origin == observer.getsockname(), "TCP request tuple")
    else:
        conn = listener
    return observer, conn, listener, target


def exchange(flow):
    observer, conn, _, target = flow
    request, reply = secrets.token_bytes(24), secrets.token_bytes(24)
    observer.sendall(request)
    if conn.type == socket.SOCK_STREAM:
        check(conn.recv(24, socket.MSG_WAITALL) == request, "TCP request")
        conn.sendall(reply)
        check(observer.recv(24, socket.MSG_WAITALL) == reply and observer.getpeername() == target,
              "TCP reply")
    else:
        check(conn.recvfrom(64) == (request, observer.getsockname()), "UDP request tuple")
        conn.sendto(reply, observer.getsockname())
        check(observer.recvfrom(64) == (reply, target), "UDP reply tuple")


def denied(stack, flows, wan):
    start = drops("forward")
    watch = set()
    for observer, conn, listener, target in flows:
        watch.update((observer, conn, listener))
        observer.sendall(secrets.token_bytes(24))
        fresh = endpoint(stack, wan, (REMOTE, 0), conn.type)
        if conn.type == socket.SOCK_STREAM:
            conn.sendall(secrets.token_bytes(24))
            try:
                fresh.settimeout(.22)
                fresh.connect(target)
            except TimeoutError:
                pass
            else:
                raise RuntimeError("new TCP connected")
        else:
            conn.sendto(secrets.token_bytes(24), observer.getsockname())
            fresh.sendto(secrets.token_bytes(24), target)
            watch.add(fresh)
    ready, _, failed = select.select(list(watch), [], list(watch), 1.1)
    check(not ready and not failed, "late data, reset or accepted connection")
    check(drops("forward") >= start+3*len(flows), "forward drops")


def exercise(stack, lan, wan, daemon, revoke, old, until):
    control = description(lan, CLIENT)
    check(udp(lan, CLIENT, b"\0\0")[8:] == socket.inet_aton("1.1.1.1"), "external IPv4")
    untrusted(lan, NEIGHBOR)
    untrusted(wan, REMOTE)
    mapping(lan, 1, 24013, 24013, False)
    soap(lan, control, 24011, 24012, allowed=False)
    soap(lan, control, 24012, 24012, NEIGHBOR, False)
    for port in (24011, 24012):
        mapping(lan, 1, port, port, True)
        soap(lan, control, port, port)
    stale_denied(old)
    flows = [connect(stack, lan, wan, k, p, old[0][1]) for p in (24011, 24012)
             for k in (socket.SOCK_STREAM, socket.SOCK_DGRAM)]
    for flow in flows:
        exchange(flow)
    print("T15 trusted UPnP TCP + NAT-PMP UDP: four exact round trips, neighbor and WAN denied", flush=True)
    mode = os.environ["mode"]
    check(5 < until-time.time() <= 20, "unexpected lifetime")
    if mode == "withdraw":
        nft(revoke)
    else:
        check(mode == "expiry", "unknown mode")
        # WSL may correct the wall clock. Renew neither the mapping nor
        # the permit. Observe traffic until just before the earlier limit
        # and require both clocks past the deadline before negative probes.
        end = time.monotonic()+until-time.time()
        def left():
            return min(until-time.time(), end-time.monotonic())
        while left() > 1.25:
            time.sleep(max(0, min(1, left()-1.2)))
            for flow in flows:
                exchange(flow)
        check(0 < left() < 2, "missed live edge")
        while time.monotonic() < end+.25 or time.time() < until+.25:
            check(time.monotonic() < end+5, "clock adjustment exceeds budget")
            time.sleep(.04)
        check(abs((time.time()-until)-(time.monotonic()-end)) < 5, "clock skew")
    untrusted(lan, CLIENT)
    denied(stack, flows, wan)
    check(daemon.poll() is None, "daemon not live through withdrawal")
    if mode == "withdraw":
        check(time.time() < until, "expired before withdrawal proof")
    print(f"T15 {mode}: management, held and fresh TCP/UDP denied", flush=True)


def run(stack):
    used = {os.readlink("/proc/self/ns/net"), os.environ["parent_net"]}
    check(len(used) == 2 and os.geteuid() == 0 and os.getpid() == 1 and
          all(os.readlink("/proc/self/ns/"+k) != os.environ["parent_"+k] for k in ("user", "mnt")),
          "requires isolated router")
    isolation({"lo"})
    check(not call(NFT, "list", "tables").strip(), "nonempty firewall")
    lan = link(stack, "lan0", "client0", ROUTER, CLIENT, used)
    wan = link(stack, "awg0", "observer0", PEER, REMOTE, used)
    isolation({"lo", "awg0", "lan0"})
    with open("/proc/sys/net/ipv4/ip_forward", "w") as f:
        f.write("1\n")
    old = older_mappings(stack, lan, wan)
    root = os.environ["root"]
    os.environ["ICESLAB_E4_ROUTER_PLAN"] = "1"
    test = "TestMiniUPnPDRouter"
    lines = call(root+"/router.test", "-test.v", "-test.count=1", "-test.run=^"+test+"$").splitlines()
    check(len(lines) == 4 and lines[0] == b"=== RUN   TestMiniUPnPDRouter" and
          lines[1].startswith(b"PLAN ") and lines[2].startswith(b"--- PASS: TestMiniUPnPDRouter (") and
          lines[3] == b"PASS", "expected one SDK plan")
    config, rules, revoke, until = json.loads(lines[1][5:])
    nft(rules)
    with open("router.conf", "x", encoding="ascii") as f:
        f.write(config)
    log = stack.enter_context(open("log", "x+b"))
    daemon = subprocess.Popen([root+"/miniupnpd", "-d", "-f", "/run/router.conf", "-P", "/run/test.pid"],
                              stdout=log, stderr=subprocess.STDOUT)
    stack.callback(stop, daemon)
    end = time.monotonic()+2
    while not os.path.isfile("/run/test.pid"):
        check(daemon.poll() is None and time.monotonic() < end, "daemon startup")
        time.sleep(.01)
    exercise(stack, lan, wan, daemon, revoke, old, until)


if __name__ == "__main__":
    with contextlib.ExitStack() as resources:
        run(resources)
