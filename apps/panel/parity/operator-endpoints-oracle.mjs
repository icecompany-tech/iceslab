// Only the operator's existing GET runs, on the dedicated loopback test DB.
import {createInterface} from 'node:readline';
import {writeFileSync} from 'node:fs';
import {resolve} from 'node:path';
import {pathToFileURL} from 'node:url';

const db = new URL(process.env.DATABASE_URL);
if (db.hostname !== '127.0.0.1' || db.pathname !== '/iceslab_admissions_test' ||
    new URL(process.env.REDIS_URL).hostname !== '127.0.0.1') throw new Error('expected isolated stores');
globalThis.fetch = async () => { throw new Error('external fetch from endpoint oracle'); };
const src = pathToFileURL(resolve('src')).href;
const {buildApp} = await import(src + '/app.ts');
const {prisma} = await import(src + '/prisma.ts');
const {closeRedis} = await import(src + '/lib/infra/redis.ts');
const {bustBindingsCache} = await import(src + '/modules/subscription/subscription.bindings-cache.ts');
const {invalidateSubscriptionSettingsCache} = await import(src + '/modules/settings/settings.service.ts');
const app = await buildApp();
try {
  for await (const line of createInterface({input:process.stdin,crlfDelay:Infinity})) {
    const {url,bearer} = JSON.parse(line);
    if (!/^\/api\/users\/[\w-]+\/endpoints$/.test(url)) throw new Error('expected endpoint route');
    // SQL fixtures emulate mutations between requests. Discard the reference application's caches.
    bustBindingsCache();
    invalidateSubscriptionSettingsCache();
    const reply = await app.inject({method:'GET',url,headers:bearer ? {authorization:'Bearer '+bearer} : {}});
    writeFileSync(1,JSON.stringify({status:reply.statusCode,body:reply.json()})+'\n');
  }
} finally {
  await app.close();
  await prisma.$disconnect();
  await closeRedis();
}
process.exit(0);
