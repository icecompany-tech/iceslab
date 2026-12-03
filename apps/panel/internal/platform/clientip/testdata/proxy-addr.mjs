// Writes proxy-addr.json: what the old backend's libraries answer for each chain.
// Run from apps/panel-backend, which has @fastify/proxy-addr's parent installed:
//   node --input-type=module < ../panel/internal/clientip/testdata/proxy-addr.mjs
import { createRequire } from 'node:module';
import { readFileSync, writeFileSync } from 'node:fs';
import { join, dirname } from 'node:path';

const require = createRequire(join(process.cwd(), 'package.json'));
const fastifyDir = dirname(require.resolve('fastify/package.json'));
const fromFastify = createRequire(join(fastifyDir, 'package.json'));
const proxyaddr = fromFastify('@fastify/proxy-addr');

const trustProxyHops = (hops) => (hops <= 0 ? false : (_address, hop) => hop < hops);

const sockets = ['10.0.0.2', '127.0.0.1', '172.18.0.5'];
const headers = [
  '',
  '   ',
  '203.0.113.9',
  ' 203.0.113.9 ',
  '8.8.8.8, 203.0.113.9',
  '8.8.8.8,203.0.113.9',
  '1.1.1.1, 8.8.8.8, 203.0.113.9',
  '1.1.1.1, 8.8.8.8, 203.0.113.9, 10.0.0.3',
  '1.1.1.1,  ,203.0.113.9',
  ',203.0.113.9,',
  '2606:4700::1111, 203.0.113.9',
  'not-an-address, 203.0.113.9',
  '203.0.113.9, not-an-address',
];
const out = [];
for (const socket of sockets) {
  for (const xff of headers) {
    for (const hops of [0, 1, 2, 3, 4, 8]) {
      const req = { headers: xff ? { 'x-forwarded-for': xff } : {}, socket: { remoteAddress: socket } };
      const trust = trustProxyHops(hops);
      const want = trust ? proxyaddr(req, trust) : socket;
      out.push({ socket, xff, hops, want });
    }
  }
}
const here = join(process.cwd(), '..', 'panel', 'internal', 'clientip', 'testdata', 'proxy-addr.json');
writeFileSync(here, `${JSON.stringify(out, null, 1)}\n`);
console.log('cases', out.length, readFileSync(here).length);
