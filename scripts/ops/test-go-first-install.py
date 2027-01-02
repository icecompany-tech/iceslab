"""Exercise the installed API binary in a fresh loopback-only PG16 cluster."""
from concurrent.futures import ThreadPoolExecutor
import http.client
from http.cookies import CookieError, SimpleCookie
import json
import os
from pathlib import Path
import runpy
import secrets
import signal
import socket
import subprocess
import sys
import tempfile
import time
import uuid
from urllib.parse import parse_qs, urlsplit


DB = 'iceslab_i1_test'
LOCAL = '127.0.0.1'


def require(ok, step):
    if not ok:
        raise RuntimeError(step)


def sql(statement):
    result = subprocess.run(['psql', '-XAtq', '-v', 'ON_ERROR_STOP=1', '-d', DB],
                            input=statement, text=True, capture_output=True, timeout=6)
    require(result.returncode == 0, 'SQL check')
    return result.stdout.strip()


def until(test, step, seconds=30):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if test():
            return
        time.sleep(0.1)
    raise RuntimeError(step)


def closed(port):
    with socket.socket() as sock:
        sock.settimeout(1)
        return sock.connect_ex((LOCAL, port)) != 0


def stop(child):
    if child.poll() is None:
        child.terminate()
        try:
            child.wait(timeout=6)
        except subprocess.TimeoutExpired:
            child.kill()
            child.wait(timeout=3)


def call(port, path, payload=None, method='GET', token=None, *, lose_reply=False,
         return_set_cookie=False):
    headers = {'Content-Type': 'application/json'}
    if token:
        headers['Authorization'] = 'Bearer ' + token
    conn = http.client.HTTPConnection(LOCAL, port, timeout=5)
    try:
        conn.request(method, path, None if payload is None else json.dumps(payload), headers)
        if lose_reply:
            # Wait until the server has responded, then discard the entire
            # response without parsing status, headers or credentials.
            require(port == 3181 and method == 'POST' and token and
                    path.endswith(('/rotate-subscription', '/reissue-credentials')),
                    'unexpected response loss')
            require(conn.sock.recv(1, socket.MSG_PEEK) == b'H', 'missing HTTP response')
            return
        response = conn.getresponse()
        data = response.read()
        if path.endswith('/raw') and response.status == 200:
            require(response.getheader('Content-Type', '').startswith('text/plain')
                    and response.getheader('Subscription-Userinfo'), 'RAW headers')
            # scripts/nginx/subscription-local.inc sets no-store at the external edge.
            # The separate Compose test checks that header through nginx.
        if return_set_cookie:
            return response.status, data, response.getheader('Set-Cookie')
        return response.status, data
    finally:
        conn.close()


def interrupt(binary, migrations, env, attempt):
    # Stall inside the actual migration transaction, without modifying the SQL.
    name = 'i1_' + str(attempt)
    tagged = env.copy()
    tagged['ICESLAB_STAND_DATABASE_URL'] += '&application_name=' + name
    where = ("datname=current_database() AND application_name='" + name +
             "' AND wait_event='PgSleep' AND EXISTS (SELECT FROM pg_locks l "
             "WHERE l.pid=a.pid AND locktype='advisory' AND objid=72707369 AND granted)")
    with subprocess.Popen([binary, 'api', 'migrate', migrations], env=tagged,
                          stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as proc:
        try:
            until(lambda: sql('SELECT count(*) FROM pg_stat_activity a WHERE ' + where) == '1',
                  'migration barrier ' + str(attempt), 10)
            proc.kill()
            require(proc.wait(timeout=3) == -signal.SIGKILL, 'migration not interrupted')
            # PostgreSQL can remain asleep after losing its client.
            sql('SELECT pg_terminate_backend(a.pid) FROM pg_stat_activity a WHERE ' + where)
            until(lambda: sql("SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() "
                              "AND application_name='" + name + "'") == '0', 'transaction still running')
        finally:
            stop(proc)
    missing = 'admin_users' if attempt == 1 else 'nodes'
    require(sql("SELECT to_regclass('public." + missing + "') IS NULL") == 't', 'partial DDL')
    require(sql('SELECT count(*) FROM public._prisma_migrations') == str(attempt-1), 'partial receipt')
    check = subprocess.run([binary, 'api', 'verify-public', migrations], env=env,
                           capture_output=True, timeout=10)
    require(check.returncode > 0 and b'public migrations pending' in check.stdout + check.stderr,
            'incomplete history accepted')
    with subprocess.Popen([binary, 'api'], env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT) as early:
        try:
            output = early.communicate(timeout=8)[0]
            require(early.returncode > 0 and b'check subscription journal schema' in output, 'premature API startup')
        finally:
            stop(early)
    print('PASS I1 interrupted transaction', attempt, 'committed', attempt-1, 'verification and API refused')


def migrate(binary, migrations, env):
    sql("""CREATE SCHEMA lab;
        CREATE FUNCTION lab.pause() RETURNS event_trigger LANGUAGE plpgsql AS $$
        BEGIN
            IF (current_setting('application_name')='i1_1' AND to_regclass('public.admin_users') IS NOT NULL)
            OR (current_setting('application_name')='i1_2' AND to_regclass('public.nodes') IS NOT NULL)
            THEN PERFORM pg_sleep(60); END IF;
        END $$;
        CREATE EVENT TRIGGER i1 ON ddl_command_end WHEN TAG IN ('CREATE TABLE')
        EXECUTE FUNCTION lab.pause()""")
    interrupt(binary, migrations, env, 1)
    interrupt(binary, migrations, env, 2)
    require(sql('SELECT count(*) FROM admin_users') == '0', 'unexpected admin')
    sql('DROP EVENT TRIGGER i1; DROP FUNCTION lab.pause(); DROP SCHEMA lab')
    first = sql('SELECT id FROM _prisma_migrations')
    files = sorted(p.parent.name for p in migrations.glob('*/migration.sql'))
    require(len(files) > 1, 'missing migration sources')
    modules = ['platform', 'metering', 'fleet', 'topology', 'provisioning', 'delivery', 'subscribers']
    before = None
    for _ in range(2):
        for command in ('migrate', 'verify-public'):
            result = subprocess.run([binary, 'api', command, migrations], env=env,
                                    capture_output=True, timeout=60)
            require(result.returncode == 0, 'restart ' + command)
        history = sql("""SELECT migration_name,id FROM _prisma_migrations
                         WHERE rolled_back_at IS NULL AND finished_at IS NOT NULL
                         AND applied_steps_count=1 ORDER BY migration_name""").splitlines()
        require([row.split('|')[0] for row in history] == files and history[0] == files[0] + '|' + first
                and sql('SELECT count(*) FROM _prisma_migrations') == str(len(files)), 'public history')
        private = [sql('SELECT version_id FROM panel.goose_' + name + ' WHERE is_applied ORDER BY id')
                   for name in modules]
        for rows in private:
            versions = list(map(int, rows.splitlines()))
            require(len(versions) >= 2 and versions == sorted(set(versions)), 'module history')
        state = (history, private)
        require(before is None or before == state, 'migration replay changed history')
        before = state
        require(sql('SELECT count(*) FROM admin_users') == '0', 'admin before setup')
    print('PASS I1 recovery and repeat', len(files), 'public migrations, 7 private module histories')

def exercise(root, binaries, base, start, token, live, operator=None):
    def create(path, payload=None):
        code, data = call(3181, '/api/' + path, payload, 'POST', token)
        require(code in (200, 201), 'create ' + path + ' HTTP ' + str(code))
        return json.loads(data)

    node = create('nodes', dict(name='qa-node', countryCode='DE', address='127.0.0.1:20000',
                                intendedEngines=['xray']))
    nid = uuid.UUID(node['id'])
    if live:
        live.enroll(node['payload'])
    else:
        fleet = root / 'fleet.json'
        fleet.write_text(json.dumps([dict(name='qa-node', port=20000, payload=node['payload'])]))
        events = root / 'events.ndjson'
        start('agent', [binaries / 'agent', '-nodes=' + str(fleet), '-host=' + LOCAL, '-online=1',
                        '-events=' + str(events)], base)
    until(lambda: not closed(20000), 'node listener')
    port = 24443 if live else 443
    keys = create('profiles/generate-keypair?protocol=xray')
    config = dict(subprotocol='vless', security='reality', network='raw', flow='xtls-rprx-vision',
                  realityDest='192.0.2.10:24444' if live else 'origin.invalid:443', realityServerNames=['origin.invalid'],
                  realityShortIds=[secrets.token_hex(4)], realityPrivateKey=keys['privateKey'],
                  realityPublicKey=keys['publicKey'])
    profile = create('profiles', dict(name='qa-xray', protocol='xray', config=config))
    host = create('hosts', dict(profileId=profile['id'], nodeId=str(nid), port=port, remark='qa-host'))
    addon_profile = None
    addon_host = None
    if sys.argv[4] == 'addon':
        addon_keys = create('profiles/generate-keypair?protocol=xray')
        addon_config = dict(config)
        addon_config.update(realityPrivateKey=addon_keys['privateKey'],
                            realityPublicKey=addon_keys['publicKey'],
                            realityShortIds=[secrets.token_hex(4)])
        addon_profile = create('profiles', dict(name='qa-xray-addon', protocol='xray', config=addon_config))
        addon_host = create('hosts', dict(profileId=addon_profile['id'], nodeId=str(nid), port=24445,
                                          remark='qa-addon-host'))
    ten_profiles = []
    ten_hosts = []
    if sys.argv[4] == 'ten':
        for ten_port in range(24450, 24460):
            ten_keys = create('profiles/generate-keypair?protocol=xray')
            ten_config = dict(config)
            ten_config.update(realityPrivateKey=ten_keys['privateKey'],
                              realityPublicKey=ten_keys['publicKey'],
                              realityShortIds=[secrets.token_hex(4)])
            ten_profile = create('profiles', dict(name=f'qa-xray-ten-{ten_port}',
                                                  protocol='xray', config=ten_config))
            ten_host = create('hosts', dict(profileId=ten_profile['id'], nodeId=str(nid), port=ten_port,
                                            remark=f'qa-ten-host-{ten_port}'))
            ten_profiles.append((ten_port, ten_profile))
            ten_hosts.append((ten_port, ten_host))
    profile_ids = [profile['id']]
    host_ids = [host['id']]
    if addon_profile is not None and addon_host is not None:
        profile_ids.append(addon_profile['id'])
        host_ids.append(addon_host['id'])
    ten_profile_ids = [item[1]['id'] for item in sorted(ten_profiles)]
    host_ids.extend(item[1]['id'] for item in sorted(ten_hosts))
    profile_ids.extend(ten_profile_ids)
    group = create('squads', dict(name='qa-group', profileIds=profile_ids, hostIds=host_ids))
    def synced():
        status = sql(f"""SELECT status='online',desired_revision,applied_revision,
                               last_inbound_sync_error IS NOT NULL FROM nodes WHERE id='{nid}'""")
        online, desired, applied, failed = status.split('|')
        return online == 't' and desired == applied and int(applied) > 0 and failed == 'f'

    try:
        until(synced, 'node sync', 60)
    except RuntimeError:
        if live:
            live.explain(sql, sql(f"""SELECT status='online',desired_revision,applied_revision,
                                 last_inbound_sync_error IS NOT NULL FROM nodes WHERE id='{nid}'"""))
        raise

    def receipt(uid, action):
        if sys.argv[4] in ('unconfirmed', 'overlap'):
            live.pending(sql, nid, uid, action)
            return
        until(lambda: sql(f"""SELECT EXISTS(SELECT FROM panel.river_job WHERE kind='membership_node'
            AND args->>'userId'='{uid}' AND args->>'nodeId'='{nid}' AND state='completed'
            AND metadata->'output'->>'state'='acknowledged' AND metadata->'output'->>'action'='{action}')""")
              == 't', 'membership ' + action, 60)

    def issue(user, wait=receipt):
        obj = create('users', dict(username=user, groupIds=[group['id']]))
        uid = uuid.UUID(obj['id'])
        require(obj['subscriptionToken'], 'missing token')
        path = '/qa/' + obj['subscriptionToken'] + '/raw'
        code, raw = call(3100, path)
        require(code == 200 and len(raw.splitlines()) == 1, 'first RAW HTTP ' + str(code))
        link = urlsplit(raw.decode().strip())
        require(link.scheme == 'vless' and link.hostname == LOCAL and link.port == port
                and not link.password, 'VLESS endpoint')
        credential = uuid.UUID(sql(f"SELECT xray_uuid FROM users WHERE id='{uid}'"))
        require(uuid.UUID(link.username) == credential and credential != uid, 'VLESS credential')
        query = parse_qs(link.query)
        require(query.get('type') == ['raw'] and query.get('security') == ['reality']
                and query.get('flow') == ['xtls-rprx-vision'] and query.get('pbk') == [keys['publicKey']],
                'VLESS profile')
        wait(uid, 'add')
        return uid, path, raw, credential

    if sys.argv[4] == 'overlap':
        runner = runpy.run_path(str(Path(__file__).with_name('test-go-first-overlap.py')))
        runner['exercise_overlap'](live, issue, sql, nid, call, token)
        return

    if sys.argv[4] == 'usage':
        runner = runpy.run_path(str(Path(__file__).with_name('test-go-first-usage.py')))
        runner['exercise_usage'](live, sql, nid, call, token, group['id'], receipt, until, require)
        return

    if sys.argv[4] == 'migration':
        runner = runpy.run_path(str(Path(__file__).with_name('test-go-first-migration.py')))
        runner['exercise_migration'](live, sql, nid, call, token, group['id'], receipt, until, require)
        return

    if sys.argv[4] == 'acl':
        runner = runpy.run_path(str(Path(__file__).with_name('test-go-first-acl.py')))
        runner['exercise_acl'](live, issue, sql, nid, call, token, group['id'], profile['id'], until,
                               require, operator)
        return

    if sys.argv[4] == 'addon':
        runner = runpy.run_path(str(Path(__file__).with_name('test-go-first-addon.py')))
        runner['exercise_addon'](live, issue, sql, nid, call, token, group['id'], profile['id'],
                                 addon_profile['id'], until, require, operator)
        return

    if sys.argv[4] == 'ten':
        runner = runpy.run_path(str(Path(__file__).with_name('test-go-first-ten.py')))
        runner['exercise_ten'](live, issue, sql, nid, call, token, group['id'], profile['id'],
                               ten_profile_ids, until, require, operator)
        return

    uid, path, raw, first = issue('owner-one')
    other, control, kept, second = issue('owner-two')
    require(uid != other and raw != kept and first != second and path != control, 'duplicate users')
    if sys.argv[4] == 'sockopt':
        runner = runpy.run_path(str(Path(__file__).with_name('test-go-first-sockopt.py')))
        runner['exercise_sockopt'](live, sql, nid, call, token, profile, config, uid, path, raw, other, control, kept)
    if live:
        live.before(raw, kept)
    pending = sys.argv[4] == 'unconfirmed'
    if pending:
        untouched = live.snapshot(sql, nid, other)
        require(untouched and live.snapshot(sql, nid, uid), 'retry already due')
    started = time.monotonic()
    require(call(3181, f'/api/users/{uid}', {'status': 'disabled'}, 'PUT', token)[0] == 200, 'disable')

    def denied():
        status, body = call(3100, path)
        return status == 403 and json.loads(body).get('reason') == 'DISABLED'

    def applied():
        receipt(uid, 'remove')
        return time.monotonic() - started

    with ThreadPoolExecutor(max_workers=1) as executor:
        progress = executor.submit(applied)
        until(denied, 'disabled RAW')
        raw_elapsed = time.monotonic() - started
        elapsed = progress.result()
    if pending:
        require(elapsed < 15 and live.snapshot(sql, nid, other) == untouched, 'late or unrelated retry')
        print(f'PASS I1 RAW 403 in {raw_elapsed:.3f}s, same pending job advanced in {elapsed:.3f}s, B unchanged')
    else:
        print(f'PASS I1 RAW 403 in {raw_elapsed:.3f}s, remove ACK observed in {elapsed:.3f}s')
    require(call(3100, control) == (200, kept), 'control RAW changed')
    if live:
        live.after()
        if pending:
            live.pending_reissue(issue, sql, nid, call, token)
            require(live.snapshot(sql, nid, other) == untouched, 'unrelated control retry')
        else:
            live.rotation(issue, call, sql, token, uid, path, raw, control, kept)
        return

    def observed():
        data = events.read_bytes()
        if not data.endswith(b'\n'):
            return False
        rows = [json.loads(line) for line in data.splitlines()]
        return [(e['n'], e['e'], e['u']) for e in rows if e['u']] == [
            ('qa-node', 'add', str(uid)), ('qa-node', 'add', str(other)),
            ('qa-node', 'remove', str(uid))]

    until(observed, 'synthetic core event sequence', 8)
    print('PASS I1 two VLESS subscriptions, add/add/remove ACK and agent events, disabled and stable control')


def runtime(root, binaries, migrations, version, children):
    binary = binaries / 'iceslab'
    base = {'PATH': '/usr/bin:/bin', 'HOME': str(root)}
    pg = {k: os.environ[k] for k in ('PGUSER', 'PGPASSWORD') if k in os.environ}
    dsn = f"postgres://127.0.0.1:{int(os.environ['PGPORT'])}/{DB}?sslmode=disable"
    redis = 'redis://127.0.0.1:6379/0'
    public = 'https://panel.invalid'
    database = {**base, **pg, 'ICESLAB_STAND_DATABASE_URL': dsn}
    settings = dict(REDIS_URL=redis, JWT_SECRET=secrets.token_hex(32), LISTEN='127.0.0.1:3181',
                    NODE_ENV='production', PUBLIC_URL=public, PANEL_PUBLIC_IP=LOCAL,
                    SUBSCRIPTION_PATH_PREFIX='/qa', API_TRUST_PROXY_HOPS='1',
                    API_SNAPSHOT_LISTEN='127.0.0.1:3443', API_SNAPSHOT_EVERY_SEC='1',
                    API_SNAPSHOT_TLS_CERT=str(root / 'api/server.crt'),
                    API_SNAPSHOT_TLS_KEY=str(root / 'api/server.key'),
                    API_SNAPSHOT_CLIENT_CA=str(root / 'api/ca.crt'))
    api = {**database, **{'ICESLAB_STAND_' + k: v for k, v in settings.items()}}
    sub = dict(base, SUB_LISTEN='127.0.0.1:3100', SUB_SNAPSHOT_URL='https://127.0.0.1:3443/snapshot',
               SUB_TLS_CERT=str(root / 'sub/client.crt'), SUB_TLS_KEY=str(root / 'sub/client.key'),
               SUB_TLS_CA=str(root / 'sub/ca.crt'), SUB_TRUST_PROXY_HOPS='1', PUBLIC_URL=public,
               SUBSCRIPTION_PATH_PREFIX='/qa')
    runpy.run_path(str(Path(__file__).with_name('test-go-compose.py')))['certificates'](root)

    def start(role, args, env):
        with (root / (role + '.log')).open('xb') as log:
            children[role] = subprocess.Popen(args, env=env, cwd=root, stdin=subprocess.DEVNULL,
                                              stdout=log, stderr=subprocess.STDOUT)
        return children[role]

    def alive():
        for role, child in children.items():
            require(child.poll() is None, role + ' exited early')
        return True

    start('miniredis', [binaries / 'mini'], base)
    until(lambda: alive() and not closed(6379), 'Redis fixture')
    migrate(binary, migrations, api)
    start('api', [binary, 'api'], api)
    until(lambda: alive() and not closed(3181) and call(3181, '/health')[0] == 200, 'API health')
    require(json.loads(call(3181, '/-/live')[1]) == {'status': 'ok', 'version': version}, 'API version')
    start('sub', [binary, 'sub'], sub)
    until(lambda: alive() and not closed(3100) and b'checkedAt' in call(3100, '/-/live')[1], 'snapshot')
    marker = sql('SELECT extract(epoch FROM clock_timestamp())')
    for role in ('memberships', 'notifications', 'scheduler', 'geo'):
        opts = database.copy()
        if role == 'scheduler':
            opts['ICESLAB_STAND_REDIS_URL'] = redis
        if role == 'memberships' and sys.argv[4] == 'overlap':
            opts.update(ICESLAB_I1_OVERLAP='1', I1_PARENT_NET=os.environ['initial_net'],
                        I1_PG_PORT=os.environ['PGPORT'])
            start(role, [binaries / 'overlap.test', '-test.run=^TestMembershipOverlapWorker$',
                         '-test.v', '-test.timeout=180s'], opts)
        else:
            start(role, [binary, 'worker', role], opts)
    queues = f"""SELECT
        (SELECT count(*) FROM panel.river_queue WHERE updated_at > to_timestamp({marker})
         AND name IN ('geo_sets','inbound_sync','memberships','memberships_entry_roster','notifications'))=5
        AND (SELECT count(*) FROM panel_scheduler.river_queue WHERE updated_at > to_timestamp({marker})
         AND name IN ('scheduler','scheduler_node_health','scheduler_node_metrics'))=3"""
    until(lambda: alive() and sql(queues) == 't', 'fresh River queues', 60)
    print('PASS I1 API health and version, sub snapshot, 4 worker roles and 8 fresh queues')
    require(call(3181, '/api/users')[0] == 401, 'missing auth')
    # Public registration is blocked at the reverse proxy. Here we access the
    # private API directly, as first-admin does, so only test owner uniqueness.
    password = secrets.token_hex(24)
    for user in ('qa-admin', 'qa-second'):
        result = subprocess.run([binary, 'api', 'first-admin', user], input=(password + '\n').encode(),
                                env=api, capture_output=True, timeout=12)
        if user == 'qa-admin':
            require(result.returncode == 0, 'first admin')
        else:
            require(result.returncode > 0 and b'registration refused (HTTP 403)' in result.stdout + result.stderr,
                    'second admin not refused')
    require(sql('SELECT username FROM admin_users') == 'qa-admin', 'owner count')
    if sys.argv[4] in ('acl', 'addon', 'ten'):
        code, data, set_cookie = call(3181, '/api/auth/login',
                                      dict(username='qa-admin', password=password), 'POST',
                                      return_set_cookie=True)
    else:
        code, data = call(3181, '/api/auth/login', dict(username='qa-admin', password=password), 'POST')
    require(code == 200, 'login ' + str(code))
    print('PASS I1 single owner, second registration refused, authenticated login')
    operator = None
    if sys.argv[4] in ('acl', 'addon', 'ten'):
        cookies = SimpleCookie()
        try:
            cookies.load(set_cookie or '')
        except (CookieError, TypeError, ValueError):
            require(False, 'operator session cookie')
        require(len(cookies) == 1, 'operator session cookie')
        cookie_name, morsel = next(iter(cookies.items()))
        require(cookie_name == 'iceslab_auth' and morsel.value, 'operator session cookie')
        cookie_header = f'{cookie_name}={morsel.value}'

        def operator(method, path, payload=None):
            parsed = urlsplit(path)
            require(parsed.scheme == '' and parsed.netloc == '' and
                    (path == '/api/product-access' or path.startswith('/api/product-access/')),
                    'operator relative path')
            headers = {'Content-Type': 'application/json', 'Cookie': cookie_header, 'Origin': public}
            conn = http.client.HTTPConnection(LOCAL, 3181, timeout=5)
            try:
                conn.request(method, path, None if payload is None else json.dumps(payload), headers)
                response = conn.getresponse()
                return response.status, response.read()
            finally:
                conn.close()
    live = None
    if sys.argv[4] != 'synthetic':
        helper = runpy.run_path(str(Path(__file__).with_name('test-go-first-xray.py')))
        live = helper['Live'](root, binaries, base, start, alive, until, require,
                              sys.argv[4] in ('xray', 'sockopt', 'migration', 'usage', 'acl', 'addon', 'ten'), os.environ['initial_net'])
    try:
        exercise(root, binaries, base, start, json.loads(data)['token'], live, operator)
    finally:
        if live:
            live.close()
    alive()


def main():
    require(len(sys.argv) == 5 and sys.argv[4] in ('synthetic', 'xray', 'sockopt', 'unconfirmed', 'overlap', 'migration', 'usage', 'acl', 'addon', 'ten'), 'mode')
    require(os.geteuid() != 0 and os.environ['PGHOST'] == LOCAL and os.environ['PGPORT'].isdigit()
            and os.readlink('/proc/self/ns/net') != os.environ['initial_net']
            and [n for _, n in socket.if_nameindex()] == ['lo'], 'namespace')
    ports = [6379, 3181, 3100, 3443, 20000]
    if sys.argv[4] != 'synthetic':
        ports.extend([24443, *range(25080, 25089)])
    if sys.argv[4] == 'addon':
        ports.append(24445)
    if sys.argv[4] == 'sockopt':
        ports.extend(range(25110, 25116))
    if sys.argv[4] == 'ten':
        ports.extend(range(24450, 24460))
        ports.extend(range(25200, 25220))
    require(all(closed(port) for port in ports), 'ports occupied')
    subprocess.run(['createdb', DB], check=True, capture_output=True, timeout=10)
    require(sql("SELECT current_setting('server_version_num')::int/10000=16 AND "
                "to_regclass('public._prisma_migrations') IS NULL") == 't', 'fresh PG16')
    with tempfile.TemporaryDirectory() as folder:
        children = {}
        try:
            runtime(Path(folder), Path(sys.argv[1]), Path(sys.argv[2]), sys.argv[3], children)
        finally:
            for child in reversed(children.values()):
                stop(child)
        if sys.argv[4] == 'overlap':
            log = (Path(folder) / 'memberships.log').read_bytes().splitlines()
            require(children['memberships'].returncode == 0 and log.count(b'=== RUN   TestMembershipOverlapWorker') == 1
                    and sum(line.startswith(b'--- PASS: TestMembershipOverlapWorker ') for line in log) == 1
                    and log[-1:] == [b'PASS'], 'overlap worker exit')
        if sys.argv[4] in ('xray', 'sockopt', 'migration', 'usage', 'acl', 'addon', 'ten'):
            log = (Path(folder) / 'node.log').read_bytes().splitlines()
            require(children['node'].returncode == 0 and log.count(b'=== RUN   TestFirstInstallXrayAgent') == 1
                    and sum(line.startswith(b'--- PASS: TestFirstInstallXrayAgent ') for line in log) == 1
                    and log[-1:] == [b'PASS'], 'test agent exit')
        require(all(closed(port) for port in ports), 'listener survived cleanup')
    print('PASS I1 private runtime removed and listeners closed')


if __name__ == '__main__':
    try:
        main()
    except subprocess.CalledProcessError as error:
        print('FAIL I1 child', Path(error.cmd[0]).name, error.returncode)
        sys.exit(1)
    except RuntimeError as error:
        print('FAIL I1', error)
        sys.exit(1)
    except Exception as error:
        trace = error.__traceback__
        while trace.tb_next:
            trace = trace.tb_next
        print('FAIL I1', type(error).__name__, 'line', trace.tb_lineno)
        sys.exit(1)
