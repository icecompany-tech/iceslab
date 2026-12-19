// Test-only call to the existing full-push selection, on synthetic subscribers.
// Only the authorization portion may cross stdout. No worker or agent is started.
import { resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { writeFileSync } from 'node:fs';
import { createInterface } from 'node:readline';

const src = pathToFileURL(resolve('src')).href;
const { fetchActiveUsers } = await import(src + '/modules/inbounds/inbounds.queue.ts');
const { reachOfUsers } = await import(src + '/modules/users/user-reach.ts');
const { prisma } = await import(src + '/prisma.ts');
const { closeRedis } = await import(src + '/lib/infra/redis.ts');

try {
  for await (const nodeId of createInterface({ input: process.stdin, crlfDelay: Infinity })) {
    const users = await fetchActiveUsers();
    const reach = await reachOfUsers(null, { nodeId });
    const rows = users.map(({ id }) => ({ userId: id, inboundIds: reach.get(id)?.get(nodeId) ?? [] }));
    rows.sort((a, b) => a.userId < b.userId ? -1 : a.userId > b.userId ? 1 : 0);
    writeFileSync(1, JSON.stringify(rows) + '\n');
  }
} finally {
  await prisma.$disconnect();
  await closeRedis();
}
// Importing the queue created clients; the oracle never invokes its writer.
process.exit(0);
