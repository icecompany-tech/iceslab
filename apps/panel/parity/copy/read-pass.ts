// First step of slice 1: every GET of the core against the copy through the panel's
// own buildApp(), no port and no workers, at one frozen instant. Twice as they are,
// then with the rows reversed on disk and moved at random. Says which routes answer
// differently and whether only the order of a list moved. Prints routes, counts and
// field paths, never values: the answers hold keys and credentials.
import { randomUUID } from 'node:crypto';
import { mkdirSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { assertCopy, backend, blockFetch, freezeClock, pinLocale, stubAgent } from './guard.ts';

process.env['NODE_ENV'] = 'test'; // no security gate, rate limit in memory (app.ts:287, :308)
assertCopy();
blockFetch();
pinLocale();
const outDir = process.argv[2]!;
const single = process.argv.slice(3).includes('--single');
mkdirSync(outDir, { recursive: true });
await stubAgent({ applied: [], roster: [], puts: [] });
freezeClock();

const src = `${backend}/src`;
const { buildApp } = await import(`${src}/app.ts`);
const { prisma } = await import(`${src}/prisma.ts`);
const { closeRedis } = await import(`${src}/lib/infra/redis.ts`);
const { canonicalJson } = await import(`${src}/modules/inbounds/render-drift.ts`);

// The Prisma adapter interprets timestamptz text as UTC. Pin the synthetic
// PostgreSQL database's session default to UTC before capturing the oracle.
const [dbClock] = await prisma.$queryRaw<{ zone: string }[]>`SELECT current_setting('TimeZone') AS zone`;
if (dbClock?.zone !== 'UTC' && dbClock?.zone !== 'Etc/UTC') {
  throw new Error('Set the isolated parity database TimeZone to UTC before generating answers');
}

const app = await buildApp();
await app.ready();
const admin = await prisma.adminUser.findFirstOrThrow({ where: { deletedAt: null }, select: { id: true } });
const token: string = app.jwt.sign({ sub: admin.id, jti: randomUUID(), iatMs: Date.now() });

type Req = { route: string; url: string };
const reqs: Req[] = [];
const add = (route: string, url: string) => reqs.push({ route, url });
const ids = (rows: { id: string }[]) => rows.map((r) => r.id);

// ------------------------------------------------------------------ the list

const seeded = await prisma.user.findMany({
  where: { username: { startsWith: 'c2-u-' } },
  select: { id: true, username: true, email: true, telegramId: true, subscriptionToken: true },
});
const base = await prisma.user.findMany({
  where: { deletedAt: null, NOT: { username: { startsWith: 'c2-u-' } } },
  orderBy: { id: 'asc' },
  take: 20,
  select: { id: true, username: true, email: true, telegramId: true, subscriptionToken: true },
});
const withTg = await prisma.user.findMany({ where: { telegramId: { not: null } }, orderBy: { id: 'asc' }, take: 5, select: { telegramId: true } });
const withMail = await prisma.user.findMany({ where: { email: { not: null } }, orderBy: { id: 'asc' }, take: 5, select: { email: true } });
const squads = await prisma.group.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const profiles = await prisma.profile.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const bindings = await prisma.profileNodeBinding.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const hosts = await prisma.host.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const nodes = await prisma.node.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const cascades = await prisma.cascade.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const policies = await prisma.nodePolicy.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const outbounds = await prisma.namedOutbound.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const geoSets = await prisma.geoSet.findMany({ orderBy: { id: 'asc' }, select: { id: true } });
const NONE = '00000000-0000-4000-8000-000000000000';

const U = '/api/users';
for (const q of ['', '?limit=500', '?page=2', '?page=1000', '?search=c2', '?status=active', '?status=disabled', '?status=expired', '?status=limited', '?routingPreset=any', '?routingPreset=none', ...squads.map((s) => `?groupId=${s.id}`)]) add('GET /api/users', U + q);
for (const suffix of [
  'search=', 'search=first&search=second', 'search=%25', 'search=_',
  'online=online', 'online=offline', 'online=never', 'status=active&status=disabled',
  'limit=0x10',
]) add('GET /api/users', U + '?' + suffix);
add('GET /api/users/tags', `${U}/tags`);
for (const u of [...seeded, ...base]) {
  add('GET /api/users/:id', `${U}/${u.id}`);
  add('GET /api/users/:id/delivery', `${U}/${u.id}/delivery`);
  add('GET /api/users/:id/usage', `${U}/${u.id}/usage`);
  add('GET /api/users/:id/usage', `${U}/${u.id}/usage?byNode=true`);
  add('GET /api/users/:id/endpoints', `${U}/${u.id}/endpoints`);
  add('GET /api/users/by-username/:username', `${U}/by-username/${encodeURIComponent(u.username)}`);
  add('GET /api/users/by-subscription-token/:token', `${U}/by-subscription-token/${u.subscriptionToken}`);
}
for (const u of withTg) add('GET /api/users/by-telegram-id/:telegramId', `${U}/by-telegram-id/${u.telegramId}`);
add('GET /api/users/by-telegram-id/:telegramId', `${U}/by-telegram-id/1`);
for (const u of withMail) add('GET /api/users/by-email/:email', `${U}/by-email/${encodeURIComponent(u.email!)}`);
add('GET /api/users/by-email/:email', `${U}/by-email/none%40example.test`);
for (const labelLength of [50, 51]) {
  const email = 'a'.repeat(44) + '@' + 'b'.repeat(labelLength) + '.test';
  add('GET /api/users/by-email/:email', `${U}/by-email/${encodeURIComponent(email)}`);
}
add('GET /api/users/:id', `${U}/${NONE}`);

add('GET /api/regions', '/api/regions');

add('GET /api/squads', '/api/squads');
for (const id of ids(squads)) add('GET /api/squads/:id', `/api/squads/${id}`);

const uppercaseMissing = '00000000-0000-4000-8000-ABCDEF000000';
add('GET /api/users/:id', U + '/' + uppercaseMissing);
for (const suffix of ['byNode=true&byNode=false', 'start=invalid&end=invalid', 'start=2026-01-02&end=2026-01-01']) {
  add('GET /api/users/:id/usage', U + '/' + (seeded[0]?.id ?? NONE) + '/usage?' + suffix);
}
add('GET /api/squads/:id', '/api/squads/' + uppercaseMissing);
for (const tail of ['', '/freshness']) {
  add('GET /api/hosts/:id' + tail, '/api/hosts/' + uppercaseMissing + tail);
}
for (const suffix of ['bindingId=', 'bindingId=&profileId=&nodeId=', `profileId=${NONE}&profileId=${NONE}`, 'nodeId=%ZZ']) {
  add('GET /api/hosts', '/api/hosts?' + suffix);
}
for (const tail of ['', '/key-impact', '/host-fields', '/formats']) {
  add('GET /api/profiles/:id' + tail, `/api/profiles/${uppercaseMissing}${tail}`);
}
add('GET /api/bindings/:id', `/api/bindings/${uppercaseMissing}`);
for (const tail of ['', '/chain-secret', '/conn-log']) {
  add('GET /api/nodes/:id' + tail, `/api/nodes/${uppercaseMissing}${tail}`);
}

add('GET /api/profiles', '/api/profiles');
add('GET /api/profiles', '/api/profiles?protocol=xray');
for (const suffix of ['protocol=', 'protocol=xray&protocol=xray', 'protocol=xray;', 'protocol=%78ray']) {
  add('GET /api/profiles', '/api/profiles?' + suffix);
}
for (const suffix of ['securityLayer=', 'securityLayer=tls&securityLayer=tls']) {
  add('GET /api/profiles/:id/formats', `/api/profiles/${NONE}/formats?${suffix}`);
}
for (const id of ids(profiles)) {
  add('GET /api/profiles/:id', `/api/profiles/${id}`);
  add('GET /api/profiles/:id/key-impact', `/api/profiles/${id}/key-impact`);
  add('GET /api/profiles/:id/host-fields', `/api/profiles/${id}/host-fields`);
  add('GET /api/profiles/:id/formats', `/api/profiles/${id}/formats`);
  add('GET /api/bindings', `/api/bindings?profileId=${id}`);
  add('GET /api/hosts', `/api/hosts?profileId=${id}`);
}
add('GET /api/bindings', '/api/bindings');
for (const suffix of ['nodeId=', 'profileId=&nodeId=', `nodeId=${NONE}&nodeId=${NONE}`]) {
  add('GET /api/bindings', '/api/bindings?' + suffix);
}
for (const suffix of ['', '?nodeId=', `?nodeId=${NONE}&nodeId=${NONE}`]) {
  add('GET /api/bindings/next-free-port', '/api/bindings/next-free-port' + suffix);
}
for (const id of ids(bindings)) {
  add('GET /api/bindings/:id', `/api/bindings/${id}`);
  add('GET /api/hosts', `/api/hosts?bindingId=${id}`);
}

add('GET /api/hosts', '/api/hosts');
for (const id of ids(hosts)) {
  add('GET /api/hosts/:id', `/api/hosts/${id}`);
  add('GET /api/hosts/:id/freshness', `/api/hosts/${id}/freshness`);
}

for (const q of ['', '?limit=100', '?limit=100&page=2', '?status=online', '?status=unreachable', '?status=', '?status=online;', '?status=%ZZ', '?status=online&status=offline']) add('GET /api/nodes', `/api/nodes${q}`);
for (const id of ids(nodes)) {
  add('GET /api/nodes/:id', `/api/nodes/${id}`);
  add('GET /api/nodes/:id/policy-drawing', `/api/nodes/${id}/policy-drawing`);
  add('GET /api/nodes/:id/sync-status', `/api/nodes/${id}/sync-status`);
  add('GET /api/nodes/:id/chain-secret', `/api/nodes/${id}/chain-secret`);
  add('GET /api/nodes/:id/conn-log', `/api/nodes/${id}/conn-log`);
  add('GET /api/nodes/:id/exposure', `/api/nodes/${id}/exposure`);
  add('GET /api/bindings', `/api/bindings?nodeId=${id}`);
  add('GET /api/bindings/next-free-port', `/api/bindings/next-free-port?nodeId=${id}`);
  add('GET /api/hosts', `/api/hosts?nodeId=${id}`);
}

// Probe the signed and unsigned 32-bit boundaries and the JS safe-integer
// boundary, including requested limits validated by the ordinary routes.
for (const resource of ['users', 'nodes']) {
  for (const [page, limit] of [
    [2147483649, 1],
    [4294967296, 1],
    [4294967297, 1],
    [Number.MAX_SAFE_INTEGER, 100],
    [Number.MAX_SAFE_INTEGER, 500],
  ]) add('GET /api/' + resource, `/api/${resource}?page=${page}&limit=${limit}`);
}

// Capture both rejected UUIDs and the exact casing echoed for a missing UUID.
for (const id of ['invalid-id', 'FFFFFFFF-FFFF-4FFF-AFFF-FFFFFFFFFFFF']) {
  add('GET /api/named-outbounds/:id', `/api/named-outbounds/${id}`);
  add('GET /api/geo-sets/:id', `/api/geo-sets/${id}`);
  add('GET /api/geo-sets/:id/tags', `/api/geo-sets/${id}/tags`);
  add('GET /api/geo-sets/:id/rollout-plan', `/api/geo-sets/${id}/rollout-plan`);
  add('GET /api/cascades/:id', `/api/cascades/${id}`);
  add('GET /api/cascades/:id/status', `/api/cascades/${id}/status`);
  add('GET /api/node-policies/:id', `/api/node-policies/${id}`);
}
add('GET /api/cascades', '/api/cascades');
for (const id of ids(cascades)) {
  add('GET /api/cascades/:id', `/api/cascades/${id}`);
  add('GET /api/cascades/:id/status', `/api/cascades/${id}/status`);
}
add('GET /api/node-policies', '/api/node-policies');
for (const id of ids(policies)) add('GET /api/node-policies/:id', `/api/node-policies/${id}`);
add('GET /api/named-outbounds', '/api/named-outbounds');
for (const id of ids(outbounds)) add('GET /api/named-outbounds/:id', `/api/named-outbounds/${id}`);
add('GET /api/route-policies', '/api/route-policies');
add('GET /api/routing-presets', '/api/routing-presets');
add('GET /api/geo-sets', '/api/geo-sets');
for (const id of ids(geoSets)) {
  add('GET /api/geo-sets/:id', `/api/geo-sets/${id}`);
  add('GET /api/geo-sets/:id/tags', `/api/geo-sets/${id}/tags`);
  for (const query of ['?q=a', '?q=%20A%20&limit=1', '?q=a&q=b', '?limit=', '?limit=1&limit=2', '?limit=2001']) {
    add('GET /api/geo-sets/:id/tags', `/api/geo-sets/${id}/tags${query}`);
  }
  add('GET /api/geo-sets/:id/rollout-plan', `/api/geo-sets/${id}/rollout-plan`);
}

// A malformed id and an id of nothing, on every route that takes one: refusals are
// answers too, and each has its own shape.
const templates = new Set(reqs.map((r) => r.route).filter((r) => r.includes(':id')));
for (const route of templates) {
  const path = route.replace('GET ', '');
  add(route, path.replace(':id', 'not-a-uuid'));
  add(route, path.replace(':id', NONE));
}

// ------------------------------------------------------------------ one run

interface Answer {
  status: number;
  contentType: string;
  wireBody: string;
  body: unknown;
}

let ipSeq = 0;
async function run(): Promise<Answer[]> {
  const out: Answer[] = [];
  for (const r of reqs) {
    ipSeq++;
    const res = await app.inject({
      method: 'GET',
      url: r.url,
      headers: { authorization: `Bearer ${token}` },
      // A new address per request: the global limit is 100 a minute by address,
      // and with the clock frozen its window never ends.
      remoteAddress: `10.${(ipSeq >> 16) & 255}.${(ipSeq >> 8) & 255}.${ipSeq & 255}`,
    });
    let body: unknown = res.body;
    try {
      body = JSON.parse(res.body);
    } catch {
      // left as text
    }
    out.push({
      status: res.statusCode,
      contentType: String(res.headers['content-type'] ?? ''),
      wireBody: res.body,
      body,
    });
  }
  return out;
}

const sortDeep = (v: unknown): unknown => {
  if (Array.isArray(v)) return v.map(sortDeep).map((x) => [canonicalJson(x), x] as const).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)).map(([, x]) => x);
  if (v !== null && typeof v === 'object') return Object.fromEntries(Object.entries(v as object).map(([k, x]) => [k, sortDeep(x)]));
  return v;
};
const norm = (p: string) => p.replace(/\[\d+\]/g, '[]').replace(/[0-9a-f]{8}-[0-9a-f-]{27}/g, '<id>');

/** The paths of arrays whose order differs, deepest first found: where to sort. */
function orderPaths(a: unknown, b: unknown, path: string, out: Set<string>): void {
  if (Array.isArray(a) && Array.isArray(b)) {
    if (canonicalJson(a) === canonicalJson(b)) return;
    if (a.length === b.length && canonicalJson(sortDeep(a)) === canonicalJson(sortDeep(b))) {
      // Is it this array's own order, or only something inside its elements?
      const own = a.map((x) => canonicalJson(sortDeep(x))).join('\n') !== b.map((x) => canonicalJson(sortDeep(x))).join('\n');
      if (own) out.add(norm(path));
    }
    if (a.length === b.length) a.forEach((x, i) => orderPaths(x, b[i], `${path}[${i}]`, out));
    return;
  }
  if (a !== null && b !== null && typeof a === 'object' && typeof b === 'object') {
    for (const k of Object.keys(a as object)) orderPaths((a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k], `${path}.${k}`, out);
  }
}

/** Paths whose values differ once order is out of it. */
function valuePaths(a: unknown, b: unknown, path: string, out: Set<string>): void {
  if (Array.isArray(a) && Array.isArray(b) && a.length === b.length) {
    a.forEach((x, i) => valuePaths(x, b[i], `${path}[${i}]`, out));
    return;
  }
  if (a !== null && b !== null && typeof a === 'object' && typeof b === 'object' && !Array.isArray(a) && !Array.isArray(b)) {
    for (const k of new Set([...Object.keys(a as object), ...Object.keys(b as object)])) valuePaths((a as Record<string, unknown>)[k], (b as Record<string, unknown>)[k], `${path}.${k}`, out);
    return;
  }
  if (canonicalJson(a) !== canonicalJson(b)) out.add(norm(path));
}

interface RouteStat {
  requests: number;
  statuses: Record<string, number>;
  differ: Record<string, { order: number; value: number }>;
  orderPaths: Set<string>;
  valuePaths: Set<string>;
}
const stats = new Map<string, RouteStat>();
for (const r of reqs) {
  const s = stats.get(r.route) ?? { requests: 0, statuses: {}, differ: {}, orderPaths: new Set<string>(), valuePaths: new Set<string>() };
  s.requests++;
  stats.set(r.route, s);
}

function compare(label: string, a: Answer[], b: Answer[]): void {
  let order = 0;
  let value = 0;
  reqs.forEach((r, i) => {
    const s = stats.get(r.route)!;
    const x = a[i]!;
    const y = b[i]!;
    if (x.status === y.status && canonicalJson(x.body) === canonicalJson(y.body)) return;
    s.differ[label] ??= { order: 0, value: 0 };
    if (x.status === y.status && canonicalJson(sortDeep(x.body)) === canonicalJson(sortDeep(y.body))) {
      s.differ[label].order++;
      order++;
      orderPaths(x.body, y.body, 'body', s.orderPaths);
    } else {
      s.differ[label].value++;
      value++;
      valuePaths(sortDeep(x.body), sortDeep(y.body), 'body', s.valuePaths);
    }
  });
  console.log(`${label}: ${reqs.length} requests, order only ${order}, value ${value}`);
}

const TABLES = ['users', 'user_traffic', 'amneziawg_peers', 'groups', 'group_members', 'group_profiles', 'group_hosts', 'group_cascade_exits', 'group_cascades_off', 'group_route_policies', 'profiles', 'profile_node_bindings', 'hosts', 'nodes', 'node_usage_history', 'node_user_usage_history', 'cascades', 'cascade_hops', 'cascade_positions', 'cascade_position_nodes', 'cascade_directions', 'cascade_direction_nodes', 'cascade_links', 'cascade_tunnels', 'node_policies', 'node_policy_rules', 'named_outbounds', 'route_policies', 'routing_presets', 'geo_sets', 'geo_set_versions', 'node_geo_pins', 'admin_users', 'regions'];
const list = TABLES.map((t) => `'${t}'`).join(',');

// Row by row from the last, each new version goes to the table's end: the scan
// then meets them in the opposite order. No trigger writes, updated_at is the client's.
const reverseRows = () => prisma.$executeRawUnsafe(`
  DO $$
  DECLARE t text; col text; r record;
  BEGIN
    FOREACH t IN ARRAY ARRAY[${list}] LOOP
      SELECT column_name INTO col FROM information_schema.columns WHERE table_schema = 'public' AND table_name = t ORDER BY ordinal_position LIMIT 1;
      FOR r IN EXECUTE format('SELECT ctid AS c FROM public.%I ORDER BY ctid DESC', t) LOOP
        EXECUTE format('UPDATE public.%I SET %I = %I WHERE ctid = $1', t, col, col) USING r.c;
      END LOOP;
    END LOOP;
  END $$`);
const scatterRows = () => prisma.$executeRawUnsafe(`
  DO $$
  DECLARE t text; col text;
  BEGIN
    FOREACH t IN ARRAY ARRAY[${list}] LOOP
      SELECT column_name INTO col FROM information_schema.columns WHERE table_schema = 'public' AND table_name = t ORDER BY ordinal_position LIMIT 1;
      FOR i IN 1..3 LOOP
        EXECUTE format('UPDATE public.%I SET %I = %I WHERE random() < 0.5', t, col, col);
      END LOOP;
    END LOOP;
  END $$`);

// ------------------------------------------------------------------ the runs

const t0 = process.hrtime.bigint();
const secs = () => Math.round(Number(process.hrtime.bigint() - t0) / 1e9);
console.log(`requests: ${reqs.length} on ${stats.size} routes`);
await run(); // what /endpoints writes on its first call
console.log(`settled, ${secs()} s`);
const a = await run();
reqs.forEach((r, i) => {
  const s = stats.get(r.route)!;
  const k = String(a[i]!.status);
  s.statuses[k] = (s.statuses[k] ?? 0) + 1;
});
// Which shapes of the agent's reply the parsing met, and that the ACL lists are long enough.
const tally: Record<string, number> = {};
const count = (k: string) => (tally[k] = (tally[k] ?? 0) + 1);
reqs.forEach((r, i) => {
  const x = a[i]!;
  const body = x.body as Record<string, any>; // eslint-disable-line @typescript-eslint/no-explicit-any
  if (r.route === 'GET /api/nodes/:id/conn-log') {
    count(`conn-log ${x.status}${x.status === 200 ? ` present=${body['present']}` : ` ${body['error'] ?? ''}`}`);
  }
  if (r.route === 'GET /api/nodes/:id/exposure') {
    count(`exposure checked=${body['checked']} managed=${body['managed']} extras=${body['extras'] ? (body['extras'].length > 0 ? '1+' : '0') : '-'}`);
  }
  if (r.route === 'GET /api/squads/:id') {
    for (const e of body['exitAcl'] ?? []) {
      count(`exitAcl directionIds=${e.directionIds?.length ?? 0} exitNodeIds=${e.exitNodeIds?.length ?? 0}`);
    }
  }
});
console.log(`shapes met: ${JSON.stringify(tally)}`);
const b = await run();
compare('as they are', a, b);
console.log(`${secs()} s`);
let e = b;
if (!single) {
  await reverseRows();
  const c = await run();
  compare('reversed on disk', a, c);
  console.log(`${secs()} s`);
  await scatterRows();
  const d = await run();
  compare('scattered', a, d);
  console.log(`${secs()} s`);
  await reverseRows();
  e = await run();
  compare('reversed again', a, e);
  console.log(`${secs()} s`);
}

const rows = [...stats].map(([route, s]) => ({
  route,
  requests: s.requests,
  statuses: s.statuses,
  differ: s.differ,
  orderPaths: [...s.orderPaths].sort(),
  valuePaths: [...s.valuePaths].sort(),
}));
writeFileSync(join(outDir, 'read-pass.json'), JSON.stringify(rows, null, 1));
// Preserve the transmitted bytes for Go. The parsed body above is used for
// the Fastify-only order diagnostics. The capture may contain keys.
writeFileSync(join(outDir, 'answers.json'), JSON.stringify(reqs.map((r, i) => {
  const { status, contentType, wireBody } = e[i]!;
  return { route: r.route, url: r.url, status, contentType, wireBody };
})));
for (const r of rows) {
  const d2 = Object.entries(r.differ).map(([k, v]) => `${k} o${v.order} v${v.value}`).join('; ');
  console.log(`${r.route} | n=${r.requests} | ${JSON.stringify(r.statuses)} | ${d2 || 'stable'}${r.orderPaths.length ? ` | order: ${r.orderPaths.slice(0, 8).join(' ')}` : ''}${r.valuePaths.length ? ` | value: ${r.valuePaths.slice(0, 8).join(' ')}` : ''}`);
}
await app.close();
await prisma.$disconnect();
await closeRedis();
process.exit(0);
