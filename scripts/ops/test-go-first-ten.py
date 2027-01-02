"""Exercise an isolated ten-binding product and its personal revocation."""

import json
import runpy
from pathlib import Path
from urllib.parse import parse_qs, urlsplit
import uuid


def exercise_ten(live, issue, sql, nid, call, token, group_id, profile_id,
                 ten_profile_ids, until, require, operator):
    require(live is not None and operator is not None and token,
            'ten product requires live transport and operator session')
    node = uuid.UUID(str(nid))
    group = str(uuid.UUID(str(group_id)))
    profile = uuid.UUID(str(profile_id))
    require(len(ten_profile_ids) == 10, 'ten product needs exactly ten profiles')
    ten_profiles = [uuid.UUID(str(value)) for value in ten_profile_ids]
    require(len(set(ten_profiles)) == 10, 'ten product profiles overlap')

    def binding_for(profile_id, port):
        return str(uuid.UUID(sql(f"""SELECT id FROM profile_node_bindings
            WHERE node_id='{node}' AND profile_id='{profile_id}'
            AND enabled AND port={port}""")))

    binding = binding_for(profile, 24443)
    ten_bindings = [binding_for(profile_id, 24450 + index)
                    for index, profile_id in enumerate(ten_profiles)]
    require(binding not in ten_bindings and len(set(ten_bindings)) == 10,
            'ten product bindings overlap')

    product, ten_product = str(uuid.uuid4()), str(uuid.uuid4())
    group_assignment = str(uuid.uuid4())
    denial_assignment = str(uuid.uuid4())
    ten_assignment = str(uuid.uuid4())
    root = '/api/product-access'
    assignments = root + '/assignments/'
    products = [
        dict(id=product, bindingIds=[binding], version=1),
        dict(id=ten_product, bindingIds=ten_bindings, version=1),
    ]

    def decode(data, label):
        try:
            return json.loads(data)
        except (TypeError, ValueError):
            raise RuntimeError(label + ' invalid JSON') from None

    def operator_put(path, payload):
        status, body = operator('PUT', path, payload)
        require(status == 200, 'ten operator write HTTP ' + str(status))
        require(decode(body, 'ten operator write') ==
                dict(status='queued', version=payload['expectedVersion'] + 1),
                'ten operator ACK')

    def assignment_row(assignment, product_id, owner_key, owner,
                       *, denied=False, revoked=False, version=1):
        return dict(id=assignment, version=version, productId=product_id,
                    **{owner_key: owner}, denied=denied, revoked=revoked)

    def policy(expected_assignments):
        status, body = operator('GET', root)
        require(status == 200, 'ten policy GET HTTP ' + str(status))
        view = decode(body, 'ten policy GET')
        got_products = sorted(view.get('products', []), key=lambda row: row['id'])
        want_products = sorted(products, key=lambda row: row['id'])
        for row in got_products:
            row['bindingIds'] = sorted(row.get('bindingIds', []))
        for row in want_products:
            row['bindingIds'] = sorted(row['bindingIds'])
        require(got_products == want_products, 'ten policy products')
        got_assignments = sorted(view.get('assignments', []), key=lambda row: row['id'])
        want_assignments = sorted(expected_assignments, key=lambda row: row['id'])
        require(got_assignments == want_assignments, 'ten policy assignments')

        sql_products = decode(sql("""SELECT coalesce(json_agg(json_build_object(
            'id',p.product_id::text,'version',p.version,'bindingIds',
            (SELECT coalesce(json_agg(b.binding_id::text ORDER BY b.binding_id),'[]')
             FROM panel.product_access_bindings b
             WHERE b.product_id=p.product_id AND b.active))
            ORDER BY p.product_id),'[]')
            FROM panel.product_access_products p"""), 'ten SQL products')
        sql_assignments = decode(sql("""SELECT coalesce(json_agg(json_strip_nulls(
            json_build_object('id',id::text,'productId',product_id::text,
            'userId',user_id::text,'squadId',squad_id::text,'version',version,
            'denied',denied,'revoked',revoked,'leaseId',lease_id::text,
            'leaseVersion',lease_version)) ORDER BY id),'[]')
            FROM panel.product_access_assignments"""), 'ten SQL assignments')
        for row in sql_products:
            row['bindingIds'] = sorted(row.get('bindingIds', []))
        require(sorted(sql_products, key=lambda row: row['id']) == want_products,
                'ten SQL products differ')
        sql_want = sorted([dict(row,
                                leaseId='00000000-0000-0000-0000-000000000000',
                                leaseVersion=0)
                           for row in want_assignments], key=lambda row: row['id'])
        require(sorted(sql_assignments, key=lambda row: row['id']) == sql_want,
                'ten SQL assignments differ')

    def endpoints(uid, wanted):
        status, body = call(3181, '/api/users/' + str(uid) + '/endpoints',
                            token=token)
        require(status == 200, 'ten endpoints HTTP ' + str(status))
        ports = [item.get('port') for item in decode(body, 'ten endpoints').get('endpoints', [])]
        require(sorted(ports) == sorted(wanted), 'ten endpoint scope')

    def raw_link(raw, credential, port, label):
        require(isinstance(raw, bytes) and len(raw.splitlines()) == 1,
                label + ' RAW shape')
        try:
            link = urlsplit(raw.decode().strip())
            query = parse_qs(link.query)
            valid = (link.scheme == 'vless' and link.hostname == '127.0.0.1'
                     and link.port == port and not link.password
                     and uuid.UUID(link.username) == credential
                     and query.get('type') == ['raw']
                     and query.get('security') == ['reality']
                     and query.get('flow') == ['xtls-rprx-vision'])
        except (AttributeError, TypeError, ValueError):
            valid = False
        require(valid, label + ' RAW endpoint')

    def raw_state(path, allowed, wanted, label):
        observed = []

        def ready():
            status, body = call(3100, path)
            require(status == 200 and body in allowed,
                    label + ' RAW HTTP ' + str(status))
            observed.append(body)
            return body == wanted

        until(ready, label + ' RAW convergence', 20)
        require(observed[-1] == wanted, label + ' RAW target')

    def paired_raw_state(path_a, allowed_a, wanted_a, path_b, wanted_b, label):
        observed = []

        def ready():
            status_a, body_a = call(3100, path_a)
            status_b, body_b = call(3100, path_b)
            require(status_a == 200 and body_a in allowed_a,
                    label + ' A RAW HTTP')
            require(status_b == 200 and body_b == wanted_b,
                    label + ' B RAW HTTP')
            observed.append(body_a)
            return body_a == wanted_a

        until(ready, label + ' RAW convergence', 20)
        require(observed[-1] == wanted_a, label + ' A RAW target')

    def ten_raw_state(path_a, path_b, credential_a, first, second):
        observed = []

        def ready():
            status_a, body_a = call(3100, path_a)
            status_b, body_b = call(3100, path_b)
            require(status_a == 200 and status_b == 200, 'ten RAW HTTP')
            lines = body_a.splitlines()
            require(len(lines) in (0, 10), 'ten A RAW cardinality')
            if len(lines) == 10:
                expected_ports = set(range(24450, 24460))
                seen_ports = set()
                for line in lines:
                    try:
                        port = urlsplit(line.decode().strip()).port
                    except (AttributeError, TypeError, ValueError):
                        port = None
                    require(port in expected_ports and port not in seen_ports,
                            'ten A RAW port set')
                    seen_ports.add(port)
                    raw_link(line, credential_a, port, 'ten A endpoint')
                require(seen_ports == expected_ports,
                        'ten A RAW port set is incomplete')
            require(body_b == second, 'ten grant changed B RAW')
            observed.append(body_a)
            return len(lines) == 10

        until(ready, 'ten grant RAW convergence', 20)
        body_a = observed[-1]
        require(body_a != first and first not in body_a.splitlines(),
                'ten grant retained base RAW')
        return body_a

    def membership_jobs():
        return decode(sql(f"""SELECT coalesce(json_agg(json_build_array(
            j.id::text,j.xmin::text,j.kind::text,j.args->>'userId',
            j.metadata->'output'->>'action',
            j.metadata->'output'->>'revision',j.state,
            encode(sha256(convert_to(to_jsonb(j)::text,'UTF8')),'hex'))
            ORDER BY j.id),'[]')
            FROM panel.river_job j
            WHERE j.kind IN ('membership_reconcile','membership_node')
            AND j.args->>'userId' IN ('{a}','{b}')
            AND (j.kind='membership_reconcile' OR j.args->>'nodeId'='{node}')"""),
                      'ten membership jobs')

    def watermark():
        return int(sql('SELECT coalesce(max(id),0) FROM panel.river_job'))

    def fresh_ack(uid, action, after_id, previous, label):
        def observed():
            value = sql(f"""SELECT coalesce(max((metadata->'output'->>'revision')::bigint),0)
                FROM panel.river_job
                WHERE kind='membership_node' AND state='completed'
                AND id>{after_id} AND args->>'nodeId'='{node}'
                AND args->>'userId'='{uid}'
                AND metadata->'output'->>'state'='acknowledged'
                AND metadata->'output'->>'action'='{action}'
                AND (metadata->'output'->>'revision')::bigint>{previous}""")
            if int(value) > previous:
                observed.revision = int(value)
                return True
            return False

        until(observed, label + ' ACK', 40)
        return observed.revision

    def changed_jobs(before, after, owner, action, label):
        before_ids = {row[0] for row in before}
        new_rows = [row for row in after if row[0] not in before_ids]
        before_b = {row[0]: (row[1], row[7]) for row in before if row[3] == str(b)}
        after_b = {row[0]: (row[1], row[7]) for row in after if row[3] == str(b)}
        require(before_b == after_b, label + ' changed B River jobs')
        require(new_rows and {row[2] for row in new_rows} ==
                {'membership_reconcile', 'membership_node'} and
                all(row[3] == str(owner) for row in new_rows) and
                any(row[2] == 'membership_node' and row[4] == action
                    for row in new_rows),
                label + ' queued unexpected River work')
        return new_rows

    operator_put(root + '/products/' + product,
                 dict(bindingIds=[binding], expectedVersion=0))
    operator_put(root + '/products/' + ten_product,
                 dict(bindingIds=ten_bindings, expectedVersion=0))
    group_row = assignment_row(group_assignment, product, 'squadId', group)
    operator_put(assignments + group_assignment,
                 dict(productId=product, squadId=group, denied=False,
                      revoked=False, expectedVersion=0))
    policy([group_row])

    a, path_a, first, key_a = issue('ten-a')
    b, path_b, second, key_b = issue('ten-b')
    require(a != b and path_a != path_b and key_a != key_b,
            'ten identities overlap')
    raw_link(first, key_a, 24443, 'ten A base')
    raw_link(second, key_b, 24443, 'ten B base')
    endpoints(a, [24443])
    endpoints(b, [24443])
    policy([group_row])

    phase = runpy.run_path(str(Path(__file__).with_name(
        'test-go-first-ten-live.py')))['ten_live'](live, first, second, require)

    before_deny_jobs = membership_jobs()
    before_deny_watermark = watermark()
    initial_a_revisions = [int(row[5]) for row in before_deny_jobs
                           if row[3] == str(a) and row[5] not in (None, '')]
    initial_a_revision = max(initial_a_revisions, default=0)
    denial = assignment_row(denial_assignment, product, 'userId', str(a), denied=True)
    operator_put(assignments + denial_assignment,
                 dict(productId=product, userId=str(a), denied=True,
                      revoked=False, expectedVersion=0))
    deny_revision = fresh_ack(a, 'remove', before_deny_watermark,
                              initial_a_revision, 'ten denial')
    require(deny_revision > initial_a_revision, 'ten denial revision did not grow')
    changed_jobs(before_deny_jobs, membership_jobs(), a, 'remove', 'ten denial')
    policy([group_row, denial])
    paired_raw_state(path_a, (b'', first), b'', path_b, second, 'ten denial')
    endpoints(a, [])
    endpoints(b, [24443])

    raw_state(path_a, (b'',), b'', 'ten grant old A')
    raw_state(path_b, (second,), second, 'ten grant old B')
    before_grant_jobs = membership_jobs()
    before_grant_watermark = watermark()
    ten_row = assignment_row(ten_assignment, ten_product, 'userId', str(a))
    operator_put(assignments + ten_assignment,
                 dict(productId=ten_product, userId=str(a), denied=False,
                      revoked=False, expectedVersion=0))
    grant_revision = fresh_ack(a, 'add', before_grant_watermark,
                               deny_revision, 'ten grant')
    require(grant_revision > deny_revision, 'ten grant revision did not grow')
    changed_jobs(before_grant_jobs, membership_jobs(), a, 'add', 'ten grant')
    policy([group_row, denial, ten_row])
    ten_body = ten_raw_state(path_a, path_b, key_a, first, second)
    endpoints(a, list(range(24450, 24460)))
    endpoints(b, [24443])
    phase(ten_body)

    stale_jobs = membership_jobs()
    status, body = operator('PUT', assignments + ten_assignment,
                            dict(productId=ten_product, userId=str(a),
                                 denied=False, revoked=True, expectedVersion=0))
    require(status == 409 and decode(body, 'ten stale revoke').get('error') ==
            'PRODUCT_ACCESS_CHANGED', 'ten stale revoke accepted')
    require(membership_jobs() == stale_jobs, 'ten stale revoke queued River work')
    policy([group_row, denial, ten_row])
    paired_raw_state(path_a, (ten_body,), ten_body, path_b, second,
                     'ten stale revoke')

    before_revoke_jobs = membership_jobs()
    before_revoke_watermark = watermark()
    operator_put(assignments + ten_assignment,
                 dict(productId=ten_product, userId=str(a), denied=False,
                      revoked=True, expectedVersion=1))
    revoke_revision = fresh_ack(a, 'remove', before_revoke_watermark,
                                grant_revision, 'ten revoke')
    require(revoke_revision > grant_revision, 'ten revoke revision did not grow')
    changed_jobs(before_revoke_jobs, membership_jobs(), a, 'remove', 'ten revoke')
    withdrawn = assignment_row(ten_assignment, ten_product, 'userId', str(a),
                               revoked=True, version=2)
    policy([group_row, denial, withdrawn])
    paired_raw_state(path_a, (b'', ten_body), b'', path_b, second, 'ten revoke')
    endpoints(a, [])
    endpoints(b, [24443])
    phase(None)
    print('PASS I1 TEN isolated product and revoke')
