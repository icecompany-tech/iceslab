"""Force a real user edit between node delivery and River's snooze commit."""
import json
import time
from urllib.parse import urlsplit


def exercise_overlap(live, issue, sql, nid, call, token):
    require = live.require
    until = live.until
    other, control, kept, _ = issue('control')
    untouched = live.snapshot(sql, nid, other)
    require(untouched, 'control already due')

    def running(uid, action):
        require(action == 'add', 'unexpected overlap action')
        query = f"""SELECT id FROM panel.river_job WHERE kind='membership_node'
                    AND args->>'userId'='{uid}' AND args->>'nodeId'='{nid}' AND state='running'
                    AND attempt=1 AND metadata->'output' IS NULL"""
        until(lambda: live.alive() and (live.root / ('overlap.running-' + sql(query))).exists(),
              'real delivery barrier', 12)

    for action, port in [('disable', 25081), ('replace', 25084)]:
        (live.root / 'overlap.arm').touch(exist_ok=False)
        uid, path, raw, key = issue('overlap-' + action, running)
        pair = f"kind='membership_node' AND args->>'userId'='{uid}' AND args->>'nodeId'='{nid}'"
        job = int(sql(f"SELECT id FROM panel.river_job WHERE {pair}"))
        require((live.root / f'overlap.running-{job}').is_file(), 'wrong job blocked')
        if action == 'disable':
            live.before(raw, kept)
        else:
            old = live.client('race-old', raw, port)
            require(old == str(key) and live.roster([old, live.b]) == live.pid, 'overlap old roster')
            live.exchange(port, keep=True)

        watermark = int(sql("SELECT max(id) FROM panel.river_job"))
        endpoint = f'/api/users/{uid}'
        started = time.monotonic()
        if action == 'disable':
            status, body = call(3181, endpoint, {'status': 'disabled'}, 'PUT', token)
        else:
            status, body = call(3181, endpoint + '/reissue-credentials', method='POST', token=token)
        require(status == 200 and json.loads(body)['id'] == str(uid), 'overlap operator edit')
        parent = f"""kind='membership_reconcile' AND args->>'userId'='{uid}'
                    AND id>{watermark} AND state='completed'"""
        until(lambda: sql(f"SELECT count(*) FROM panel.river_job WHERE {parent}") == '1',
              'new fanout during delivery', 6)
        original = sql(f"""SELECT id, state, attempt, (extract(epoch FROM attempted_at)*1000000)::bigint
                            FROM panel.river_job WHERE {pair}""").split('|')
        require(original[:3] == [str(job), 'running', '1'] and len(original) == 4,
                'original child no longer running')
        attempt = int(original[3])
        observer = f"""kind='membership_node_after' AND id>{watermark}
                       AND args->>'userId'='{uid}' AND args->>'nodeId'='{nid}'
                       AND args->>'blockedByJobId'='{job}' AND args->>'watchAttempt'='{attempt}'"""
        require(sql(f"SELECT count(*) FROM panel.river_job WHERE {observer}") == '1',
                'missing or duplicate observer')
        # The pre-edit credentials still work. A disconnected node cannot
        # satisfy the later denial. Check the independent account as well.
        live.exchange(port)
        live.retained(25082)
        (live.root / f'overlap.release-{job}').touch(exist_ok=False)
        scheduled = f"""SELECT id,metadata->'output'->>'revision',extract(epoch FROM scheduled_at)
                        FROM panel.river_job WHERE {pair} AND state='scheduled'
                        AND metadata->'output'->>'state'='agent-unsupported'
                        AND metadata->'output'->>'action' IS NULL"""
        until(lambda: sql(scheduled) != '', 'original snooze persisted', 5)
        initial, revision, due = sql(scheduled).split('|')
        require(int(initial) == job and int(revision) > 0 and float(due) > time.time() + 40,
                'missing original retry deadline')
        live.waiting[uid] = (job, int(revision))
        live.pending(sql, nid, uid, action)
        elapsed = time.monotonic() - started
        require(time.time() < float(due) and elapsed < 18, 'only ordinary timer fired')
        require(sql(f"SELECT state FROM panel.river_job WHERE {observer}") == 'completed',
                'attempt observer did not finish')
        require(sql(f"""SELECT id FROM panel.river_job WHERE {pair}
                    AND attempted_at > to_timestamp({attempt}::numeric / 1000000)
                    AND (metadata->>'snoozes')::int=2 AND state='scheduled'""") == str(job)
                and sql(f"SELECT count(*) FROM panel.river_job WHERE {pair}") == '1',
                'unexpected retry, duplicate or stale node delivery')
        if action == 'disable':
            until(lambda: call(3100, path)[0] == 403, 'overlap disabled URL')
            live.after()
        else:
            until(lambda: call(3100, path)[0] == 404, 'overlap replaced URL')
            replacement = json.loads(body)['subscriptionToken']
            code, fresh = call(3100, '/qa/' + replacement + '/raw')
            require(code == 200 and urlsplit(fresh.decode().strip()).username != str(key), 'replaced key')
            current = live.client('race-new', fresh, 25085)
            require(current == sql(f"SELECT xray_uuid FROM users WHERE id='{uid}'")
                    and live.roster([current, live.b]) == live.pid, 'overlap new roster')
            live.retained(port, finish=True)
            live.refused(port)
            live.exchange(25085)
            live.retained(25082)
            live.exchange(25082)
        require(sql(f"""SELECT count(*) FROM panel.river_job WHERE kind='membership_node_after'
                    AND args->>'userId'='{other}'""") == '0', 'unrelated observer')
        require(call(3100, control) == (200, kept) and live.snapshot(sql, nid, other) == untouched,
                'control user changed')
        print(f'PASS I1 U3 overlap {action} {elapsed:.3f}s, same job before timer, B unchanged')
