"""Imported lifetime and quota accounting on the isolated first-install Xray pair."""

from datetime import datetime, timedelta, timezone
import http.client
import json
import os
import re
import secrets
import socket
import stat
import subprocess
import time
from urllib.parse import parse_qs, urlsplit
import uuid


LIMIT = 1 << 30
REMAINDER = 65536
IMPORTED_USED = LIMIT - REMAINDER
IMPORTED_LIFETIME = IMPORTED_USED + (2 << 30)
RESET = '2026-01-01T12:00:00.123Z'
IMPORT_TEST = 'TestFirstInstallMigrationUsage'
LOOPBACK = '127.0.0.1'


def exercise_usage(live, sql, nid, call, token, group_id, receipt, until, require):
    require(live is not None and live.test_agent and token, 'usage requires the live Xray fixture')
    parent = os.environ.get('initial_net', '')
    port = os.environ.get('PGPORT', '')
    require(os.geteuid() != 0 and parent and parent == live.parent
            and os.readlink('/proc/self/ns/net') != parent
            and [name for _, name in socket.if_nameindex()] == ['lo']
            and os.environ.get('PGHOST') == LOOPBACK
            and re.fullmatch(r'[0-9]{1,5}', port) and 0 < int(port) <= 65535,
            'usage requires the isolated PostgreSQL fixture')
    require(sql("SELECT current_database()='iceslab_i1_test'"
                " AND inet_server_addr()='127.0.0.1'::inet") == 't', 'usage database identity')

    binary = live.binaries / 'usage.test'
    folder = binary.parent.stat()
    file = binary.lstat()
    require(binary.is_absolute() and folder.st_uid == os.geteuid()
            and stat.S_IMODE(folder.st_mode) == 0o700
            and stat.S_ISREG(file.st_mode) and file.st_uid == os.geteuid()
            and file.st_mode & 0o100 and not file.st_mode & 0o022,
            'expected private migration usage test binary')
    node, group = uuid.UUID(str(nid)), str(uuid.UUID(str(group_id)))
    expiry = datetime.now(timezone.utc).replace(microsecond=0) + timedelta(days=30)
    expiry_text = expiry.isoformat(timespec='seconds').replace('+00:00', 'Z')
    source = 't27-usage-' + uuid.uuid4().hex
    deadline = time.monotonic() + 165

    def wait(test, step, seconds):
        remaining = min(seconds, deadline - time.monotonic())
        require(remaining > 0, step + ' deadline')
        until(lambda: live.alive() and test(), step, remaining)

    def decode(body, step):
        try:
            data = json.loads(body)
        except (TypeError, ValueError):
            raise RuntimeError(step + ' invalid JSON') from None
        require(isinstance(data, dict), step + ' invalid JSON shape')
        return data

    def request(path, method='GET', payload=None):
        return call(3181, '/api/' + path, payload, method, token)

    def create(path, payload):
        status, body = request(path, 'POST', payload)
        require(status in (200, 201), 'usage create HTTP ' + str(status))
        return decode(body, 'usage create')

    def update(uid, payload):
        status, _ = request(f'users/{uid}', 'PUT', payload)
        require(status == 200, 'usage account update HTTP ' + str(status))

    def account(uid, state, squad, gib):
        status, body = request(f'users/{uid}')
        require(status == 200, 'usage account read HTTP ' + str(status))
        row = decode(body, 'usage account')
        try:
            expires = datetime.fromisoformat(row['expireAt'].replace('Z', '+00:00'))
        except (AttributeError, KeyError, TypeError, ValueError):
            raise RuntimeError('usage account expiry') from None
        require(row.get('id') == str(uid) and row.get('status') == state and expires == expiry
                and row.get('groupIds') == [squad] and row.get('enabledProtocols') == ['xray']
                and row.get('trafficLimitBytes') == gib * LIMIT
                and row.get('trafficLimitStrategy') == 'no_reset', 'usage account settings')
        return row

    def path_for(row):
        sub = row.get('subscriptionToken')
        require(isinstance(sub, str) and re.fullmatch(r'[A-Za-z0-9_-]{8,64}', sub),
                'usage subscription token')
        return '/qa/' + sub + '/raw'

    def profile(path, uid):
        key = uuid.UUID(sql(f"SELECT xray_uuid FROM users WHERE id='{uid}'"))
        status, raw = call(3100, path)
        require(status == 200 and len(raw.splitlines()) == 1, 'usage RAW HTTP ' + str(status))
        try:
            uri = urlsplit(raw.decode().strip())
            options = parse_qs(uri.query)
            valid = (key != uid and uri.scheme == 'vless' and uri.hostname == LOOPBACK
                     and uri.port == 24443 and not uri.password and uuid.UUID(uri.username) == key
                     and options.get('type') == ['raw'] and options.get('security') == ['reality']
                     and options.get('flow') == ['xtls-rprx-vision'])
        except (AttributeError, TypeError, ValueError):
            raise RuntimeError('invalid usage RAW profile') from None
        require(valid, 'usage RAW identity or endpoint')
        return raw, key

    def watermark():
        return int(sql('SELECT coalesce(max(id),0) FROM panel.river_job'))

    def fresh_receipt(uid, action, after_id, after_revision=0):
        rev = None

        def observed():
            nonlocal rev
            rev = sql(f"""SELECT (metadata->'output'->>'revision')::bigint
                FROM panel.river_job
                WHERE kind='membership_node' AND id>{after_id} AND state='completed'
                  AND args->>'userId'='{uid}' AND args->>'nodeId'='{node}'
                  AND metadata->'output'->>'state'='acknowledged'
                  AND metadata->'output'->>'action'='{action}'
                  AND (metadata->'output'->>'revision')::bigint>{after_revision}
                ORDER BY id DESC LIMIT 1""")
            return bool(rev)

        receipt(uid, action)
        wait(observed, 'fresh usage ' + action + ' ACK', 55)
        return int(rev)

    def import_usage():
        env = {key: os.environ[key] for key in ('PGUSER', 'PGPASSWORD') if key in os.environ}
        env.update(I1_PG_PORT=port, I1_PARENT_NET=parent, ICESLAB_I1_USAGE='1',
                   I1_USAGE_USER=str(a), I1_USAGE_SOURCE=source)
        try:
            result = subprocess.run([str(binary), '-test.run=^' + IMPORT_TEST + '$',
                                     '-test.v', '-test.count=1'], env=env, cwd=live.root,
                                    stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                    stderr=subprocess.STDOUT, timeout=12)
            output, completed = result.stdout, result.returncode == 0
        except subprocess.TimeoutExpired as error:
            output, completed = error.stdout or b'', False
        except OSError:
            output, completed = b'', False

        lines = output.splitlines()
        run_line = ('=== RUN   ' + IMPORT_TEST).encode()
        pass_prefix = ('--- PASS: ' + IMPORT_TEST + ' (').encode()
        if (completed and len(lines) == 3 and lines[0] == run_line
                and lines[1].startswith(pass_prefix) and lines[2] == b'PASS'):
            return
        location = re.search(rb'\bfirst_install_usage_linux_test\.go:[0-9]+\b', output)
        safe_location = ' ' + location[0].decode('ascii') if location else ''
        runs = lines.count(run_line)
        passes = sum(line.startswith(pass_prefix) for line in lines)
        raise RuntimeError(f'usage helper RUN={runs} PASS={passes}{safe_location}')

    def totals():
        result = sql(f"""SELECT json_build_object(
                'used', t.used_traffic_bytes, 'lifetime', t.lifetime_traffic_bytes,
                'reset', to_char(t.last_traffic_reset_at AT TIME ZONE 'UTC',
                                 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
                'xmin', t.xmin::text,
                'history', COALESCE((SELECT sum(h.bytes_in+h.bytes_out)
                    FROM node_user_usage_history h WHERE h.user_id=u.id AND h.node_id='{node}'),0),
                'foreignHistory', EXISTS (SELECT FROM node_user_usage_history h
                    WHERE h.user_id=u.id AND h.node_id<>'{node}'))
            FROM users u JOIN user_traffic t ON t.user_id=u.id
            WHERE u.id='{a}' AND u.source_id='{source}'""")
        return decode(result, 'usage totals')

    def check_totals(row):
        history = row['history']
        require(row['reset'] == RESET and not row['foreignHistory']
                and row['used'] - IMPORTED_USED == history
                and row['lifetime'] - IMPORTED_LIFETIME == history,
                'usage history must equal growth of both imported counters')
        return history

    def check_imported():
        row = totals()
        state = account(a, 'disabled', empty, 1)
        require(check_totals(row) == 0 and state.get('trafficUsedBytes') == IMPORTED_USED
                and state.get('lifetimeTrafficBytes') == IMPORTED_LIFETIME
                and state.get('lastTrafficResetAt') == RESET
                and isinstance(row['xmin'], str) and row['xmin'].isdigit(), 'imported usage fields')
        return row

    staging = create('squads', dict(name=source + '-empty', profileIds=[], hostIds=[]))
    empty = str(uuid.UUID(staging['id']))
    require(empty != group and staging.get('profileIds') == [] and staging.get('hostIds') == [],
            'usage staging squad must have no bindings')
    spec = dict(expireAt=expiry_text, trafficLimitStrategy='no_reset', enabledProtocols=['xray'])
    a = uuid.UUID(create('users', dict(spec, username=source, sourceId=source,
                                     groupIds=[empty], trafficLimitGb=1))['id'])
    update(a, {'status': 'disabled'})
    path_a = path_for(account(a, 'disabled', empty, 1))
    require(sql(f"""SELECT NOT EXISTS(SELECT FROM panel.river_job
        WHERE kind='membership_node' AND args->>'userId'='{a}' AND args->>'nodeId'='{node}'
          AND metadata->'output'->>'action'='add')""") == 't', 'usage A admitted before import')

    import_usage()
    first = check_imported()
    import_usage()
    require(check_imported() == first, 'usage import replay rewrote counters or reset')

    before_grant = watermark()
    b = uuid.UUID(create('users', dict(spec, username=source + '-b',
                                     groupIds=[group], trafficLimitGb=5))['id'])
    path_b = path_for(account(b, 'active', group, 5))
    update(a, {'status': 'active', 'groupIds': [group]})
    require(path_for(account(a, 'active', group, 1)) == path_a, 'usage activation changed token')
    revision = fresh_receipt(a, 'add', before_grant)
    fresh_receipt(b, 'add', before_grant)
    expected_userinfo = f'upload=0; download={IMPORTED_USED}; total={LIMIT}; expire={int(expiry.timestamp())}'
    proven_raw = None

    def has_imported_userinfo():
        nonlocal proven_raw
        connection = http.client.HTTPConnection(LOOPBACK, 3100, timeout=4)
        try:
            connection.request('GET', path_a)
            response = connection.getresponse()
            if (response.status != 200
                    or response.headers.get_all('Subscription-Userinfo', []) != [expected_userinfo]):
                return False
            body = response.read(65537)
            require(0 < len(body) <= 65536, 'usage RAW response size')
            proven_raw = body
            return True
        finally:
            connection.close()

    wait(has_imported_userinfo, 'usage RAW imported quota and expiry', 15)
    raw, key_a = profile(path_a, a)
    require(raw == proven_raw, 'usage RAW changed after imported quota proof')
    kept, key_b = profile(path_b, b)
    require(a != b and key_a != key_b and path_a != path_b, 'usage identities overlap')
    before_stream = int(sql('SELECT (extract(epoch FROM clock_timestamp())*1000000)::bigint'))
    live.before(raw, kept)

    def has_baseline():
        rows = sql(f"""SELECT cum_in+cum_out > 0 AND protocol='xray' AND engine='xray'
                AND (extract(epoch FROM updated_at)*1000000)::bigint > {before_stream}
            FROM node_user_traffic_snapshot WHERE user_id='{a}' AND node_id='{node}'""").splitlines()
        require(len(rows) <= 1, 'usage A has multiple adapter baselines')
        return rows == ['t']

    wait(has_baseline, 'usage A cumulative baseline', 47)
    active_a = account(a, 'active', group, 1)
    before = check_totals(totals())
    api_used = active_a.get('trafficUsedBytes')
    api_lifetime = active_a.get('lifetimeTrafficBytes')
    require(0 <= before < REMAINDER and isinstance(api_used, (int, float))
            and IMPORTED_USED <= api_used < LIMIT and api_used <= IMPORTED_USED + before
            and api_lifetime == IMPORTED_LIFETIME + (api_used - IMPORTED_USED)
            and active_a.get('lastTrafficResetAt') == RESET,
            'usage A must retain its imported accounting before the large exchange')
    live.retained(25082)
    before_remove = watermark()

    client, observer = live.held[25081]
    require(client.getpeername() == (LOOPBACK, 25081) and observer.getsockname() == (LOOPBACK, 25080),
            'usage A held stream identity')
    payload, nonce = secrets.token_bytes(2 * REMAINDER), secrets.token_bytes(32)

    def exchange_one_way(sender, receiver, data):
        sender.sendall(data)
        end = time.monotonic() + 5
        received = bytearray()
        old_timeout = receiver.gettimeout()
        try:
            while len(received) < len(data):
                remaining = end - time.monotonic()
                require(remaining > 0, 'usage held exchange deadline')
                receiver.settimeout(remaining)
                block = receiver.recv(len(data) - len(received))
                require(bool(block), 'usage held exchange ended early')
                received.extend(block)
        finally:
            receiver.settimeout(old_timeout)
        require(received == data, 'usage held exchange content mismatch')

    exchange_one_way(client, observer, payload)
    exchange_one_way(observer, client, nonce)
    live.retained(25082)

    wait(lambda: check_totals(totals()) - before >= len(payload) + len(nonce),
         'usage A real traffic charge', 47)
    wait(lambda: sql(f"SELECT status='limited' FROM users WHERE id='{a}'") == 't',
         'usage scheduler limit transition', 53)

    def denied():
        status, data = call(3100, path_a)
        return status == 403 and decode(data, 'limited RAW').get('reason') == 'LIMITED'

    wait(denied, 'usage limited RAW', 12)
    fresh_receipt(a, 'remove', before_remove, revision)
    def final_accounting_matches():
        state = account(a, 'limited', group, 1)
        metered = totals()
        require(check_totals(metered) - before >= len(payload) + len(nonce)
                and metered['used'] >= LIMIT and state.get('lastTrafficResetAt') == RESET
                and path_for(state) == path_a, 'usage A final accounting and subscription')
        return (state.get('trafficUsedBytes') == metered['used']
                and state.get('lifetimeTrafficBytes') == metered['lifetime'])

    wait(final_accounting_matches, 'usage API used and lifetime must match SQL', 10)
    account(b, 'active', group, 5)
    require(profile(path_b, b) == (kept, key_b), 'usage changed control profile')
    live.after()
    print('PASS I1 T27 imported usage replay, real Xray quota and withdrawal, B live')
