"""Exercise a live Xray profile sockopt edit without changing either client RAW."""
import copy
import json
from urllib.parse import urlsplit


def _need(live, condition, message):
    live.require(condition, message)


def exercise_sockopt(live, sql, nid, call, token, profile, config, uid, path, raw,
                     other, control, kept):
    """Run the N3 profile edit against the first-install Xray fixture.

    This function is imported by test-go-first-install.py after both users have
    received their initial RAW links and before the normal held-stream check.
    """
    profile_id = profile['id']
    first_raw_credential = urlsplit(raw.decode().strip()).username
    second_raw_credential = urlsplit(kept.decode().strip()).username

    def credential(user):
        value = sql(f"SELECT xray_uuid::text FROM users WHERE id='{user}'")
        _need(live, value and value != str(user), 'user credential')
        return value

    first_credential = credential(uid)
    second_credential = credential(other)
    _need(live, first_raw_credential == first_credential and
          second_raw_credential == second_credential and
          first_credential != second_credential, 'RAW credential mapping')

    def read_server(expected_sockopt=None):
        try:
            document = json.loads(live.server.read_bytes())
        except (OSError, ValueError):
            _need(live, False, 'server.json')
        inbounds = [entry for entry in document.get('inbounds', [])
                    if entry.get('protocol') == 'vless' and entry.get('port') == 24443]
        _need(live, len(inbounds) == 1, 'Xray VLESS inbound')
        inbound = inbounds[0]
        clients = inbound.get('settings', {}).get('clients', [])
        ids = sorted(client.get('id', '') or '' for client in clients)
        _need(live, ids == sorted([first_credential, second_credential]), 'Xray client roster')
        stream = inbound.get('streamSettings', {})
        _need(live, stream.get('network') == config.get('network', 'raw'), 'Xray network')
        _need(live, stream.get('security') == 'reality', 'Xray security')
        reality = stream.get('realitySettings', {})
        _need(live, reality.get('privateKey') == config.get('realityPrivateKey'),
              'REALITY private key changed')
        _need(live, reality.get('serverNames') == config.get('realityServerNames'),
              'REALITY server names changed')
        _need(live, reality.get('shortIds') == config.get('realityShortIds'),
              'REALITY short IDs changed')
        if config.get('realityDest'):
            _need(live, reality.get('dest') == config['realityDest'], 'REALITY destination changed')
        if expected_sockopt is not None:
            _need(live, stream.get('sockopt', {}) == expected_sockopt, 'Xray sockopt')
        return copy.deepcopy(stream.get('sockopt', {}))

    def raw_is_unchanged():
        _need(live, call(3100, path) == (200, raw), 'first RAW changed')
        _need(live, call(3100, control) == (200, kept), 'control RAW changed')

    def fresh_exchange(label, source, port, expected_credential):
        username = live.client(label, source, port)
        _need(live, username == expected_credential, 'temporary client credential')
        live.exchange(port)

    def sync_marker():
        row = sql(f"""SELECT COALESCE((SELECT max(id) FROM panel.river_job),0),desired_revision
 FROM nodes WHERE id='{nid}'""")
        _need(live, row and '|' in row, 'node sync baseline')
        job, revision = row.split('|')
        return int(job), int(revision)

    def wait_sync(marker, prior):
        def complete():
            row = sql(f"""SELECT n.desired_revision,n.applied_revision,
 EXISTS (SELECT FROM panel.river_job j
   WHERE j.id>{marker} AND j.kind='apply_node_inbounds' AND j.queue='inbound_sync'
     AND j.args->>'nodeId'=n.id::text
     AND (j.args->>'requestedRevision')::bigint=n.desired_revision
     AND j.state='completed'
     AND j.metadata#>>'{{output,state}}'='acknowledged')
 FROM nodes n WHERE n.id='{nid}' AND n.last_inbound_sync_error IS NULL""")
            if not row:
                return False
            desired, applied, receipt = row.split('|')
            return int(desired) > prior and desired == applied and receipt == 't'

        live.until(lambda: live.alive() and complete(), 'fresh apply_node_inbounds receipt', 45)

    # Establish the exact pre-edit server state and exercise both original RAWs.
    baseline_sockopt = read_server()
    raw_is_unchanged()
    fresh_exchange('sockopt-before-first', raw, 25110, first_credential)
    fresh_exchange('sockopt-before-control', kept, 25111, second_credential)

    changed = copy.deepcopy(config)
    changed.update(tcpUserTimeout=3000, tcpKeepAliveIdle=7, tcpKeepAliveInterval=2)
    marker, prior = sync_marker()
    status, _ = call(3181, '/api/profiles/' + profile_id,
                     {'config': changed, 'revisionSource': 'form'}, 'PUT', token)
    _need(live, status == 200, 'sockopt profile PUT')
    wait_sync(marker, prior)
    raw_is_unchanged()
    read_server({'tcpUserTimeout': 3000, 'tcpKeepAliveIdle': 7, 'tcpKeepAliveInterval': 2})
    fresh_exchange('sockopt-changed-first', raw, 25112, first_credential)
    fresh_exchange('sockopt-changed-control', kept, 25113, second_credential)

    marker, prior = sync_marker()
    reset = copy.deepcopy(config)
    reset.update(tcpUserTimeout=None, tcpKeepAliveIdle=None, tcpKeepAliveInterval=None)
    status, _ = call(3181, '/api/profiles/' + profile_id,
                     {'config': reset, 'revisionSource': 'form'}, 'PUT', token)
    _need(live, status == 200, 'sockopt reset PUT')
    wait_sync(marker, prior)
    raw_is_unchanged()
    read_server(baseline_sockopt)
    fresh_exchange('sockopt-reset-first', raw, 25114, first_credential)
    fresh_exchange('sockopt-reset-control', kept, 25115, second_credential)
    print('PASS I1 N3 Xray sockopt edit/reset: River receipts, server fields, keys, REALITY and both RAWs preserved')
