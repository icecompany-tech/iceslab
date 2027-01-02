"""Exercise a group base product and a personal addon product."""

import json
import runpy
from pathlib import Path
from urllib.parse import parse_qs, urlsplit
import uuid


def exercise_addon(live, issue, sql, nid, call, token, group_id, profile_id,
                   addon_profile_id, until, require, operator):
    require(live is not None and operator is not None and token,
            'addon requires live transport and operator session')
    node = uuid.UUID(str(nid))
    group = str(uuid.UUID(str(group_id)))
    profile = uuid.UUID(str(profile_id))
    addon_profile = uuid.UUID(str(addon_profile_id))

    binding = str(uuid.UUID(sql(f"""SELECT id FROM profile_node_bindings
        WHERE node_id='{node}' AND profile_id='{profile}' AND enabled AND port=24443""")))
    addon_binding = str(uuid.UUID(sql(f"""SELECT id FROM profile_node_bindings
        WHERE node_id='{node}' AND profile_id='{addon_profile}' AND enabled AND port=24445""")))
    require(binding != addon_binding, 'addon bindings overlap')

    product, addon_product = str(uuid.uuid4()), str(uuid.uuid4())
    group_assignment = str(uuid.uuid4())
    personal_assignment = str(uuid.uuid4())
    root = '/api/product-access'
    assignments = root + '/assignments/'

    products = [
        dict(id=product, bindingIds=[binding], version=1),
        dict(id=addon_product, bindingIds=[addon_binding], version=1),
    ]

    def decode(data, label):
        try:
            return json.loads(data)
        except (TypeError, ValueError):
            raise RuntimeError(label + ' invalid JSON') from None

    def operator_put(path, payload):
        status, body = operator('PUT', path, payload)
        require(status == 200, 'addon operator write HTTP ' + str(status))
        value = decode(body, 'addon operator write')
        require(value == dict(status='queued', version=payload['expectedVersion'] + 1),
                'addon operator ACK')

    def assignment_row(assignment, product_id, owner_key, owner):
        return dict(id=assignment, version=1, productId=product_id,
                    **{owner_key: owner}, denied=False, revoked=False)

    def policy(expected_assignments):
        status, body = operator('GET', root)
        require(status == 200, 'addon policy GET HTTP ' + str(status))
        view = decode(body, 'addon policy GET')
        got_products = sorted(view.get('products', []), key=lambda row: row['id'])
        want_products = sorted(products, key=lambda row: row['id'])
        for row in got_products:
            row['bindingIds'] = sorted(row.get('bindingIds', []))
        for row in want_products:
            row['bindingIds'] = sorted(row['bindingIds'])
        require(got_products == want_products, 'addon policy products')
        got_assignments = sorted(view.get('assignments', []), key=lambda row: row['id'])
        want_assignments = sorted(expected_assignments, key=lambda row: row['id'])
        require(got_assignments == want_assignments, 'addon policy assignments')

        sql_products = decode(sql("""SELECT coalesce(json_agg(json_build_object(
            'id',p.product_id::text,'version',p.version,'bindingIds',
            (SELECT coalesce(json_agg(b.binding_id::text ORDER BY b.binding_id),'[]')
             FROM panel.product_access_bindings b
             WHERE b.product_id=p.product_id AND b.active))
            ORDER BY p.product_id),'[]')
            FROM panel.product_access_products p"""), 'addon SQL products')
        sql_assignments = decode(sql("""SELECT coalesce(json_agg(json_strip_nulls(
            json_build_object('id',id::text,'productId',product_id::text,
            'userId',user_id::text,'squadId',squad_id::text,'version',version,
            'denied',denied,'revoked',revoked,'leaseId',lease_id::text,
            'leaseVersion',lease_version)) ORDER BY id),'[]')
            FROM panel.product_access_assignments"""), 'addon SQL assignments')
        for row in sql_products:
            row['bindingIds'] = sorted(row.get('bindingIds', []))
        require(sorted(sql_products, key=lambda row: row['id']) == want_products,
                'addon SQL products differ')
        require(sorted(sql_assignments, key=lambda row: row['id']) ==
                sorted([dict(row, leaseId='00000000-0000-0000-0000-000000000000',
                             leaseVersion=0) for row in want_assignments],
                       key=lambda row: row['id']),
                'addon SQL assignments differ')

    def endpoints(uid, wanted):
        status, body = call(3181, '/api/users/' + str(uid) + '/endpoints',
                            token=token)
        require(status == 200, 'addon endpoints HTTP ' + str(status))
        view = decode(body, 'addon endpoints')
        ports = [item.get('port') for item in view.get('endpoints', [])]
        require(sorted(ports) == sorted(wanted), 'addon endpoint scope')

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

    def membership_jobs():
        return decode(sql(f"""SELECT coalesce(json_agg(json_build_array(
            j.kind::text,j.id::text,j.xmin::text,j.args->>'userId',
            j.metadata->'output'->>'action',
            j.metadata->'output'->>'revision',j.state,
            encode(sha256(convert_to(to_jsonb(j)::text,'UTF8')),'hex'))
            ORDER BY j.id),'[]')
            FROM panel.river_job j
            WHERE j.kind IN ('membership_reconcile','membership_node')
            AND j.args->>'userId' IN ('{a}','{b}')
            AND (j.kind='membership_reconcile' OR j.args->>'nodeId'='{node}')"""),
            'addon membership jobs')

    def fresh_ack(uid, action, after_id, label):
        def observed():
            value = sql(f"""SELECT coalesce(max((metadata->'output'->>'revision')::bigint),0)
                FROM panel.river_job
                WHERE kind='membership_node' AND state='completed'
                AND id>{after_id} AND args->>'nodeId'='{node}'
                AND args->>'userId'='{uid}'
                AND metadata->'output'->>'state'='acknowledged'
                AND metadata->'output'->>'action'='{action}'""")
            if int(value) > 0:
                observed.revision = int(value)
                return True
            return False

        until(observed, label + ' ACK', 40)
        return observed.revision

    def watermark():
        return int(sql('SELECT coalesce(max(id),0) FROM panel.river_job'))

    def changed_jobs(before, after, owner, label):
        prior_ids = {row[1] for row in before}
        new_rows = [row for row in after if row[1] not in prior_ids]
        before_b = {row[1]: (row[2], row[7]) for row in before
                    if row[3] == str(b)}
        after_b = {row[1]: (row[2], row[7]) for row in after
                   if row[3] == str(b)}
        require(before_b == after_b, label + ' changed B River jobs')
        require(new_rows and {row[0] for row in new_rows} ==
                {'membership_reconcile', 'membership_node'}
                and all(row[3] == str(owner) for row in new_rows)
                and any(row[0] == 'membership_node' and row[4] == 'add'
                        for row in new_rows),
                label + ' queued unrelated River work')
        return new_rows

    operator_put(root + '/products/' + product,
                 dict(bindingIds=[binding], expectedVersion=0))
    operator_put(root + '/products/' + addon_product,
                 dict(bindingIds=[addon_binding], expectedVersion=0))
    group_row = assignment_row(group_assignment, product, 'squadId', group)
    operator_put(assignments + group_assignment,
                 dict(productId=product, squadId=group, denied=False,
                      revoked=False, expectedVersion=0))
    policy([group_row])

    a, path_a, first, key_a = issue('addon-a')
    b, path_b, second, key_b = issue('addon-b')
    require(a != b and path_a != path_b and key_a != key_b,
            'addon identities overlap')
    raw_link(first, key_a, 24443, 'addon A base')
    raw_link(second, key_b, 24443, 'addon B base')
    endpoints(a, [24443])
    endpoints(b, [24443])
    policy([group_row])

    phase = runpy.run_path(str(Path(__file__).with_name(
        'test-go-first-addon-live.py')))['addon_live'](live, first, second, require)

    before_grant_jobs = membership_jobs()
    before_grant_watermark = watermark()
    initial_a_revisions = [int(row[5]) for row in before_grant_jobs
                           if row[3] == str(a) and row[5] not in (None, '')]
    initial_a_revision = max(initial_a_revisions, default=0)
    personal = assignment_row(personal_assignment, addon_product, 'userId', str(a))
    operator_put(assignments + personal_assignment,
                 dict(productId=addon_product, userId=str(a), denied=False,
                      revoked=False, expectedVersion=0))
    grant_revision = fresh_ack(a, 'add', before_grant_watermark, 'addon grant')
    require(grant_revision > initial_a_revision,
            'addon grant River revision did not increase')
    after_grant_jobs = membership_jobs()
    changed_jobs(before_grant_jobs, after_grant_jobs, a, 'addon grant')
    policy([group_row, personal])
    raw_link(first, key_a, 24443, 'addon A base')
    grant_state = None

    def granted_raw():
        nonlocal grant_state
        status_a, body_a = call(3100, path_a)
        status_b, body_b = call(3100, path_b)
        require(status_a == 200 and status_b == 200,
                'addon grant RAW HTTP')
        lines = body_a.splitlines()
        require(len(lines) in (1, 2) and all(lines) and
                (len(lines) == 1 and lines[0] == first or
                 len(lines) == 2 and lines.count(first) == 1 and first in lines),
                'addon grant A RAW state')
        require(body_b == second, 'addon grant leaked B RAW')
        if len(lines) == 1:
            return False
        extra = next(line for line in lines if line != first)
        if grant_state is None:
            raw_link(extra, key_a, 24445, 'addon A extra')
            grant_state = (body_a, extra)
            return True
        grant_body, expected_extra = grant_state
        require(extra == expected_extra and set(lines) == {first, expected_extra},
                'addon grant A RAW changed')
        return True

    until(granted_raw, 'addon grant RAW convergence', 20)
    require(grant_state is not None, 'addon grant RAW state missing')
    grant_body, extra = grant_state
    endpoints(a, [24443, 24445])
    endpoints(b, [24443])
    policy([group_row, personal])
    phase(extra)

    stale_jobs = membership_jobs()
    status, body = operator('PUT', assignments + personal_assignment,
                            dict(productId=addon_product, userId=str(a),
                                 denied=False, revoked=False, expectedVersion=0))
    require(status == 409 and decode(body, 'addon stale write').get('error') ==
            'PRODUCT_ACCESS_CHANGED', 'addon stale grant accepted')
    require(membership_jobs() == stale_jobs, 'addon stale write queued River work')
    policy([group_row, personal])

    before_revoke_watermark = watermark()
    before_revoke_jobs = membership_jobs()
    operator_put(assignments + personal_assignment,
                 dict(productId=addon_product, userId=str(a), denied=False,
                      revoked=True, expectedVersion=1))
    revoke_revision = fresh_ack(a, 'add', before_revoke_watermark, 'addon revoke add')
    require(revoke_revision > grant_revision,
            'addon River revisions did not increase')
    after_revoke_jobs = membership_jobs()
    changed_jobs(before_revoke_jobs, after_revoke_jobs, a, 'addon revoke')
    withdrawn = dict(personal, version=2, revoked=True)
    policy([group_row, withdrawn])
    raw_state(path_a, (grant_body, first), first, 'addon revoke A')
    raw_state(path_b, (second,), second, 'addon revoke B')
    endpoints(a, [24443])
    endpoints(b, [24443])
    phase(None)
    print('PASS I1 ADDON independent grant and revoke')
