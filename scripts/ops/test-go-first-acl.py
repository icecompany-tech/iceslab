"""Exercise a squad grant and an individual denial on an isolated first install."""

import json
import secrets
import select
import socket
import uuid


def exercise_acl(live, issue, sql, nid, call, token, group_id, profile_id, until, require, operator):
    node = uuid.UUID(str(nid))
    group = str(uuid.UUID(group_id))
    profile = uuid.UUID(profile_id)
    binding = str(uuid.UUID(sql(f"""SELECT id FROM profile_node_bindings
        WHERE node_id='{node}' AND profile_id='{profile}' AND enabled AND port=24443""")))
    product, grant, denial = (str(uuid.uuid4()) for _ in range(3))
    root = '/api/product-access'
    catalog = dict(bindingIds=[binding], expectedVersion=0)
    group_right = dict(productId=product, squadId=group, denied=False, revoked=False)
    product_path = root + '/products/' + product
    assignments = root + '/assignments/'

    def put(path, payload):
        status, body = operator('PUT', path, payload)
        require(status == 200 and json.loads(body) == dict(status='queued', version=payload['expectedVersion'] + 1),
                'ACL operator write HTTP ' + str(status))

    def policy(expected):
        status, body = operator('GET', root)
        require(status == 200, 'ACL operator read')
        view = json.loads(body)
        require(view['products'] == [dict(id=product, bindingIds=[binding], version=1)],
                'ACL catalog mismatch')
        rows = json.loads(sql("""SELECT coalesce(json_agg(json_strip_nulls(json_build_object(
            'id',id,'productId',product_id,'userId',user_id,'squadId',squad_id,
            'version',version,'denied',denied,'revoked',revoked)) ORDER BY id),'[]')
            FROM panel.product_access_assignments"""))
        for row in expected:
            require(int(sql(f"""SELECT count(*) FROM admin_audit_events WHERE target_id='{row['id']}'
                AND action='settings.update' AND outcome='ok'""")) == row['version'], 'ACL assignment audit')
        for values in (view['assignments'], rows):
            require(sorted(values, key=lambda row: row['id']) == sorted(expected, key=lambda row: row['id']),
                    'ACL assignments differ')

    def watermark():
        return int(sql('SELECT coalesce(max(id),0) FROM panel.river_job'))

    def ack(uid, action, after, revision):
        confirmed = []

        def newer():
            value = sql(f"""SELECT (metadata->'output'->>'revision')::bigint
                FROM panel.river_job WHERE kind='membership_node' AND state='completed'
                AND id>{after} AND args->>'userId'='{uid}' AND args->>'nodeId'='{node}'
                AND metadata->'output'->>'state'='acknowledged'
                AND metadata->'output'->>'action'='{action}'
                AND (metadata->'output'->>'revision')::bigint>{revision}
                ORDER BY id DESC LIMIT 1""")
            if value:
                confirmed.append(int(value))
                return True
            return False

        until(newer, 'ACL fresh ' + action + ' ACK', 40)
        return confirmed[0]

    status, body = call(3181, product_path, catalog, 'PUT', token)
    require(status == 403 and json.loads(body).get('error') == 'ADMIN_SESSION_REQUIRED',
            'ACL accepted a bearer without an operator cookie')
    require(sql('SELECT count(*) FROM panel.product_access_products') == '0', 'ACL unauthorized write')
    put(product_path, catalog)
    put(assignments + grant, dict(group_right, expectedVersion=0))
    baseline = dict(group_right, id=grant, version=1)
    policy([baseline])

    initial = watermark()
    a, a_path, first, key_a = issue('acl-first')
    b, b_path, second, key_b = issue('acl-control')
    require(a != b and a_path != b_path and key_a != key_b, 'ACL duplicate identity')
    rev = ack(a, 'add', initial, 0)
    ack(b, 'add', initial, 0)

    def accounts(blocked, *, removed=False):
        for uid, credential in ((a, key_a), (b, key_b)):
            member = 'f' if removed and uid == a else 't'
            require(sql(f"""SELECT u.xray_uuid, EXISTS(SELECT FROM group_members gm
                WHERE gm.user_id=u.id AND gm.group_id='{group}') FROM users u
                WHERE u.id='{uid}' AND u.status='active'""") == f'{credential}|{member}',
                    'ACL owner or squad changed')
            status, body = call(3181, '/api/users/' + str(uid) + '/endpoints', token=token)
            require(status == 200, 'ACL endpoints HTTP ' + str(status))
            ports = [row['port'] for row in json.loads(body)['endpoints']]
            require(ports == ([] if blocked and uid == a else [24443]), 'ACL endpoint scope')

    def profiles(old, wanted):
        def observed():
            status, raw = call(3100, a_path)
            require(status == 200 and raw in (old, wanted), 'ACL unexpected A profile')
            require(call(3100, b_path) == (200, second), 'ACL changed B profile')
            return raw == wanted

        until(observed, 'ACL subscription convergence', 10)

    accounts(False)
    profiles(first, first)
    live.before(first, second)
    print('PASS I1 ACL squad grant, two acknowledged memberships and live RAW clients')

    before = watermark()
    personal = dict(userId=str(a), productId=product, denied=True, revoked=False)
    put(assignments + denial, dict(personal, expectedVersion=0))
    removed = ack(a, 'remove', before, rev)
    policy([baseline, dict(personal, id=denial, version=1)])
    accounts(True)
    profiles(first, b'')
    require(live.roster([str(key_b)]) == live.pid, 'ACL denial restarted core')
    # Existing authorized sessions can drain. Only a new connection tests admission.
    live.retained(25081, finish=True)

    def refused():
        live.retained(25082)
        with socket.create_connection(('127.0.0.1', 25081), 5) as client:
            client.settimeout(3)
            try:
                client.sendall(secrets.token_bytes(48))
                require(client.recv(1) == b'', 'ACL denied stream returned data')
            except ConnectionResetError:
                pass
        require(not select.select([live.observer], [], [], 0.4)[0], 'ACL revoked route reached observer')
        live.exchange(25082)
        require(live.roster([str(key_b)]) == live.pid, 'ACL changed roster during refusal')

    refused()
    refused()
    profiles(b'', b'')
    print('PASS I1 ACL individual denial, old A profile refused twice, B retained and fresh')

    withdrawn = dict(personal, denied=False, revoked=True)

    def membership_jobs():
        return sql(f"""SELECT id FROM panel.river_job
            WHERE kind IN ('membership_reconcile', 'membership_node')
            AND args->>'userId' IN ('{a}','{b}') ORDER BY id""")

    jobs = membership_jobs()
    code, data = operator('PUT', assignments + denial, dict(withdrawn, expectedVersion=0))
    require(code == 409 and json.loads(data).get('error') == 'PRODUCT_ACCESS_CHANGED',
            'ACL stale denial change')
    policy([baseline, dict(personal, id=denial, version=1)])
    profiles(b'', b'')
    refused()
    require(jobs and membership_jobs() == jobs, 'ACL stale change queued a membership')
    before = watermark()
    put(assignments + denial, dict(withdrawn, expectedVersion=1))
    restored = ack(a, 'add', before, removed)
    policy([baseline, dict(withdrawn, id=denial, version=2)])
    accounts(False)
    profiles(b'', first)
    require(live.roster([str(key_a), str(key_b)]) == live.pid, 'ACL restore restarted core')
    live.exchange(25081)
    live.retained(25082)
    live.exchange(25082)

    # The same profile must stop authorizing A when A leaves the squad.
    for leaving in (True, False):
        before = watermark()
        code, _ = call(3181, '/api/users/' + str(a), dict(groupIds=[] if leaving else [group]), 'PUT', token)
        require(code == 200, 'ACL change squad membership HTTP ' + str(code))
        restored = ack(a, 'remove' if leaving else 'add', before, restored)
        policy([baseline, dict(withdrawn, id=denial, version=2)])
        accounts(leaving, removed=leaving)
        if leaving:
            profiles(first, b'')
            refused()
        else:
            profiles(b'', first)
            require(live.roster([str(key_a), str(key_b)]) == live.pid, 'ACL rejoin roster')
            live.exchange(25081)
            live.retained(25082, finish=True)
            live.exchange(25082)
    require(not select.select([live.observer], [], [], 0.5)[0], 'ACL late observer connection')
    print('PASS I1 ACL stale write refused, restored grant, squad leave and rejoin, same live core')
