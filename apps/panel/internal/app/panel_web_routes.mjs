import { writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const db = new URL(process.env.DATABASE_URL);
if (db.hostname !== '127.0.0.1' || db.pathname !== '/iceslab_front_contract_test' ||
    new URL(process.env.REDIS_URL).hostname !== '127.0.0.1') {
  throw new Error('expected dedicated loopback stores');
}
globalThis.fetch = async () => { throw new Error('external request during route inventory'); };
const src = pathToFileURL(resolve('src')).href;
const { buildApp } = await import(src + '/app.ts');
const { prisma } = await import(src + '/prisma.ts');
const { closeRedis } = await import(src + '/lib/infra/redis.ts');
const app = await buildApp();
try {
  await app.ready();
  const routes = new Map();
  const unverified = [];
  const fragments = [];
  const tree = app.printRoutes({ commonPrefix: false });
  for (const line of tree.split('\n')) {
    const entry = line.match(/^([│ ]*)(?:├──|└──) (.*?)(?: \(([A-Z, ]+)\))?$/u);
    if (!entry) continue;
    const [, prefix, fragment, methods] = entry;
    const depth = prefix.length / 4;
    if (!Number.isInteger(depth)) throw new Error('unexpected route tree indentation');
    fragments.splice(depth, fragments.length - depth, fragment);
    const path = fragments.join('');
    if (!methods) continue;
    for (const method of methods.split(',').map(value => value.trim())) {
      if (method === 'HEAD' || method === 'OPTIONS') continue;
      const concrete = path.replace(/:[a-zA-Z_][a-zA-Z_0-9]*(?:\|:[a-zA-Z_][a-zA-Z_0-9]*)*/g, 'fixture').replaceAll('*', 'fixture');
      if (!app.hasRoute({ method, url: path }) && !app.findRoute({ method, url: concrete })) {
        unverified.push(method + ' ' + path);
      }
      routes.set(method + ' ' + path, { method, path });
    }
  }
  if (routes.size < 150) throw new Error('route inventory is incomplete');
  writeFileSync(1, JSON.stringify({ routes: [...routes.values()], unverified }) + '\n');
} finally {
  await app.close();
  await prisma.$disconnect();
  await closeRedis();
}
process.exit(0);
