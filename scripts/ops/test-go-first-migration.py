"""Synthetic subscriber import, replay and delta in the first-install Xray lab."""

from datetime import datetime, timedelta, timezone
import http.client
import json
import socket
from urllib.parse import parse_qs, urlsplit
import uuid


def exercise_migration(live, sql, nid, call, token, group_id, receipt, until, require):
    require(live is not None and token, 'migration requires the live Xray runner')
    node = uuid.UUID(str(nid))
    group = str(uuid.UUID(str(group_id)))
    tag = 't27-' + uuid.uuid4().hex
    source_a, source_b = tag + '-source-a', tag + '-source-b'
    name_a, name_b, replay_name = tag + '-a', tag + '-b', tag + '-replay'
    original_expiry = datetime.now(timezone.utc).replace(microsecond=0) + timedelta(days=30)
    new_expiry = original_expiry + timedelta(days=7)

    def utc(instant):
        return instant.isoformat(timespec='seconds').replace('+00:00', 'Z')

    def decode(data, step):
        try:
            return json.loads(data)
        except (TypeError, ValueError):
            raise RuntimeError(step + ' invalid JSON') from None

    put_attempts = []

    def request(path, method='GET', payload=None):
        if method == 'PUT':
            put_attempts.append(path)
        return call(3181, path, payload, method, token)

    def spec(name, source, gib):
        return dict(username=name, sourceId=source, groupIds=[group], enabledProtocols=['xray'],
                    expireAt=utc(original_expiry), trafficLimitGb=gib, trafficLimitStrategy='no_reset')

    def confirm_account(source, name, gib, expiry, status, expected_id=None):
        # The source key exists in storage, while the operator API returns the
        # internal ID and public account fields. The query is read-only.
        row = decode(sql(f"""SELECT json_build_object(
                'id', u.id, 'name', u.username, 'status', u.status,
                'expire', extract(epoch FROM u.expire_at)::bigint,
                'limit', u.traffic_limit_bytes, 'strategy', u.traffic_limit_strategy,
                'xray', u.xray_uuid, 'groups',
                (SELECT json_agg(gm.group_id ORDER BY gm.group_id)
                 FROM group_members gm WHERE gm.user_id=u.id))
            FROM users u WHERE u.source_id='{source}'"""), 'source lookup')
        uid = uuid.UUID(row['id'])
        credential = uuid.UUID(row['xray'])
        limit = gib * (1 << 30)
        require((expected_id is None or uid == expected_id) and credential != uid
                and row['name'] == name and row['status'] == status
                and row['expire'] == int(expiry.timestamp()) and row['limit'] == limit
                and row['strategy'] == 'no_reset' and row['groups'] == [group],
                'migration database account')
        code, body = request(f'/api/users/{uid}')
        require(code == 200, 'migration account GET HTTP ' + str(code))
        state = decode(body, 'account GET')
        try:
            served_expiry = datetime.fromisoformat(state['expireAt'].replace('Z', '+00:00'))
        except (AttributeError, KeyError, TypeError, ValueError):
            raise RuntimeError('migration API expiry') from None
        require(state.get('id') == str(uid) and state.get('username') == name
                and state.get('status') == status and served_expiry == expiry
                and state.get('trafficLimitBytes') == limit
                and state.get('trafficLimitStrategy') == 'no_reset'
                and state.get('groupIds') == [group]
                and state.get('enabledProtocols') == ['xray'], 'migration API account')
        sub = state.get('subscriptionToken')
        require(isinstance(sub, str) and sub.isascii() and 8 <= len(sub) <= 64
                and all(c.isalnum() or c in '-_' for c in sub), 'migration subscription token')
        return uid, '/qa/' + sub + '/raw', credential

    def raw_profile(path, credential):
        code, body = call(3100, path)
        require(code == 200 and len(body.splitlines()) == 1, 'migration RAW HTTP ' + str(code))
        try:
            link = urlsplit(body.decode().strip())
            params = parse_qs(link.query)
            valid = (link.scheme == 'vless' and link.hostname == '127.0.0.1'
                     and link.port == 24443 and not link.password
                     and uuid.UUID(link.username) == credential
                     and params.get('type') == ['raw'] and params.get('security') == ['reality']
                     and params.get('flow') == ['xtls-rprx-vision'])
        except (AttributeError, TypeError, ValueError):
            raise RuntimeError('invalid migration RAW profile') from None
        require(valid, 'migration RAW profile or credential mismatch')
        return body

    def watermark():
        return int(sql('SELECT COALESCE(max(id),0) FROM panel.river_job'))

    def membership_jobs(uid):
        return decode(sql(f"""SELECT coalesce(json_agg(json_build_array(
            j.id::text, j.xmin::text,
            encode(sha256(convert_to(to_jsonb(j)::text, 'UTF8')), 'hex'))
            ORDER BY j.id)::text, '[]')
            FROM panel.river_job j
            WHERE j.kind='membership_node' AND j.args->>'userId'='{uid}'
            AND j.args->>'nodeId'='{node}'"""), 'membership job snapshot')

    def fresh_receipt(uid, action, after_id, after_revision=0):
        receipt(uid, action)
        confirmed = []

        def observed():
            value = sql(f"""SELECT (metadata->'output'->>'revision')::bigint
                FROM panel.river_job WHERE kind='membership_node'
                AND args->>'userId'='{uid}' AND args->>'nodeId'='{node}'
                AND id>{after_id} AND state='completed'
                AND metadata->'output'->>'state'='acknowledged'
                AND metadata->'output'->>'action'='{action}'
                AND (metadata->'output'->>'revision')::bigint>{after_revision}
                ORDER BY id DESC LIMIT 1""")
            if not value:
                return False
            confirmed.append(int(value))
            return True

        until(observed, 'fresh migration ' + action + ' ACK', 10)
        return confirmed[0]

    initial_jobs = watermark()
    a_spec = spec(name_a, source_a, 3)
    # The shared client's loss hook is restricted to the credential-action
    # routes. Drop this loopback POST response before reading its status/body.
    conn = http.client.HTTPConnection('127.0.0.1', 3181, timeout=5)
    try:
        conn.request('POST', '/api/users', json.dumps(a_spec),
                     {'Content-Type': 'application/json', 'Authorization': 'Bearer ' + token})
        require(conn.sock is not None and conn.sock.recv(1, socket.MSG_PEEK) == b'H',
                'missing response to migration import')
    finally:
        conn.close()

    a, path_a, key_a = confirm_account(source_a, name_a, 3, original_expiry, 'active')
    code, body = request('/api/users', 'POST', spec(name_b, source_b, 5))
    require(code in (200, 201), 'migration control create HTTP ' + str(code))
    b_id = uuid.UUID(decode(body, 'control create')['id'])
    b, path_b, key_b = confirm_account(source_b, name_b, 5, original_expiry, 'active', b_id)
    require(a != b and key_a != key_b and path_a != path_b, 'migration identities overlap')

    a_revision = fresh_receipt(a, 'add', initial_jobs)
    fresh_receipt(b, 'add', initial_jobs)
    raw, kept = raw_profile(path_a, key_a), raw_profile(path_b, key_b)
    live.before(raw, kept)

    # Change the username so the first uniqueness check cannot mask source-ID
    # idempotence. Try a different expiry and quota to detect an implicit upsert.
    repeat = dict(a_spec, username=replay_name, expireAt=utc(new_expiry), trafficLimitGb=4)
    code, body = request('/api/users', 'POST', repeat)
    require(code == 409, 'migration source replay HTTP ' + str(code))
    conflict = decode(body, 'source replay')
    require(conflict.get('error') == 'SOURCE_ID_TAKEN' and conflict.get('field') == 'sourceId',
            'migration replay was not a source-ID conflict')
    require(sql(f"""SELECT count(*) FROM users
        WHERE source_id='{source_a}' OR username IN ('{name_a}', '{replay_name}')""") == '1',
            'migration replay duplicated A')
    require(confirm_account(source_a, name_a, 3, original_expiry, 'active', a) == (a, path_a, key_a),
            'migration replay changed A')

    for step in ('delta', 'delta repeat'):
        code, _ = request(f'/api/users/{a}', 'PUT', {'expireAt': utc(new_expiry)})
        require(code == 200, 'migration ' + step + ' HTTP ' + str(code))
        require(confirm_account(source_a, name_a, 3, new_expiry, 'active', a) == (a, path_a, key_a)
                and confirm_account(source_b, name_b, 5, original_expiry, 'active', b) == (b, path_b, key_b),
                'migration ' + step + ' changed identity, limit or control expiry')
        require(raw_profile(path_a, key_a) == raw and raw_profile(path_b, key_b) == kept,
                'migration ' + step + ' changed a live profile')
        require(live.roster([str(key_a), str(key_b)]) == live.pid, 'migration ' + step + ' changed Xray')
        for port in (25081, 25082):
            live.retained(port)
            live.exchange(port)

    before_disable = watermark()
    code, _ = request(f'/api/users/{a}', 'PUT', {'status': 'disabled'})
    require(code == 200, 'migration disable HTTP ' + str(code))

    def denied():
        status, data = call(3100, path_a)
        return status == 403 and decode(data, 'disabled RAW').get('reason') == 'DISABLED'

    until(denied, 'migration disabled RAW')
    remove_revision = fresh_receipt(a, 'remove', before_disable, a_revision)
    require(confirm_account(source_a, name_a, 3, new_expiry, 'disabled', a) == (a, path_a, key_a)
            and confirm_account(source_b, name_b, 5, original_expiry, 'active', b) == (b, path_b, key_b)
            and raw_profile(path_b, key_b) == kept, 'migration withdrawal changed identity or control')
    live.after()

    # A failed recovery is a validation refusal, not an implicit retry. Keep
    # the payload status-valid while making the quota field contract-invalid.
    rejected_jobs = membership_jobs(a)
    rejected_puts = len(put_attempts)
    code, body = request(f'/api/users/{a}', 'PUT', {'status': 'active', 'trafficLimitGb': 0})
    require(code == 400, 'migration restore rejection HTTP ' + str(code))
    refusal = decode(body, 'migration restore rejection')
    issues = refusal.get('issues')
    require(refusal.get('error') == 'VALIDATION_ERROR' and isinstance(issues, list)
            and any(isinstance(issue, dict) and issue.get('code') == 'too_small'
                    and issue.get('path') == ['trafficLimitGb'] for issue in issues),
            'migration restore rejection reason')
    require(len(put_attempts) == rejected_puts + 1 and membership_jobs(a) == rejected_jobs,
            'migration restore rejection created a PUT retry or membership job')
    require(confirm_account(source_a, name_a, 3, new_expiry, 'disabled', a) == (a, path_a, key_a)
            and confirm_account(source_b, name_b, 5, original_expiry, 'active', b) == (b, path_b, key_b)
            and raw_profile(path_b, key_b) == kept and denied(),
            'migration rejected restore changed paid state or B')
    live.refused()
    live.retained(25082)
    live.exchange(25082)
    require(live.roster([str(key_b)]) == live.pid, 'migration rejected restore changed B roster')

    # Recovery is allowed only as a separate explicit PUT after rereading the
    # refused state. Its add ACK must be newer than the withdrawal ACK.
    restore_jobs = membership_jobs(a)
    require(restore_jobs == rejected_jobs,
            'migration rejected restore snapshot changed before explicit PUT')
    restore_puts = len(put_attempts)
    restore_watermark = watermark()
    code, _ = request(f'/api/users/{a}', 'PUT', {'status': 'active'})
    require(code == 200 and len(put_attempts) == restore_puts + 1,
            'migration explicit restore HTTP or PUT count')
    require(confirm_account(source_a, name_a, 3, new_expiry, 'active', a) == (a, path_a, key_a),
            'migration explicit restore changed paid identity')
    restore_revision = fresh_receipt(a, 'add', restore_watermark, remove_revision)
    restore_snapshot = membership_jobs(a)
    require(restore_revision > remove_revision
            and len(restore_snapshot) == len(restore_jobs) + 1
            and restore_snapshot[:-1] == restore_jobs
            and int(restore_snapshot[-1][0]) > int(restore_jobs[-1][0]),
            'migration explicit restore ACK or River snapshot')
    stale_disabled = [0]

    def restored_raw():
        status_a, body_a = call(3100, path_a)
        if status_a == 200:
            require(body_a == raw, 'migration restore RAW A changed during convergence')
            return True
        require(status_a == 403, 'migration restore RAW A unexpected HTTP phase')
        try:
            reason = decode(body_a, 'migration restore RAW A convergence').get('reason')
        except (AttributeError, TypeError, ValueError):
            raise RuntimeError('migration restore RAW A convergence phase') from None
        require(reason == 'DISABLED', 'migration restore RAW A unexpected refusal phase')
        status_b, body_b = call(3100, path_b)
        require(status_b == 200 and body_b == kept,
                'migration restore RAW B failed during A convergence phase')
        live.retained(25082)
        live.exchange(25082)
        stale_disabled[0] += 1
        return False

    until(restored_raw, 'migration restore RAW convergence after add ACK', 10)
    require(raw_profile(path_a, key_a) == raw and raw_profile(path_b, key_b) == kept,
            'migration explicit restore changed RAW profiles')
    require(live.roster([str(key_a), str(key_b)]) == live.pid,
            'migration explicit restore changed Xray roster or PID')
    live.exchange(25081)
    live.retained(25082)
    live.exchange(25082)
    require(confirm_account(source_a, name_a, 3, new_expiry, 'active', a) == (a, path_a, key_a)
            and confirm_account(source_b, name_b, 5, original_expiry, 'active', b) == (b, path_b, key_b),
            'migration explicit restore changed paid expiry or control B')
    print('PASS I1 T27 source replay refused, expiry delta idempotent, A withdrawal ACK, rejected restore, explicit recovery ACK and B live; stale_disabled=' + str(stale_disabled[0]))
