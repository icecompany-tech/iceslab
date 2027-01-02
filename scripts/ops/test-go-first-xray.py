"""Loopback-only first-install probe. Client credentials come solely from RAW."""
from concurrent.futures import ThreadPoolExecutor
import json
from pathlib import Path
import secrets
import select
import socket
import time
import subprocess
from urllib.parse import parse_qs, urlsplit


LOCAL = '127.0.0.1'


def listening(host, port):
    with socket.socket() as s:
        s.settimeout(1)
        return s.connect_ex((host, port)) == 0


def receive(sock, length):
    data = bytearray()
    while len(data) < length:
        part = sock.recv(length - len(data))
        if not part:
            break
        data.extend(part)
    return bytes(data)


class Live:
    def __init__(self, root, binaries, base, start, alive, until, require, test_agent, parent):
        self.root, self.binaries, self.base = root, binaries, base
        self.test_agent, self.parent = test_agent, parent
        self.start, self.alive, self.until, self.require = start, alive, until, require
        self.server = root / 'server.json'
        self.core = binaries / 'xray'
        self.observer = socket.socket()
        self.observer.bind((LOCAL, 25080))
        self.observer.listen(8)
        self.observer.settimeout(5)
        self.held = {}

    def close(self):
        self.observer.close()
        for pair in self.held.values():
            for sock in pair:
                sock.close()
        self.held.clear()

    def retained(self, port, *, finish=False):
        # A-218 allows an authenticated stream to drain. Check the very same
        # sockets in both directions, independently of fresh authorization.
        pair = self.held[port]
        self.require(pair[0].getpeername() == (LOCAL, port)
                     and pair[1].getsockname() == (LOCAL, 25080), 'held socket replaced')
        self.exchange(port, existing=pair)
        self.require(not select.select([self.observer], [], [], 0)[0], 'unexpected new connection')
        if finish:
            for sock in self.held.pop(port):
                sock.close()

    def explain(self, sql, status):
        if getattr(self, 'reported', False):
            return
        self.reported = True
        logs = b' '.join(p.read_bytes() for p in self.root.glob('*.log')).lower()
        problem = sql("SELECT last_inbound_sync_error::text FROM nodes").lower().encode()
        words = ('not installed', 'refused', 'permission denied', 'not found', 'no such file',
                 'timeout', 'denied', 'failed', 'unavailable', 'invalid', 'profile', 'unsupported',
                 'certificate', 'fingerprint', 'geo', 'error', 'applyinbounds', 'xray', 'hysteria',
                 'listen', 'started', 'port', 'cannot', 'inbound', 'incompatible', 'rejected',
                 'missing', 'unknown', 'version', 'reality', 'route', 'core', 'blocked', 'not ready',
                 'resolver did not answer', 'agent', 'acknowledged', 'partial', 'connection', 'ack')
        for label, data in [('db', problem), ('logs', logs)]:
            print('INFO I1', label, status, *(word for word in words if word.encode() in data))
        print('INFO I1 core configured', self.server.exists(), 'live', listening(LOCAL, 24443))

    def enroll(self, payload):
        host = '192.0.2.10'
        # Use a separate TLS origin certificate compatible with the Chrome
        # ClientHello. The snapshot service uses a private Ed25519 mTLS pair.
        subprocess.run(['/usr/bin/openssl', 'req', '-x509', '-newkey', 'ec',
                        '-pkeyopt', 'ec_paramgen_curve:prime256v1', '-nodes', '-days', '1',
                        '-subj', '/CN=origin.invalid', '-addext', 'subjectAltName=DNS:origin.invalid',
                        '-keyout', 'origin.key', '-out', 'origin.crt'], env=self.base,
                       cwd=self.root, check=True, capture_output=True, timeout=5)
        self.start('origin', [self.binaries / 'mini', 'origin'], self.base)
        self.until(lambda: self.alive() and listening(host, 24444), 'local TLS origin', 5)
        # No inherited service environment, system helpers or node state.
        tools = self.root / 'empty'
        tools.mkdir()
        env = dict(self.base, PATH=str(tools), TMPDIR=str(self.root), NODE_PAYLOAD=payload,
                   NODE_HOST=LOCAL, NODE_PORT='20000', ICESLAB_NODE_DISABLE_HEARTBEAT='1',
                   NODE_GEO_DIR=str(self.root / 'geo'), NODE_TLS_DIR=str(self.root / 'tls'),
                   NODE_INBOUNDS_STORE=str(self.root / 'inbounds.json'),
                   NODE_GRE_STATE_DIR=str(self.root / 'gre'), ICESLAB_NODE_ENV=str(self.root / 'node.env'),
                   AMNEZIAWG_BIN=str(tools / 'awg'), CHAIN_CONFIG=str(self.root / 'chain.json'),
                   SHADOWSOCKS_CONFIG=str(self.root / 'ss.json'), XRAY_BINARY=str(self.core),
                   XRAY_CONFIG=str(self.server), XRAY_API_PORT='25083')
        command = [self.binaries / 'agent']
        if self.test_agent:
            env.update(ICESLAB_FIRST_XRAY='1', I1_PARENT_NET=self.parent)
            command += ['-test.run=^TestFirstInstallXrayAgent$', '-test.v', '-test.timeout=180s']
        self.node = self.start('node', command, env)
        self.until(lambda: self.alive() and listening(LOCAL, 20000), 'mTLS node', 8)

    def client(self, label, raw, port, *, expected_port=24443):
        self.require(expected_port in (24443, 24445) or expected_port in range(24450, 24460),
                     'RAW expected port')
        link = urlsplit(raw.decode().strip())
        params = parse_qs(link.query, strict_parsing=True, keep_blank_values=True)
        self.require(set(params) == {'type', 'security', 'encryption', 'flow', 'sni', 'pbk', 'sid', 'fp'}
                     and all(len(v) == 1 and v[0] for v in params.values()), 'RAW client fields')
        q = {k: v[0] for k, v in params.items()}
        self.require(q['sni'] == 'origin.invalid' and q['encryption'] == 'none'
                     and q['fp'] == 'chrome' and link.hostname == LOCAL and link.port == expected_port,
                     'RAW endpoint')
        user = dict(id=link.username, encryption=q['encryption'], flow=q['flow'])
        tls = dict(serverName=q['sni'], publicKey=q['pbk'], shortId=q['sid'], fingerprint=q['fp'])
        remote = dict(address=link.hostname, port=link.port, users=[user])
        stream = dict(network=q['type'], security=q['security'], realitySettings=tls)
        outgoing = dict(protocol=link.scheme, settings=dict(vnext=[remote]), streamSettings=stream)
        incoming = dict(listen=LOCAL, port=port, protocol='dokodemo-door',
                        settings=dict(address=LOCAL, port=25080, network='tcp'))
        path = self.root / (label + '.json')
        path.write_text(json.dumps(dict(log=dict(loglevel='warning'), inbounds=[incoming], outbounds=[outgoing])))
        self.start(label, [self.core, 'run', '-c', path], self.base)
        # A connect probe would itself start a tunnel. Inspect the listener instead.
        def ready():
            return self.alive() and any(row.split()[1] == f'0100007F:{port:04X}' and row.split()[3] == '0A'
                                        for row in Path('/proc/net/tcp').read_text().splitlines()[1:])
        self.until(ready, 'client ready ' + label, 5)
        return link.username

    def current_ids(self):
        self.alive()
        rows = json.loads(self.server.read_bytes())['inbounds']
        entries = [r for r in rows if r['protocol'] == 'vless']
        self.require(len(entries) == 1 and entries[0]['port'] == 24443, 'live inbound')
        ids = [c['id'] for c in entries[0]['settings']['clients'] or []]
        return ids

    def roster(self, expected):
        self.require(sorted(self.current_ids()) == sorted(expected), 'server roster')
        return self.xray_pid()

    def xray_pid(self):
        children = set()
        for task in Path(f'/proc/{self.node.pid}/task').glob('*/children'):
            try:
                for pid in task.read_text().split():
                    if Path(f'/proc/{pid}/exe').samefile(self.core):
                        children.add(pid)
            except FileNotFoundError:
                continue
        self.require(len(children) == 1, 'server Xray PID')
        return children.pop()

    def exchange(self, port, *, keep=False, existing=None, diagnostics=True):
        client = remote = None
        try:
            if existing:
                client, remote = existing
            else:
                client = socket.create_connection((LOCAL, port), 5)
            marker = secrets.token_bytes(48)
            client.sendall(marker)
            if not existing:
                try:
                    remote, peer = self.observer.accept()
                except TimeoutError:
                    if not diagnostics:
                        raise RuntimeError('observer timeout') from None
                    for label in ('node', 'client-a', 'client-b', 'origin'):
                        data = (self.root / (label + '.log')).read_bytes().lower()
                        keys = ('invalid', 'real cert', 'dialing', 'rejected', 'refused', 'accepted',
                                'failed', 'timeout', 'eof', 'reset', 'closed', 'handshake', 'alert',
                                'denied', 'bad', 'error', 'reality', 'connection ends', 'tcp:127.0.0.1:24443',
                                'tcp:127.0.0.1:25080', 'vless', 'vision', 'unsupported', 'certificate')
                        print('INFO I1', label, *(k for k in keys if k.encode() in data))
                    raise RuntimeError('observer timeout ' + str(port)) from None
                self.require(peer[0] == LOCAL, 'nonlocal observer connection')
                remote.settimeout(5)
            self.require(receive(remote, len(marker)) == marker, 'forward marker')
            reply = secrets.token_bytes(48)
            remote.sendall(reply)
            self.require(receive(client, len(reply)) == reply, 'reverse marker')
            if keep:
                self.require(port not in self.held, 'held socket overwritten')
                self.held[port] = (client, remote)
                client = remote = None
        finally:
            if not existing:
                for sock in (remote, client):
                    if sock:
                        sock.close()

    def pending(self, sql, nid, uid, action):
        # /reconcileUser can change Xray without the additional AWG proof.
        # Observe the installed binary's actual queue state without attributing
        # an ACK to it. Keep the same job through automatic retry.
        if not hasattr(self, 'waiting'):
            self.waiting = {}
        previous = self.waiting.get(uid)

        def saved():
            result = sql(f"""SELECT id,metadata->'output'->>'revision' FROM panel.river_job
                WHERE kind='membership_node' AND args->>'userId'='{uid}' AND args->>'nodeId'='{nid}'
                AND state='scheduled' AND metadata->'output'->>'state'='agent-unsupported'
                AND metadata->'output'->>'action' IS NULL
                AND (metadata->'output'->>'revision')::bigint>0""")
            if not result:
                return False
            job, revision = map(int, result.split('|'))
            if previous:
                self.require(job == previous[0], 'replaced pending job')
                if revision <= previous[1]:
                    return False
            self.waiting[uid] = (job, revision)
            return True
        self.until(lambda: self.alive() and saved(), 'pending ' + action, 12 if previous else 20)
        print('PASS I1 production agent', action, 'scheduled agent-unsupported without ACK')

    def rotation(self, issue, call, sql, token, disabled, raw_path, original, control, kept):
        """Compare link changes and key changes on independent users."""
        def page(path, status):
            key = path.split('/')[2]
            url = '/v1/subscriptions/' + key
            expected = {'active': 200, 'revoked': 403, 'disabled': 403, 'missing': 404}[status]

            def updated():
                code, body = call(3100, url)
                if code != expected:
                    return False
                view = json.loads(body)
                if status == 'missing':
                    return view.get('error') == 'NOT_FOUND' and key.encode() not in body
                if view['user']['status'] != status:
                    return False
                if status != 'active':
                    self.require(not view.get('protocols') and not view.get('carriedFormats'),
                                 'inactive page advertises connections')
                if status == 'revoked':
                    self.require('subUrl' not in view and key.encode() not in body, 'revoked URL exposed')
                else:
                    self.require(view.get('subUrl') == 'https://panel.invalid/qa/' + key, 'page URL')
                return True

            self.until(updated, 'page ' + status, 6)
            self.require(call(3100, url, method='HEAD') == (expected, b''), 'subscription HEAD')
            code, data = call(3100, path)
            self.require(code == expected, 'RAW ' + status)
            if expected == 403:
                self.require(json.loads(data)['reason'].lower() == status, 'RAW reason')
            if expected == 404:
                self.require(json.loads(data)['error'] == 'NOT_FOUND', 'stale token')
            return data

        def revision(uid):
            return int(sql(f"""SELECT coalesce(max((metadata->'output'->>'revision')::bigint),0)
                    FROM panel.river_job WHERE kind='membership_node' AND args->>'userId'='{uid}'
                    AND state='completed' AND metadata->'output'->>'state'='acknowledged'
                    AND metadata->'output'->>'action'='add'"""))

        def control_live():
            self.require(call(3100, control) == (200, kept), 'control subscription')
            self.retained(25082)
            self.exchange(25082)

        page(raw_path, 'disabled')
        previous = revision(disabled)
        self.require(previous > 0, 'disabled baseline')
        self.require(call(3181, f'/api/users/{disabled}', {'status': 'active'}, 'PUT', token)[0] == 200,
                     'restore')
        self.require(page(raw_path, 'active') == original, 'restored link changed')
        self.until(lambda: revision(disabled) > previous, 'restore ACK')
        self.exchange(25081)
        control_live()
        roster = [urlsplit(x.decode().strip()).username for x in (original, kept)]
        self.require(self.roster(roster) == self.pid, 'restore roster or PID')
        print('PASS I1 U3 disabled and re-enabled with original link and key')

        revoked_path = None
        for index, op in enumerate(('revoke', 'rotate-subscription', 'reissue-credentials')):
            uid, path, raw, credential = issue('probe-' + str(index))
            self.require(page(path, 'active') == raw, 'active file')
            port = 25084 + index
            old = self.client('old-' + str(index), raw, port)
            roster.append(old)
            self.require(self.roster(roster) == self.pid, 'baseline roster')
            self.exchange(port, keep=True)
            before = revision(uid)
            self.require(before > 0, 'no prior add')
            started = time.monotonic()
            endpoint = f'/api/users/{uid}'
            if op == 'revoke':
                code, body = call(3181, endpoint + '/' + op, method='POST', token=token)
            else:
                call(3181, endpoint + '/' + op, method='POST', token=token, lose_reply=True)
                code, body = call(3181, endpoint, token=token)
            self.require(code == 200, op + ' HTTP ' + str(code))
            updated = json.loads(body)
            self.require(updated['id'] == str(uid), 'cross-account update')
            def acknowledged():
                self.until(lambda: revision(uid) > before, 'new credential ACK')
                return time.monotonic() - started

            with ThreadPoolExecutor(max_workers=1) as executor:
                progress = executor.submit(acknowledged) if op == 'reissue-credentials' else None
                if op == 'revoke':
                    revoked_path = path
                    page(path, 'revoked')
                else:
                    page(path, 'missing')
                    replacement = updated['subscriptionToken']
                    self.require(replacement and replacement != path.split('/')[2], 'missing replacement')
                    fresh = page('/qa/' + replacement + '/raw', 'active')
                snapshot = time.monotonic() - started
            self.retained(port, finish=True)
            print('PASS I1 U3', op, 'existing stream still bidirectional')
            current = sql(f"SELECT xray_uuid FROM users WHERE id='{uid}'")
            if op == 'reissue-credentials':
                observed = progress.result()
                new = self.client('new-key', fresh, 25087)
                self.require(new == current and current != str(credential), 'credential did not rotate')
                roster.remove(old)
                roster.append(new)
                self.refused(port)
                self.exchange(25087, keep=True)
                print(f'PASS I1 U3 reissue, snapshot {snapshot:.3f}s, ACK observed {observed:.3f}s')
            else:
                self.require(current == str(credential), 'link operation changed key')
                if op == 'rotate-subscription':
                    self.require(fresh == raw, 'rotation changed VLESS')
                self.exchange(port)
                print(f'PASS I1 U3 {op}, snapshot {snapshot:.3f}s, original key still works')
            self.require(self.roster(roster) == self.pid, 'unexpected rotation roster or restart')
            control_live()
            if op == 'revoke':
                # Restoring the account must not clear its independent URL revocation.
                def removal_ack():
                    return int(sql(f"""SELECT coalesce(max((metadata->'output'->>'revision')::bigint),0)
                        FROM panel.river_job WHERE kind='membership_node' AND args->>'userId'='{uid}'
                        AND state='completed' AND metadata->'output'->>'state'='acknowledged'
                        AND metadata->'output'->>'action'='remove'"""))

                self.require(call(3181, endpoint, {'status': 'disabled'}, 'PUT', token)[0] == 200,
                             'disable revoked account')
                self.until(lambda: removal_ack() > before, 'revoked account removal')
                removed = removal_ack()
                roster.remove(old)
                self.require(self.roster(roster) == self.pid, 'revoked account removal roster')
                self.refused(port)
                control_live()
                self.require(call(3181, endpoint, {'status': 'active'}, 'PUT', token)[0] == 200,
                             'enable revoked account')
                self.until(lambda: revision(uid) > removed, 'revoked account restoration')
                roster.append(old)
                self.require(self.roster(roster) == self.pid, 'revoked account restore roster')
                page(path, 'revoked')
                self.exchange(port)
                control_live()
                print('PASS I1 U3 re-enabled revoked account, link still 403, saved profile live')
                continue

            # A deliberate second operator command after a successful read.
            # These POSTs rotate again. The first replacement must not coexist
            # with the second one after the snapshot and node ACK.
            before_repeat = revision(uid)
            code, body = call(3181, endpoint + '/' + op, method='POST', token=token)
            self.require(code == 200, 'explicit repeat')
            repeated = json.loads(body)
            latest = repeated['subscriptionToken']
            self.require(repeated['id'] == str(uid) and latest
                         and latest not in (replacement, path.split('/')[2]), 'repeat token')
            page('/qa/' + replacement + '/raw', 'missing')
            page(path, 'missing')
            final = page('/qa/' + latest + '/raw', 'active')
            code, body = call(3181, endpoint, token=token)
            self.require(code == 200 and json.loads(body)['subscriptionToken'] == latest,
                         'repeat user readback')
            if op == 'reissue-credentials':
                self.until(lambda: revision(uid) > before_repeat, 'repeat credential ACK')
                last = self.client('repeat-key', final, 25088)
                self.require(last not in (new, old)
                             and last == sql(f"SELECT xray_uuid FROM users WHERE id='{uid}'"),
                             'repeat credential')
                roster.remove(new)
                roster.append(last)
                self.retained(25087, finish=True)
                self.refused(port)
                self.refused(25087)
                self.exchange(25088)
            else:
                self.require(final == raw, 'repeat link changed VLESS')
                self.exchange(port)
            self.require(self.roster(roster) == self.pid, 'repeat roster or restart')
            control_live()
            print('PASS I1 U3', op, 'reply discarded, GET recovered, explicit repeat, one current link')
        page(revoked_path, 'revoked')
        self.require(not select.select([self.observer], [], [], 1)[0], 'late connection after reissue')

    def refused(self, port=25081):
        with socket.create_connection((LOCAL, port), 5) as denied:
            denied.settimeout(2)
            denied.sendall(secrets.token_bytes(48))
            try:
                self.require(denied.recv(1) == b'', 'revoked reply')
            except (ConnectionResetError, TimeoutError):
                pass
        self.require(not select.select([self.observer], [], [], 0.4)[0], 'revoked connection')

    def before(self, first, second):
        a = self.client('client-a', first, 25081)
        self.b = self.client('client-b', second, 25082)
        self.pid = self.roster([a, self.b])
        self.exchange(25081, keep=True)
        self.exchange(25082, keep=True)
        self.require(self.roster([a, self.b]) == self.pid, 'restart before disable')
        role = 'test mTLS server' if self.test_agent else 'production agent'
        print('PASS I1 Xray 26.3.27', role, 'two RAW clients, bidirectional TCP before disable')

    def pending_reissue(self, issue, sql, nid, call, token):
        # Another active account is already waiting for proof. Replace its
        # keys before the original backoff ends. No full ACK is expected.
        uid, path, raw, previous = issue('pending-keys')
        old = self.client('before-reset', raw, 25084)
        self.require(old == str(previous) and self.roster([old, self.b]) == self.pid,
                     'pending credentials baseline')
        self.exchange(25084, keep=True)
        self.require(self.snapshot(sql, nid, uid), 'credential retry already due')
        started = time.monotonic()
        code, data = call(3181, f'/api/users/{uid}/reissue-credentials', method='POST', token=token)
        self.require(code == 200, 'pending credential command')
        new_path = '/qa/' + json.loads(data)['subscriptionToken'] + '/raw'
        self.require(new_path != path, 'pending URL unchanged')
        self.pending(sql, nid, uid, 'replace')
        elapsed = time.monotonic() - started
        self.until(lambda: call(3100, path)[0] == 404, 'pending old URL')
        status, fresh = call(3100, new_path)
        self.require(status == 200, 'pending current URL')
        current = self.client('after-reset', fresh, 25085)
        self.require(current != old and self.roster([current, self.b]) == self.pid,
                     'pending credentials roster')
        self.retained(25084, finish=True)
        self.refused(25084)
        self.exchange(25085)
        self.retained(25082)
        self.exchange(25082)
        self.require(self.roster([current, self.b]) == self.pid, 'restart during replacement')
        print(f'PASS I1 U3 production agent pending reissue {elapsed:.3f}s, old key denied, new and B live')

    def snapshot(self, sql, nid, uid):
        return sql(f"""SELECT id,metadata->'output'->>'revision',scheduled_at
                     FROM panel.river_job WHERE kind='membership_node' AND args->>'userId'='{uid}'
                     AND args->>'nodeId'='{nid}' AND state='scheduled'
                     AND metadata->'output'->>'state'='agent-unsupported'
                     AND scheduled_at > clock_timestamp() + interval '25 seconds'""")

    def after(self):
        self.require(self.roster([self.b]) == self.pid, 'restart after disable')
        self.retained(25081, finish=True)
        print('PASS I1 U3 disabled A existing stream still bidirectional')
        for _ in range(2):
            # A local connect failure is not revocation. Require the existing
            # client to accept a fresh stream, but never reach the observer.
            self.refused()
            self.retained(25082)
            self.exchange(25082)
            self.require(self.roster([self.b]) == self.pid, 'restart during control')
        self.require(not select.select([self.observer], [], [], 1)[0], 'late observer connection')
        phase = 'after ACK' if self.test_agent else 'after pending withdrawal'
        print('PASS I1 Xray A denied twice', phase, 'B held and fresh twice, unchanged server PID')
