// Writes links.json: share links and the plain list as the old backend builds them,
// for the Go renderer to equal byte for byte (C1, slice 2).
// Run from the repository root with ICESLAB_ARCHIVE_ROOT set to the extracted
// archived build.
import { writeFileSync } from 'node:fs';
import { isAbsolute, join } from 'node:path';
import { pathToFileURL } from 'node:url';

const archiveRoot = process.env.ICESLAB_ARCHIVE_ROOT;
if (!archiveRoot || !isAbsolute(archiveRoot)) throw new Error('ICESLAB_ARCHIVE_ROOT must be an absolute extracted archived-build path');
const legacy = (path: string) => pathToFileURL(join(archiveRoot, path)).href;
const { buildVlessRealityUri, buildTrojanRealityUri } = await import(legacy('apps/panel-backend/src/core-adapters/xray/index.ts'));
const { encodePlainList, withUriRemark } = await import(legacy('apps/panel-backend/src/modules/subscription/subscription.formats.ts'));

const base = {
  uuid: '22222222-2222-4222-8222-222222222222',
  host: 'de-1.example.com',
  port: 443,
  publicKey: 'Qx8eVXr-pBk_eY',
  shortId: 'a1b2',
  sni: 'www.cloudflare.com',
  name: 'DE de-1',
};
const names = ['DE de-1', '🇩🇪 Германия · узел 1', "a&b=c?d#e/f g+h%i'(j)*k!~", ''];
const networks = ['raw', 'xhttp', 'ws', 'grpc', 'httpupgrade', 'kcp'] as const;
const layers = [undefined, 'default', 'tls', 'none'] as const;

type Case = { name: string; kind: string; opts: Record<string, unknown>; out: string };
const cases: Case[] = [];
let n = 0;
for (const network of networks) {
  for (const securityLayer of layers) {
    for (const name of names) {
      n++;
      const opts: Record<string, unknown> = {
        ...base,
        name,
        network,
        ...(securityLayer ? { securityLayer } : {}),
        ...(n % 3 === 0 ? { path: '/a b?c=d&e/ф', hostHeader: 'cdn.example.com' } : { path: '/ws' }),
        ...(n % 4 === 0 ? { alpn: ['h2', 'http/1.1'], allowInsecure: true } : {}),
        ...(n % 5 === 0 ? { serviceName: 'grpc svc' } : {}),
        ...(n % 2 === 0 ? { xhttpMode: n % 4 === 0 ? 'auto' : 'stream-up' } : {}),
        ...(n % 7 === 0 ? { fingerprint: 'firefox', flow: '' } : {}),
      };
      cases.push({ name: `vless ${n}`, kind: 'vless', opts, out: buildVlessRealityUri(opts as never) });
      const trojan = { ...opts, password: n % 6 === 0 ? 'p@ss w/rd:+' : base.uuid };
      delete (trojan as Record<string, unknown>).uuid;
      cases.push({ name: `trojan ${n}`, kind: 'trojan', opts: trojan, out: buildTrojanRealityUri(trojan as never) });
    }
  }
}

const uris = cases.slice(0, 7).map((c) => c.out).concat(['']);
const remarks = cases.slice(0, 4).map((c, i) => ({ uri: c.out, remark: names[i], out: withUriRemark(c.out, names[i]) }));
const plain = { uris, out: encodePlainList(uris) };

writeFileSync(new URL('./links.json', import.meta.url), `${JSON.stringify({ cases, remarks, plain }, null, 1)}\n`);
console.log(`cases ${cases.length}, remarks ${remarks.length}`);
