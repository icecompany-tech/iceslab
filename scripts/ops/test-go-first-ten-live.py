"""Verify VLESS access scoped to exactly ten REALITY inbounds."""
import json
import secrets
import select
import socket
import uuid
from urllib.parse import urlsplit


LOCAL = '127.0.0.1'
BASE = 24443
TEN = range(24450, 24460)
PORTS = {BASE, *TEN}
BASE_A = 25081
BASE_B = 25082


def ten_live(live, first, second, require):
    def profile(line):
        try:
            text = line.decode('ascii')
            link = urlsplit(text)
            identity = uuid.UUID(link.username or '')
            port = link.port
        except ValueError:
            raise RuntimeError('ten-inbound RAW invalid') from None
        require(identity.int != 0 and port in PORTS and link.netloc == f'{identity}@{LOCAL}:{port}'
                and text.startswith(f'vless://{identity}@') and not link.path
                and not any(char.isspace() for char in text), 'ten-inbound RAW endpoint or credential')
        return port, str(identity)

    def base_identity(raw):
        require(isinstance(raw, bytes) and len(raw.splitlines()) == 1, 'ten-inbound base RAW shape')
        port, identity = profile(raw.splitlines()[0])
        require(port == BASE, 'ten-inbound base RAW endpoint')
        return identity

    def start_client(label, raw, client_port, inbound_port, identity):
        try:
            actual = live.client(label, raw, client_port, expected_port=inbound_port)
        except (OSError, ValueError):
            raise RuntimeError('ten-inbound client setup failed') from None
        require(actual == identity, 'ten-inbound client credential mismatch')

    a, b = base_identity(first), base_identity(second)
    require(a != b, 'ten-inbound fixture requires distinct credentials')

    def read_inbounds(base_ids, ten_ids):
        try:
            document = json.loads(live.server.read_bytes())
            entries = [entry for entry in document['inbounds'] if entry['protocol'] == 'vless']
            require(len(entries) == len(PORTS) and {entry['port'] for entry in entries} == PORTS,
                    'ten-inbound VLESS scope mismatch')
            static = {}
            for entry in entries:
                port = entry['port']
                require(entry['streamSettings']['security'] == 'reality', 'ten-inbound REALITY mismatch')
                settings = dict(entry['settings'])
                clients = settings.pop('clients')
                require(clients is None or isinstance(clients, list), 'ten-inbound VLESS clients shape')
                ids = [client['id'] for client in clients or []]
                require(sorted(ids) == sorted(base_ids if port == BASE else ten_ids),
                        'ten-inbound VLESS roster mismatch')
                static[port] = dict(entry, settings=settings)
            return static
        except (KeyError, OSError, TypeError, ValueError):
            raise RuntimeError('ten-inbound server config invalid') from None

    def check_pid():
        require(live.alive() and live.xray_pid() == pid, 'ten-inbound server restarted or client exited')

    def check_inbounds(base_ids, ten_ids):
        check_pid()
        require(read_inbounds(base_ids, ten_ids) == initial_inbounds, 'ten-inbound configuration changed')
        check_pid()

    def exchange(port, *, keep=False):
        try:
            live.exchange(port, keep=keep, diagnostics=False)
        except OSError:
            raise RuntimeError('ten-inbound bidirectional exchange failed') from None

    def control(*, finish=False):
        exchange(BASE_B)
        try:
            live.retained(BASE_B, finish=finish)
        except OSError:
            raise RuntimeError('ten-inbound held control stream lost') from None

    def no_arrival(timeout):
        require(not select.select([live.observer], [], [], timeout)[0],
                'ten-inbound denied connection reached observer')

    def refused(port):
        check_pid()
        no_arrival(0)
        try:
            with socket.create_connection((LOCAL, port), timeout=5) as client:
                client.settimeout(3)
                try:
                    client.sendall(secrets.token_bytes(48))
                    require(client.recv(1) == b'', 'ten-inbound denied client received data')
                except ConnectionResetError:
                    pass
        except OSError:
            raise RuntimeError('ten-inbound denial lacked EOF or reset on a connected client') from None
        no_arrival(0.4)
        check_pid()

    require(live.alive(), 'ten-inbound fixture exited')
    pid = live.xray_pid()
    initial_inbounds = read_inbounds([a, b], [])
    start_client('client-a', first, BASE_A, BASE, a)
    start_client('client-b', second, BASE_B, BASE, b)
    exchange(BASE_A)
    exchange(BASE_B, keep=True)
    control()
    check_inbounds([a, b], [])

    phase_index = 0

    def phase(raw_ten):
        nonlocal phase_index
        require((phase_index == 0 and raw_ten is not None) or (phase_index == 1 and raw_ten is None),
                'ten-inbound phase out of order')
        if raw_ten is not None:
            require(isinstance(raw_ten, bytes) and len(raw_ten.splitlines()) == len(TEN),
                    'ten-inbound owner RAW count')
            issued = {}
            for line in raw_ten.splitlines():
                port, identity = profile(line)
                require(port in TEN and port not in issued and identity == a, 'ten-inbound owner RAW scope')
                issued[port] = line
            require(set(issued) == set(TEN), 'ten-inbound owner RAW coverage')
            check_inbounds([b], [a])
            control()
            refused(BASE_A)
            for index, port in enumerate(TEN):
                owner_port, foreign_port = 25200 + index, 25210 + index
                raw = issued[port]
                # Retain the issued transport and REALITY parameters exactly.
                foreign = raw.replace(f'vless://{a}@'.encode(), f'vless://{b}@'.encode(), 1)
                require(profile(foreign) == (port, b), 'ten-inbound foreign credential replacement failed')
                start_client(f'ten-a-{index}', raw, owner_port, port, a)
                start_client(f'ten-b-{index}', foreign, foreign_port, port, b)
                exchange(owner_port)
                refused(foreign_port)
            control()
            check_inbounds([b], [a])
        else:
            check_inbounds([b], [])
            refused(BASE_A)
            for index in range(len(TEN)):
                refused(25200 + index)
            control(finish=True)
            no_arrival(1)
            check_inbounds([b], [])
        phase_index += 1

    return phase
