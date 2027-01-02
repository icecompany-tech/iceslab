// Invoked by TestRegionsAccessParity with a disposable fixture environment.
// Resolve the production modules and tsx from the specified backend checkout.
import { readFileSync, writeFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const src = pathToFileURL(resolve('src')).href;
const { prisma } = await import(src + '/prisma.ts');
const [session] = await prisma.$queryRaw`SELECT current_setting('TimeZone') AS zone`;
if (session?.zone !== 'UTC' && session?.zone !== 'Etc/UTC') {
  await prisma.$disconnect();
  process.exit(78);
}
const { buildApp } = await import(src + '/app.ts');
const { closeRedis } = await import(src + '/lib/infra/redis.ts');
const app = await buildApp();
try {
  const requests = JSON.parse(readFileSync(0, 'utf8'));
  const answers = [];
  for (const { method, bearer } of requests) {
    const reply = await app.inject({
      method, url: '/api/regions',
      headers: bearer ? { authorization: 'Bearer ' + bearer } : {},
    });
    answers.push({ status: reply.statusCode, body: reply.body ? reply.json() : null });
  }
  writeFileSync(1, JSON.stringify(answers));
} finally {
  await app.close();
  await prisma.$disconnect();
  await closeRedis();
}
// Queue clients are imported by buildApp; this oracle never starts a worker.
process.exit(0);
