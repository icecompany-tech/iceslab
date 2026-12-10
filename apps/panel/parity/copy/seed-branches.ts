// Adds to the copy one example of every row of the table in c2-core.md, through
// the services where they can still make it. What they refuse today (old forms)
// goes in by SQL and says so in the report: `how`. Prints names, never values.
import { randomBytes, randomUUID } from 'node:crypto';
import { writeFileSync } from 'node:fs';
import { assertCopy, backend, blockFetch, pinLocale, stubAgent } from './guard.ts';

assertCopy();
blockFetch();
pinLocale();
await stubAgent({ applied: [], roster: [], puts: [] });

const src = `${backend}/src`;
const { prisma } = await import(`${src}/prisma.ts`);
const { closeRedis } = await import(`${src}/lib/infra/redis.ts`);
const creds = await import(`${src}/lib/auth/credentials.ts`);
const { CreateProfileSchema, CreateBindingSchema } = await import(`${src}/modules/profiles/profiles.schemas.ts`);
const { createProfile, createBinding } = await import(`${src}/modules/profiles/profiles.service.ts`);
const { CreateHostSchema } = await import(`${src}/modules/hosts/hosts.schemas.ts`);
const { createHost } = await import(`${src}/modules/hosts/hosts.service.ts`);
const { CreateCascadeSchema } = await import(`${src}/modules/cascades/cascade.schemas.ts`);
const { createCascade } = await import(`${src}/modules/cascades/cascade.service.ts`);
const { invalidateDeadCascadeCache, findBlindTransitCascades } = await import(`${src}/modules/cascades/cascade-exclusive.ts`);
const { CreateNamedOutboundSchema } = await import(`${src}/modules/named-outbounds/named-outbounds.schemas.ts`);
const { createNamedOutbound } = await import(`${src}/modules/named-outbounds/named-outbounds.service.ts`);
const { CreateNodePolicySchema } = await import(`${src}/modules/node-policies/node-policies.schemas.ts`);
const { createPolicy } = await import(`${src}/modules/node-policies/node-policies.service.ts`);
const { CreateSquadSchema } = await import(`${src}/modules/squads/squads.schemas.ts`);
const { createSquad } = await import(`${src}/modules/squads/squads.service.ts`);
const { CreateUserSchema } = await import(`${src}/modules/users/users.schemas.ts`);
const { createUser } = await import(`${src}/modules/users/users.service.ts`);
const geoSvc = await import(`${src}/modules/geo-sets/geo-sets.service.ts`);
const { ingestGeoFile } = await import(`${src}/modules/geo-sets/geo-sets.store.ts`);
const { nodeGeoFor } = await import(`${src}/modules/geo-sets/geo-push.ts`);
const dat = await import(`${backend}/tests/helpers/geo-dat.ts`);

type How = 'service' | 'sql';
const rows: { group: string; branch: string; example: string; how: How }[] = [];
const note = (group: string, branch: string, example: string, how: How = 'service') => rows.push({ group, branch, example, how });

const nodeIds = new Map<string, string>();
const id = (name: string) => nodeIds.get(name)!;
let ipSeq = 10;

interface NodeOpts {
  ip?: boolean;
  domain?: string;
  dns?: unknown;
  status?: string;
  cores?: unknown[] | null;
  country?: string;
  warp?: unknown;
}

async function mkNode(name: string, o: NodeOpts = {}): Promise<string> {
  const host = o.ip ? `203.0.113.${ipSeq++}` : `${name}.example.test`;
  const n = await prisma.node.create({
    data: {
      name,
      address: `${host}:1337`,
      protocol: 'xray',
      status: o.status ?? 'online',
      countryCode: o.country ?? 'NL',
      heartbeatSecret: randomBytes(32),
      ...(o.domain ? { domain: o.domain } : {}),
      ...(o.dns ? { dns: o.dns } : {}),
      ...(o.cores ? { cores: { observedAt: '2026-11-06T00:00:00.000Z', cores: o.cores } } : {}),
      ...(o.warp ? { warpEnabled: true, warpAccount: o.warp } : {}),
    },
    select: { id: true },
  });
  nodeIds.set(name, n.id);
  return n.id;
}

const reality = (extra: Record<string, unknown> = {}) => {
  const k = creds.generateRealityKeyPair();
  return {
    subprotocol: 'vless',
    security: 'reality',
    network: 'raw',
    flow: 'xtls-rprx-vision',
    realityDest: 'www.cloudflare.com:443',
    realityServerNames: ['www.cloudflare.com'],
    realityShortIds: [randomBytes(4).toString('hex')],
    realityPrivateKey: k.privateKey,
    realityPublicKey: k.publicKey,
    ...extra,
  };
};
const awgConfig = (subnet: string) => {
  const k = creds.generateWireguardKeyPair();
  return { subnet, serverPrivateKey: k.privateKey, serverPublicKey: k.publicKey, obfuscation: {} };
};

async function mkProfile(name: string, protocol: string, config: unknown, extra: Record<string, unknown> = {}) {
  return createProfile(CreateProfileSchema.parse({ name, protocol, config, ...extra })) as Promise<{ id: string }>;
}
async function bind(profile: { id: string }, node: string, port: number, extra: Record<string, unknown> = {}) {
  return createBinding(CreateBindingSchema.parse({ profileId: profile.id, nodeId: id(node), port, ...extra })) as Promise<{ id: string }>;
}
async function firstHost(bindingId: string): Promise<string> {
  const h = await prisma.host.findFirstOrThrow({ where: { bindingId }, select: { id: true } });
  return h.id;
}
async function cascade(input: Record<string, unknown>) {
  // A loaded machine runs past Prisma's 5 s on the save's transaction: rolled back,
  // nothing written, so the same input again is safe.
  for (let attempt = 1; ; attempt++) {
    try {
      return (await createCascade(CreateCascadeSchema.parse(input))) as { id: string; directions: { id: string; tag: number }[] };
    } catch (err) {
      if ((err as { code?: string }).code !== 'P2028' || attempt === 5) throw err;
      const left = await prisma.cascade.findUnique({ where: { name: input['name'] as string }, select: { id: true } });
      if (left) throw new Error(`cascade ${String(input['name'])} timed out and is there after all`);
    }
  }
}

// ------------------------------------------------------------------ profiles

const pXray = await mkProfile('c2-xray-reality', 'xray', reality());
const pHy = await mkProfile('c2-hy-native', 'hysteria', { masqueradeUrl: 'https://www.bing.com/?a=1&b=2' });
const pAwg1 = await mkProfile('c2-awg-1x', 'amneziawg', awgConfig('10.77.1.0/24'));
const pAwg3 = await mkProfile('c2-awg-31', 'amneziawg', awgConfig('10.77.3.0/24'), { awgProtocol: 3 });

// ------------------------------------------------------------------ Hysteria

await mkNode('c2-hy-acme');
await bind(pHy, 'c2-hy-acme', 443);
note('Hysteria', 'родной с ACME-именем', 'c2-hy-acme');

await mkNode('c2-hy-ip', { ip: true });
await bind(pHy, 'c2-hy-ip', 443);
note('Hysteria', 'родной с панельной парой, hysteria_tls, нода по IP', 'c2-hy-ip');

const pHySb = await mkProfile('c2-hy-singbox', 'hysteria', { masqueradeUrl: 'https://www.bing.com' }, { engine: 'singbox' });
await mkNode('c2-hy-sb-ip', { ip: true });
await bind(pHySb, 'c2-hy-sb-ip', 8443);
note('Hysteria', 'на sing-box, нода по IP, без пары', 'c2-hy-sb-ip');

// ------------------------------------------------------------------ xray

await mkNode('c2-x-target');
await bind(pXray, 'c2-x-target', 443);
note('xray', 'REALITY с целью', 'c2-x-target');

const pSteal = await mkProfile('c2-xray-steal', 'xray', reality({ realityMode: 'self-steal', realityDest: '', realityServerNames: [] }));
await mkNode('c2-x-steal-dom', { domain: 'steal.example.test' });
await bind(pSteal, 'c2-x-steal-dom', 443);
note('xray', 'self-steal с доменом', 'c2-x-steal-dom');
await mkNode('c2-x-steal-nodom');
await bind(pSteal, 'c2-x-steal-nodom', 443);
note('xray', 'self-steal без домена', 'c2-x-steal-nodom');

await mkNode('c2-x-subs');
await bind(await mkProfile('c2-xray-vless-ws', 'xray', { subprotocol: 'vless', security: 'none', network: 'ws', flow: '', path: '/a<b>&c', host: 'cdn.example.test' }), 'c2-x-subs', 2080);
await bind(await mkProfile('c2-xray-trojan', 'xray', reality({ subprotocol: 'trojan', flow: '' })), 'c2-x-subs', 2443);
await bind(await mkProfile('c2-xray-vmess', 'xray', { subprotocol: 'vmess', network: 'grpc', flow: '', serviceName: 'svc' }), 'c2-x-subs', 2081);
await bind(await mkProfile('c2-xray-socks', 'xray', { subprotocol: 'socks', security: 'none', network: 'raw' }), 'c2-x-subs', 1080);
await bind(await mkProfile('c2-xray-http', 'xray', { subprotocol: 'http', security: 'none', network: 'raw' }), 'c2-x-subs', 3128);
note('xray', 'подпротоколы vless, trojan, vmess, socks, http', 'c2-x-subs');

const pXraySb = await mkProfile('c2-xray-singbox', 'xray', reality(), { engine: 'singbox' });
await mkNode('c2-x-sb');
await bind(pXraySb, 'c2-x-sb', 443);
note('xray', 'на sing-box', 'c2-x-sb');

const pNoShort = await mkProfile('c2-xray-noshort', 'xray', reality({ realityShortIds: [] }));
await mkNode('c2-x-noshort');
await bind(pNoShort, 'c2-x-noshort', 443);
note('xray', 'realityShortIds пуст', 'c2-x-noshort');

// ------------------------------------------------------------------ AmneziaWG

// A 3.1 binding needs the agent's word for it (AwgAgentTooOldError), unlike the rest.
const awg3Cores = [
  { name: 'amneziawg', engine: 'amneziawg', version: '1.0.0', installed: true, awgProtocol: 3, awgGenerations: [1, 3] },
  { name: 'xray', engine: 'xray', version: '26.3.27', installed: true },
  { name: 'singbox', engine: 'singbox', version: '1.13.14', installed: true },
];
await mkNode('c2-awg-both', { cores: awg3Cores });
await bind(pAwg1, 'c2-awg-both', 51820);
await bind(pAwg3, 'c2-awg-both', 51821);
note('AmneziaWG', '1.x и 3.1 на одной ноде, awg3_geometry', 'c2-awg-both');

await mkNode('c2-awg-two');
await bind(pAwg1, 'c2-awg-two', 51820);
const pAwg1b = await mkProfile('c2-awg-1x-second', 'amneziawg', awgConfig('10.77.2.0/24'));
await prisma.profileNodeBinding.create({
  data: { profileId: pAwg1b.id, nodeId: id('c2-awg-two'), port: 51830, transport: 'udp', enabled: true },
});
await prisma.host.create({
  data: { bindingId: (await prisma.profileNodeBinding.findFirstOrThrow({ where: { profileId: pAwg1b.id }, select: { id: true } })).id, remark: 'Default' },
});
note('AmneziaWG', 'два инбаунда одного поколения, последний по порту', 'c2-awg-two', 'sql');

// ------------------------------------------------------------------ the rest

await mkNode('c2-rest-native');
const pSs = await mkProfile('c2-ss-native', 'shadowsocks', { method: '2022-blake3-aes-256-gcm' });
await bind(pSs, 'c2-rest-native', 8388);
const pNaive = await mkProfile('c2-naive', 'naive', { hostname: 'naive.example.test', tlsEmail: 'ops@example.test' });
await bind(pNaive, 'c2-rest-native', 8444);
const pMtp = await mkProfile('c2-mtproto', 'mtproto', { domain: 'www.cloudflare.com' });
await bind(pMtp, 'c2-rest-native', 8445);
note('Остальные', 'shadowsocks родной, naive, mtproto с секретом', 'c2-rest-native');

await mkNode('c2-rest-sb');
await bind(await mkProfile('c2-ss-singbox', 'shadowsocks', { method: 'aes-256-gcm' }, { engine: 'singbox' }), 'c2-rest-sb', 8388);
await bind(await mkProfile('c2-tuic', 'tuic', { serverName: 'www.bing.com', congestionControl: 'cubic' }, { engine: 'singbox' }), 'c2-rest-sb', 8443);
await bind(await mkProfile('c2-anytls', 'anytls', { serverName: 'www.bing.com' }, { engine: 'singbox' }), 'c2-rest-sb', 8444);
await bind(await mkProfile('c2-shadowtls', 'shadowtls', { handshake: 'www.microsoft.com' }, { engine: 'singbox' }), 'c2-rest-sb', 8446);
note('Остальные', 'shadowsocks на sing-box, tuic, anytls, shadowtls', 'c2-rest-sb');

await mkNode('c2-mieru-two');
const pMieru = await mkProfile('c2-mieru-a', 'mieru', { mtu: 1400 });
await bind(pMieru, 'c2-mieru-two', 2999);
await bind(await mkProfile('c2-mieru-b', 'mieru', { mtu: 1400 }), 'c2-mieru-two', 3000);
note('Остальные', 'два mieru', 'c2-mieru-two');

await mkNode('c2-overrides');
const bOv = await bind(pXray, 'c2-overrides', 443, { overrides: { realityServerNames: ['www.microsoft.com'], realityDest: 'www.microsoft.com:443' }, publicHost: 'pub.example.test', publicPort: 8443 });
await bind(pHy, 'c2-overrides', 8443, { enabled: false });
note('Остальные', 'overrides привязки, отключённая привязка', 'c2-overrides');
void bOv;

// ------------------------------------------------------------------ node

const warpAcct = { secretKey: creds.generateWireguardKeyPair().privateKey, address: ['172.16.0.2/32'], publicKey: creds.generateWireguardKeyPair().publicKey, endpoint: 'engage.cloudflareclient.com:2408', reserved: [1, 2, 3] };
await mkNode('c2-n-warp', { warp: warpAcct });
await bind(pXray, 'c2-n-warp', 443);
note('Нода', 'WARP', 'c2-n-warp');
await mkNode('c2-n-warp-half', { warp: { address: [] } });
await bind(pXray, 'c2-n-warp-half', 443);
note('Нода', 'WARP с неполным аккаунтом', 'c2-n-warp-half');
await mkNode('c2-n-dns', { dns: { servers: [{ address: 'https://1.1.1.1/dns-query', domains: ['geosite:category-ru'] }, { address: '8.8.8.8' }], queryStrategy: 'UseIPv4' } });
await bind(pXray, 'c2-n-dns', 443);
note('Нода', 'DNS', 'c2-n-dns');
await mkNode('c2-n-domain', { domain: 'plain.example.test' });
await bind(pXray, 'c2-n-domain', 443);
note('Нода', 'домен есть, профиль не self-steal', 'c2-n-domain');
await mkNode('c2-n-disabled', { status: 'disabled' });
await bind(pXray, 'c2-n-disabled', 443);
note('Нода', 'disabled', 'c2-n-disabled');
await mkNode('c2-n-deleted');
await bind(pXray, 'c2-n-deleted', 443);
await prisma.node.update({ where: { id: id('c2-n-deleted') }, data: { deletedAt: new Date() } });
note('Нода', 'удалённая', 'c2-n-deleted', 'sql');
await mkNode('c2-n-noengine', { cores: [{ name: 'xray', version: '26.3.27', installed: true }] });
await bind(pXray, 'c2-n-noengine', 443);
note('Нода', 'отчёт без engine у ядра', 'c2-n-noengine');
await mkNode('c2-n-noreport');
await bind(pXray, 'c2-n-noreport', 443);
note('Нода', 'ещё не отчитывалась', 'c2-n-noreport');

// ------------------------------------------------------------------ geo, before what names it

const siteDat = (extra: string[] = []) =>
  dat.datFile(...['ads', 'ads-x', 'ads_x', 'adsx', 'ads1', '9ads', 'ads.x', 'реклама', 'ёлка', 'яблоко', ...extra].map((t) => dat.site(t.toUpperCase(), dat.domain(dat.ROOT, `${Buffer.from(t).toString('hex')}.example.test`, ['cn']), dat.domain(dat.FULL, `ull-.example.test`))));
const ipDat = dat.datFile(dat.geoip('RU', dat.cidr([10, 0, 0, 0], 8)), dat.geoip('NL', dat.cidr([10, 1, 0, 0], 16)));
const sites = await geoSvc.createUploadSet({ name: 'c2-sites', kind: 'geosite', filename: 'c2-sites.dat', bytes: siteDat() });
await geoSvc.createUploadSet({ name: 'c2-ips', kind: 'geoip', filename: 'c2-ips.dat', bytes: ipDat });
note('Гео', 'загрузка, geosite и geoip', 'c2-sites, c2-ips');
const urlSet = await geoSvc.createUrlSet({ name: 'c2-url', kind: 'geosite', source: { type: 'url', url: 'https://example.test/c2.dat', sha256Source: 'sidecar' } });
await ingestGeoFile(urlSet.id, { bytes: siteDat(['url-only']) });
note('Гео', 'URL', 'c2-url');
// Names and order of the rule-set files: a comparator only shows on such names.
for (const n of ['c2-a', 'c2a', 'c2-1', 'c21']) {
  await geoSvc.createUploadSet({ name: n, kind: 'geosite', filename: `${n}.dat`, bytes: siteDat() });
}

const adsPolicy = await prisma.routePolicy.create({
  data: {
    name: 'c2-rp',
    ordinal: 2,
    directDomains: ['ext:c2-url:ads', 'domain:direct.example.test'],
    blockDomains: ['ext:c2-sites:ads_x', 'ext:c2-sites:ads-x', 'ext:c2-sites:adsx', 'ext:c2-sites:ads1', 'ext:c2-sites:9ads', 'ext:c2-sites:ads.x', 'ext:c2-sites:ADS@cn', 'ext:c2-sites:Реклама', 'ext:c2-sites:ёлка', 'ext:c2-sites:яблоко', 'ext:c2-a:ads', 'ext:c2a:ads', 'ext:c2-1:ads', 'ext:c21:ads', 'ext-ip:c2-ips:ru', 'ext-ip:c2-ips:!nl', 'geoip:private'],
  },
  select: { id: true },
});
note('Политики', 'политика маршрута с гео-наборами и адресами', 'c2-rp');

// ------------------------------------------------------------------ cascades

async function pair(prefix: string, xrayPort = 443): Promise<[string, string]> {
  await mkNode(`${prefix}-in`, { country: 'RU' });
  await mkNode(`${prefix}-out`);
  await bind(pXray, `${prefix}-in`, xrayPort);
  await bind(pXray, `${prefix}-out`, xrayPort);
  return [`${prefix}-in`, `${prefix}-out`];
}
const entryPos = (n: string[], cell = 'vless', params?: unknown, entryProtocol = 'xray') => ({
  position: 0,
  nodeIds: n.map(id),
  entryProtocol,
  linkProtocol: cell,
  ...(params ? { linkParams: params } : {}),
});

const [vIn, vOut] = await pair('c2-c-vless');
const cVless = await cascade({ name: 'c2-c-vless', positions: [entryPos([vIn])], directions: [{ countryCode: 'NL', nodeIds: [id(vOut)] }] });
note('Каскад, ячейки', 'vless', 'c2-c-vless');
note('Каскад, форма', 'вход xray, длина 2', 'c2-c-vless');

const [sIn, sOut] = await pair('c2-c-ss');
await cascade({ name: 'c2-c-ss', positions: [entryPos([sIn], 'shadowsocks')], directions: [{ countryCode: 'NL', nodeIds: [id(sOut)] }] });
note('Каскад, ячейки', 'shadowsocks', 'c2-c-ss');

const [hIn, hOut] = await pair('c2-c-hy2');
await cascade({ name: 'c2-c-hy2', positions: [entryPos([hIn], 'hy2')], directions: [{ countryCode: 'NL', nodeIds: [id(hOut)] }] });
note('Каскад, ячейки', 'hy2', 'c2-c-hy2');

const [tIn, tOut] = await pair('c2-c-tuic');
await cascade({ name: 'c2-c-tuic', positions: [entryPos([tIn], 'tuic', { congestion: 'cubic' })], directions: [{ countryCode: 'NL', nodeIds: [id(tOut)] }] });
note('Каскад, ячейки', 'tuic с congestion', 'c2-c-tuic');

const [pIn, pOut] = await pair('c2-c-plain');
const cPlain = await cascade({ name: 'c2-c-plain', positions: [entryPos([pIn])], directions: [{ countryCode: 'NL', nodeIds: [id(pOut)] }] });
await prisma.$executeRawUnsafe(`UPDATE cascade_links SET config = config - 'reality' WHERE cascade_id = '${cPlain.id}'::uuid`);
note('Каскад, ячейки', 'нога vless без REALITY (A-157)', 'c2-c-plain', 'sql');

const [uIn, uOut] = await pair('c2-c-awg');
await bind(pAwg1, uIn, 51820);
await bind(pAwg1, uOut, 51820);
await cascade({ name: 'c2-c-awg', positions: [entryPos([uIn], 'vless', { underlay: 'awg' })], directions: [{ countryCode: 'NL', nodeIds: [id(uOut)] }] });
note('Каскад, ячейки', 'подложка AWG, туннели', 'c2-c-awg');

await mkNode('c2-e-hy-in', { ip: true, country: 'RU' });
await mkNode('c2-e-hy-out');
await bind(pHy, 'c2-e-hy-in', 443);
await bind(pXray, 'c2-e-hy-out', 443);
const cEntryHy = await cascade({ name: 'c2-e-hy', positions: [entryPos(['c2-e-hy-in'], 'vless', undefined, 'hysteria')], directions: [{ countryCode: 'NL', nodeIds: [id('c2-e-hy-out')] }] });
note('Каскад, форма', 'вход hysteria', 'c2-e-hy');

await mkNode('c2-e-awg-in', { country: 'RU', cores: awg3Cores });
await mkNode('c2-e-awg-out');
await bind(pAwg1, 'c2-e-awg-in', 51820);
await bind(pAwg3, 'c2-e-awg-in', 51821);
await bind(pXray, 'c2-e-awg-out', 443);
await cascade({ name: 'c2-e-awg', positions: [entryPos(['c2-e-awg-in'], 'vless', undefined, 'amneziawg')], directions: [{ countryCode: 'NL', nodeIds: [id('c2-e-awg-out')] }] });
note('Каскад, форма', 'вход amneziawg, 1.x и 3.1', 'c2-e-awg');

async function line(name: string, length: number): Promise<void> {
  const names = Array.from({ length }, (_, i) => `${name}-${i}`);
  for (const n of names) {
    await mkNode(n, { country: n.endsWith('-0') ? 'RU' : 'NL' });
    await bind(pXray, n, 443);
  }
  await cascade({
    name,
    positions: names.slice(0, -1).map((n, i) => ({
      position: i,
      nodeIds: [id(n)],
      linkProtocol: 'vless',
      ...(i === 0 ? { entryProtocol: 'xray' } : {}),
    })),
    directions: [{ countryCode: 'NL', nodeIds: [id(names.at(-1)!)] }],
  });
  note('Каскад, форма', `длина ${length}`, name);
}
await line('c2-len3', 3);
await line('c2-len4', 4);
await line('c2-len5', 5);

for (const n of ['c2-pool-in1', 'c2-pool-in2', 'c2-pool-out1', 'c2-pool-out2']) {
  await mkNode(n);
  await bind(pXray, n, 443);
}
await cascade({ name: 'c2-pool', positions: [entryPos(['c2-pool-in1', 'c2-pool-in2'])], directions: [{ countryCode: 'NL', nodeIds: [id('c2-pool-out1'), id('c2-pool-out2')] }] });
note('Каскад, форма', 'пул на входе и в направлении', 'c2-pool');

// A cascade written before the topology tables: only cascade_hops.
for (const n of ['c2-legacy-in', 'c2-legacy-out', 'c2-legbal-in', 'c2-legbal-a', 'c2-legbal-b']) {
  await mkNode(n);
  await bind(pXray, n, 443);
}
async function legacyOnly(name: string, mode: string, members: string[], withEntryCred: boolean): Promise<void> {
  const c = await prisma.cascade.create({ data: { name, mode, enabled: true }, select: { id: true } });
  for (const [i, n] of members.entries()) {
    const cred = { protocol: 'vless', port: 24000 + i, uuid: randomUUID() };
    const carries = mode === 'balancer' ? i > 0 : withEntryCred && i < members.length - 1;
    await prisma.cascadeHop.create({
      data: {
        cascadeId: c.id,
        nodeId: id(n),
        position: i,
        ...(i === 0 ? { entryProtocol: 'xray' } : {}),
        ...(i < members.length - 1 || mode === 'balancer' ? { linkProtocol: 'vless' } : {}),
        ...(carries ? { linkConfig: cred } : {}),
      },
    });
  }
}
await legacyOnly('c2-legacy', 'chain', ['c2-legacy-in', 'c2-legacy-out'], true);
note('Каскад, форма', 'только legacy-хопы, цепь', 'c2-legacy', 'sql');
await legacyOnly('c2-legbal', 'balancer', ['c2-legbal-in', 'c2-legbal-a', 'c2-legbal-b'], true);
note('Каскад, форма', 'только legacy-хопы, балансировщик', 'c2-legbal', 'sql');

const outVless = await createNamedOutbound(CreateNamedOutboundSchema.parse({
  name: 'c2-out-vless',
  type: 'vless',
  countryCode: 'DE',
  config: { server: 'up.example.test', port: 443, uuid: randomUUID(), flow: 'xtls-rprx-vision', security: 'reality', sni: 'www.bing.com', fingerprint: 'chrome', realityPublicKey: 'A'.repeat(43), realityShortId: 'abcd' },
}));
const outSocks = await createNamedOutbound(CreateNamedOutboundSchema.parse({ name: 'c2-out-socks', type: 'socks', countryCode: 'FR', config: { server: '198.51.100.9', port: 1080, username: 'u', password: 'p' } }));
await mkNode('c2-foreign-in', { country: 'RU' });
await bind(pXray, 'c2-foreign-in', 443);
await cascade({ name: 'c2-foreign', positions: [entryPos(['c2-foreign-in'])], directions: [{ countryCode: 'DE', outboundId: outVless.id }, { countryCode: 'FR', outboundId: outSocks.id }] });
note('Каскад, форма', 'направления на именованных выходах', 'c2-foreign');

for (const n of ['c2-multi-in', 'c2-multi-de', 'c2-multi-nl', 'c2-multi-us']) {
  await mkNode(n, { country: n.endsWith('-in') ? 'RU' : n.slice(-2).toUpperCase() });
  await bind(pXray, n, 443);
}
const cMulti = await cascade({
  name: 'c2-multi',
  autoProfile: true,
  hideHopsFromSub: false,
  entryPolicyId: adsPolicy.id,
  positions: [entryPos(['c2-multi-in'])],
  directions: [
    { countryCode: 'DE', nodeIds: [id('c2-multi-de')] },
    { countryCode: 'NL', nodeIds: [id('c2-multi-nl')], linkProtocol: 'shadowsocks' },
    { countryCode: 'US', nodeIds: [id('c2-multi-us')], linkProtocol: 'tuic', linkParams: { congestion: 'bbr' } },
  ],
});
note('Каскад, форма', 'несколько направлений, Auto, политика входа, разные ячейки', 'c2-multi');

for (const n of ['c2-emptydir-in', 'c2-emptydir-a', 'c2-emptydir-b']) {
  await mkNode(n);
  await bind(pXray, n, 443);
}
const cEmpty = await cascade({ name: 'c2-emptydir', positions: [entryPos(['c2-emptydir-in'])], directions: [{ countryCode: 'DE', nodeIds: [id('c2-emptydir-a')] }, { countryCode: 'NL', nodeIds: [id('c2-emptydir-b')] }] });
{
  const dirs = await prisma.cascadeDirection.findMany({ where: { cascadeId: cEmpty.id }, orderBy: { tag: 'desc' }, select: { id: true, tag: true } });
  await prisma.cascadeDirectionNode.deleteMany({ where: { directionId: dirs[0]!.id } });
  await prisma.cascadeLink.deleteMany({ where: { cascadeId: cEmpty.id, directionTag: dirs[0]!.tag } });
}
note('Каскад, форма', 'направление без нод', 'c2-emptydir', 'sql');

for (const n of ['c2-off-in', 'c2-off-out']) {
  await mkNode(n);
  await bind(pXray, n, 443);
}
await cascade({ name: 'c2-off', enabled: false, positions: [entryPos(['c2-off-in'])], directions: [{ countryCode: 'NL', nodeIds: [id('c2-off-out')] }] });
note('Каскад, форма', 'выключенный', 'c2-off');

await mkNode('c2-dead-in');
await bind(pXray, 'c2-dead-in', 443);
const cDead = await cascade({ name: 'c2-dead', enabled: false, positions: [entryPos(['c2-dead-in'])], directions: [{ countryCode: 'NL', nodeIds: [id(vOut)] }] });
await prisma.cascade.update({ where: { id: cDead.id }, data: { enabled: true } });
invalidateDeadCascadeCache();
note('Каскад, форма', 'мёртвый, нода в старшем (A-223)', 'c2-dead, держит c2-c-vless', 'sql');

for (const n of ['c2-blind-in', 'c2-blind-t', 'c2-blind-a', 'c2-blind-b']) {
  await mkNode(n);
  await bind(pXray, n, 443);
}
const cBlind = await cascade({
  name: 'c2-blind',
  positions: [entryPos(['c2-blind-in']), { position: 1, nodeIds: [id('c2-blind-t')], linkProtocol: 'vless' }],
  directions: [{ countryCode: 'DE', nodeIds: [id('c2-blind-a')] }, { countryCode: 'NL', nodeIds: [id('c2-blind-b')] }],
});
await prisma.cascadePosition.updateMany({ where: { cascadeId: cBlind.id, position: 0 }, data: { linkProtocol: 'shadowsocks' } });
if (!(await findBlindTransitCascades()).some((b: { cascadeName: string }) => b.cascadeName === 'c2-blind')) throw new Error('c2-blind is not blind');
note('Каскад, форма', 'слепой транзит (A-102)', 'c2-blind', 'sql');

// ------------------------------------------------------------------ node policies

await mkNode('c2-pol-plain');
await bind(pXray, 'c2-pol-plain', 443);
const polPlain = await createPolicy(CreateNodePolicySchema.parse({
  name: 'c2-pol-plain',
  rules: [
    { match: { domain: ['ext:c2-sites:ads', 'domain:block.example.test'], protocol: ['bittorrent'] }, action: { kind: 'block' } },
    { match: { ip: ['ext-ip:c2-ips:nl', '10.0.0.0/8'], port: '443,8000-9000', network: 'tcp' }, action: { kind: 'direct' } },
    { enabled: false, match: { domain: ['keyword:off'] }, action: { kind: 'block' } },
  ],
}));
await prisma.node.update({ where: { id: id('c2-pol-plain') }, data: { policyId: polPlain.id } });
note('Политики', 'правило с гео-набором, адреса, порты, выключенное правило', 'c2-pol-plain');

const polWarp = await createPolicy(CreateNodePolicySchema.parse({ name: 'c2-pol-warp', rules: [{ match: { domain: ['geosite:netflix'] }, action: { kind: 'warp' } }] }));
await prisma.node.update({ where: { id: id('c2-n-warp') }, data: { policyId: polWarp.id } });
note('Политики', 'правило warp', 'c2-n-warp');

const dirVless = (await prisma.cascadeDirection.findFirstOrThrow({ where: { cascadeId: cVless.id }, select: { id: true } })).id;
const polEntry = await createPolicy(CreateNodePolicySchema.parse({ name: 'c2-pol-entry', rules: [{ match: { domain: ['domain:via.example.test'] }, action: { kind: 'cascade', directionId: dirVless } }] }));
await prisma.node.update({ where: { id: id(vIn) }, data: { policyId: polEntry.id } });
note('Политики', 'политика входа, правило в направление', 'c2-c-vless-in');

const polExit = await createPolicy(CreateNodePolicySchema.parse({ name: 'c2-pol-exit', rules: [{ match: { domain: ['ext:c2-sites:adsx'], ip: ['ext-ip:c2-ips:ru'] }, action: { kind: 'block' } }] }));
await prisma.node.update({ where: { id: id('c2-multi-de') }, data: { policyId: polExit.id } });
note('Политики', 'политика ноды на выходе (E53)', 'c2-multi-de');

// A pin behind the current version, the first pin set before the file moves.
await nodeGeoFor(id('c2-pol-plain'), { pinMissing: true });
await geoSvc.replaceUploadFile(sites.id, { filename: 'c2-sites.dat', bytes: siteDat(['moved']) });
note('Гео', 'пин позади текущей версии', 'c2-pol-plain');
note('Гео', 'встроенный', 'geosite, geoip из базы и правила geosite:netflix');

// ------------------------------------------------------------------ squads and users

const bNarrow = await prisma.profileNodeBinding.findFirstOrThrow({ where: { profileId: pXray.id, nodeId: id('c2-x-target') }, select: { id: true } });
const extraHost = await createHost(CreateHostSchema.parse({ bindingId: bNarrow.id, remark: 'c2 <b>&amp; кириллица', addressOverride: 'alt.example.test', priority: 5 }));
const hostOfXray = await firstHost(bNarrow.id);
const empty = await createSquad(CreateSquadSchema.parse({ name: 'c2-no-hosts' }));
const narrow = await createSquad(CreateSquadSchema.parse({ name: 'c2-narrow', profileIds: [pXray.id], hostIds: [hostOfXray] }));
const mixed = await createSquad(CreateSquadSchema.parse({ name: 'c2-mixed', profileIds: [pXray.id, pHy.id], hostIds: [extraHost.id] }));
const dirsMulti = await prisma.cascadeDirection.findMany({ where: { cascadeId: cMulti.id }, orderBy: { tag: 'asc' }, select: { id: true } });
const dirsBlind = await prisma.cascadeDirection.findMany({ where: { cascadeId: cBlind.id }, orderBy: { tag: 'asc' }, select: { id: true } });
const legacyBal = await prisma.cascade.findUniqueOrThrow({ where: { name: 'c2-legbal' }, select: { id: true } });
// Two and more per cascade: one element has no order to lose. A cascade on hops
// has no directions, its rows name the exit nodes.
const acl = await createSquad(CreateSquadSchema.parse({
  name: 'c2-exit-acl',
  profileIds: [pXray.id],
  exitAcl: [
    { cascadeId: cMulti.id, directionIds: [dirsMulti[0]!.id, dirsMulti[1]!.id] },
    { cascadeId: cBlind.id, directionIds: dirsBlind.map((d: { id: string }) => d.id) },
    { cascadeId: legacyBal.id, exitNodeIds: [id('c2-legbal-a'), id('c2-legbal-b')] },
  ],
  policyIds: [adsPolicy.id],
}));
await createSquad(CreateSquadSchema.parse({
  name: 'c2-exit-acl-3',
  profileIds: [pXray.id],
  exitAcl: [{ cascadeId: cMulti.id, directionIds: dirsMulti.map((d: { id: string }) => d.id) }],
  policyIds: [adsPolicy.id, (await prisma.routePolicy.findFirstOrThrow({ where: { ordinal: 1 }, select: { id: true } })).id],
}));
const off = await createSquad(CreateSquadSchema.parse({ name: 'c2-cascade-off', profileIds: [pXray.id, pHy.id], exitAcl: [{ cascadeId: cEntryHy.id, directionIds: [] }, { cascadeId: cVless.id, directionIds: [] }] }));
note('Сквады', 'All', 'All');
note('Сквады', 'без хостов', 'c2-no-hosts');
note('Сквады', 'суженный', 'c2-narrow');
note('Сквады', 'смешанный A и B (P4)', 'c2-mixed');
note('Сквады', 'запрет каскада', 'c2-cascade-off');
note('Сквады', 'выходы по ACL, 2 и более на каскад, каскад на хопах, 2 политики', 'c2-exit-acl, c2-exit-acl-3');

async function mkUser(username: string, groups: { id: string }[], data?: Record<string, unknown>) {
  const u = (await createUser(CreateUserSchema.parse({ username, groupIds: groups.map((g) => g.id) }))) as { id: string };
  if (data) await prisma.user.update({ where: { id: u.id }, data });
  return u;
}
const ALL = { id: '00000000-0000-0000-0000-000000000001' };
await mkUser('c2-u-active', [ALL]);
await mkUser('c2-u-narrow', [narrow]);
await mkUser('c2-u-mixed', [mixed]);
await mkUser('c2-u-acl', [acl]);
await mkUser('c2-u-off', [off]);
await mkUser('c2-u-empty', [empty]);
await mkUser('c2-u-two', [narrow, off]);
await mkUser('c2-u-noawgkey', [ALL], { amneziawgPublicKey: '' });
note('AmneziaWG', 'юзер без ключа', 'c2-u-noawgkey', 'sql');
await mkUser('c2-u-disabled', [ALL], { status: 'disabled' });
await mkUser('c2-u-expired', [ALL], { status: 'expired', expireAt: new Date('2026-01-01T00:00:00.000Z') });
await mkUser('c2-u-limited', [ALL], { status: 'limited' });
note('Юзеры', 'все статусы', 'c2-u-active, -disabled, -expired, -limited');
await mkUser('c2-u-deleted', [ALL], { deletedAt: new Date() });
note('Юзеры', 'удалённый в окне', 'c2-u-deleted', 'sql');
// FROZEN_NOW in guard.ts: the filter is gt, so the first is out and the second in.
await mkUser('c2-u-edge-at', [ALL], { expireAt: new Date('2026-12-01T12:00:00.000Z') });
await mkUser('c2-u-edge-after', [ALL], { expireAt: new Date('2026-12-01T12:00:00.001Z') });
note('Юзеры', 'срок на границе часов', 'c2-u-edge-at, c2-u-edge-after', 'sql');
// lookupMany answers lists: a route on an empty result proves nothing about order.
await prisma.user.updateMany({ where: { username: { in: ['c2-u-active', 'c2-u-narrow', 'c2-u-two'] } }, data: { telegramId: 7770001n, email: 'c2-same@example.test', tag: 'c2-tag' } });
await prisma.$executeRawUnsafe(`
  INSERT INTO node_user_usage_history (user_id, node_id, date, bytes_in, bytes_out)
  SELECT u.id, n.id, d::date, 1000 + row_number() over (), 2000
  FROM users u, nodes n, (VALUES ('2026-11-01'), ('2026-11-02')) AS v(d)
  WHERE u.username = 'c2-u-active' AND n.name IN ('c2-x-target', 'c2-hy-acme', 'c2-awg-both')`);
note('Юзеры', 'несколько с одним telegram и email, тег, история по нодам', 'c2-u-active, c2-u-narrow, c2-u-two', 'sql');

// ------------------------------------------------------------------ names and numbers

await mkNode('c2-names');
const pCyr = await mkProfile('c2-names-cyr', 'xray', reality());
const pHtml = await mkProfile('c2-names-html', 'hysteria', { masqueradeUrl: 'https://www.bing.com' });
await bind(pCyr, 'c2-names', 443);
const bHtml = await bind(pHtml, 'c2-names', 8443);
await prisma.profile.update({ where: { id: pCyr.id }, data: { name: 'c2-Профиль_Кириллица-1', description: 'описание <b>&' } });
await prisma.profile.update({ where: { id: pHtml.id }, data: { name: 'c2-<a>&b' } });
note('Имена', 'кириллица, регистр, - и _, символы < > &', 'c2-names', 'sql');
await prisma.$executeRawUnsafe(`UPDATE profile_node_bindings SET overrides = '{"brutalUpMbps": 100.5, "brutalDownMbps": 1e21, "x": 12345678901234567890}'::jsonb WHERE id = '${bHtml.id}'::uuid`);
note('Имена', 'числа дробные и большие в конфиге', 'c2-names', 'sql');

// ------------------------------------------------------------------ report

const noExample = rows.filter((r) => !r.example);
writeFileSync(process.argv[2]!, JSON.stringify({ rows, nodeIds: Object.fromEntries(nodeIds) }, null, 2));
const live = await prisma.node.count({ where: { deletedAt: null } });
console.log(`seeded: ${rows.length} rows, ${rows.filter((r) => r.how === 'sql').length} by SQL, ${nodeIds.size} new nodes, ${live} live nodes, without example ${noExample.length}`);
await prisma.$disconnect();
await closeRedis();
process.exit(0);
