"""Observe scoped add-on VLESS access in the isolated first-install fixture."""
import json
import secrets
import select
import socket
import uuid
from urllib.parse import urlsplit


LOCAL = '127.0.0.1'
BASE = 24443
ADDON = 24445


def addon_live(live, first, second, require):
    def credential(raw, port):
        require(isinstance(raw, bytes) and len(raw.splitlines()) == 1, 'add-on RAW shape')
        try:
            text = raw.decode('ascii').strip()
            link = urlsplit(text)
            identity = uuid.UUID(link.username or '')
        except ValueError:
            raise RuntimeError('add-on RAW invalid') from None
        require(text.startswith('vless://') and identity.int != 0
                and link.netloc == f'{identity}@{LOCAL}:{port}', 'add-on RAW endpoint or credential')
        return str(identity)

    def start_client(label, raw, client_port, inbound_port, identity):
        try:
            actual = live.client(label, raw, client_port, expected_port=inbound_port)
        except (OSError, ValueError):
            raise RuntimeError('add-on client setup failed') from None
        require(actual == identity, 'add-on client credential changed')

    a, b = credential(first, BASE), credential(second, BASE)
    require(a != b, 'add-on fixture requires distinct credentials')

    def read_inbounds(addon_ids):
        try:
            document = json.loads(live.server.read_bytes())
            rows = [row for row in document['inbounds'] if row['protocol'] == 'vless']
            require(len(rows) == 2 and {row['port'] for row in rows} == {BASE, ADDON},
                    'add-on VLESS inbounds mismatch')
            by_port = {row['port']: row for row in rows}
            for port, expected in ((BASE, [a, b]), (ADDON, addon_ids)):
                clients = by_port[port]['settings']['clients']
                require(clients is None or isinstance(clients, list), 'add-on VLESS clients shape')
                ids = [client['id'] for client in clients or []]
                require(sorted(ids) == sorted(expected), 'add-on VLESS roster mismatch')
        except (KeyError, OSError, TypeError, ValueError):
            raise RuntimeError('add-on server config invalid') from None
        extra = by_port[ADDON]
        extra_settings = {key: value for key, value in extra['settings'].items() if key != 'clients'}
        return by_port[BASE], dict(extra, settings=extra_settings)

    require(live.alive(), 'add-on fixture exited')
    initial_inbounds = read_inbounds([])
    pid = live.xray_pid()

    def check_inbounds(addon_ids):
        require(live.alive() and live.xray_pid() == pid, 'add-on server restarted')
        require(read_inbounds(addon_ids) == initial_inbounds, 'add-on inbound configuration changed')

    def exchange(port, *, keep=False):
        try:
            live.exchange(port, keep=keep, diagnostics=False)
        except OSError:
            raise RuntimeError('add-on bidirectional exchange failed') from None

    def base_live(*, finish=False):
        for port in (25081, 25082):
            exchange(port)
            try:
                live.retained(port, finish=finish)
            except OSError:
                raise RuntimeError('add-on base stream lost') from None

    def no_arrival(timeout):
        require(not select.select([live.observer], [], [], timeout)[0],
                'add-on denied connection reached observer')

    def refused(port):
        require(live.alive(), 'add-on denial client unavailable')
        no_arrival(0)
        try:
            with socket.create_connection((LOCAL, port), timeout=5) as client:
                client.settimeout(3)
                try:
                    client.sendall(secrets.token_bytes(48))
                    require(client.recv(1) == b'', 'add-on denied client received data')
                except ConnectionResetError:
                    pass
        except OSError:
            raise RuntimeError('add-on denial lacked EOF or reset on a connected client') from None
        no_arrival(0.4)
        require(live.alive(), 'add-on denial client exited')

    for label, raw, client_port, identity in (
        ('client-a', first, 25081, a), ('client-b', second, 25082, b),
    ):
        start_client(label, raw, client_port, BASE, identity)
        exchange(client_port, keep=True)
    base_live()
    check_inbounds([])

    phase_index = 0

    def phase(extra):
        nonlocal phase_index
        require((phase_index == 0 and extra is not None) or (phase_index == 1 and extra is None),
                'add-on phase out of order')
        if extra is not None:
            require(credential(extra, ADDON) == a, 'add-on did not issue the existing owner credential')
            check_inbounds([a])
            # Keep the issued host, port, REALITY and transport options byte-for-byte.
            foreign = extra.replace(f'vless://{a}@'.encode(), f'vless://{b}@'.encode(), 1)
            require(credential(foreign, ADDON) == b, 'add-on foreign credential replacement failed')
            start_client('addon-a', extra, 25084, ADDON, a)
            start_client('addon-b', foreign, 25085, ADDON, b)
            exchange(25084)
            refused(25085)
            exchange(25084)
            base_live()
            check_inbounds([a])
        else:
            check_inbounds([])
            refused(25084)
            refused(25085)
            base_live(finish=True)
            no_arrival(1)
            check_inbounds([])
        phase_index += 1

    return phase
