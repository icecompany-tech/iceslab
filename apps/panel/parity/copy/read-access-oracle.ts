import { readFileSync, writeFileSync } from 'node:fs';
import { assertCopy, backend, blockFetch, freezeClock, pinLocale, stubAgent } from './guard.ts';

assertCopy();
blockFetch();
pinLocale();
await stubAgent({ applied: [], roster: [], puts: [] });
freezeClock();

const { buildApp } = await import(backend + '/src/app.ts');
const { prisma } = await import(backend + '/src/prisma.ts');
const { closeRedis } = await import(backend + '/src/lib/infra/redis.ts');
const app = await buildApp();
try {
  const requests: { url: string; cookie?: string; bearer?: string }[] = JSON.parse(readFileSync(0, 'utf8'));
  const answers = [];
  for (let i = 0; i < requests.length; i++) {
    const { url, cookie, bearer } = requests[i]!;
    const headers: Record<string, string> = {};
    if (cookie) headers.cookie = 'iceslab_auth=' + cookie;
    if (bearer) headers.authorization = 'Bearer ' + bearer;
    const reply = await app.inject({
      method: 'GET', url, headers, remoteAddress: '10.22.' + (i >> 8) + '.' + (i & 255),
    });
    answers.push({
      status: reply.statusCode,
      contentType: String(reply.headers['content-type'] ?? ''),
      wireBody: reply.body,
    });
  }
  writeFileSync(1, JSON.stringify(answers));
} finally {
  await app.close();
  await prisma.$disconnect();
  await closeRedis();
}
process.exit(0);

