import type { FastifyInstance } from 'fastify';
import { z } from 'zod';
import { Prisma } from '../../generated/prisma/client.js';
import { config } from '../../config.js';
import { prisma } from '../../prisma.js';
import { requireAuth } from '../auth/auth.hook.js';
import { CLIENT_PATTERNS } from './clients.js';
import { getHostFreshness } from '../hosts/hosts.freshness.js';

const query = z.object({
  search: z.string().trim().max(160).default(''),
  offset: z.coerce.number().int().min(0).max(1_000_000).default(0),
  limit: z.coerce.number().int().min(1).max(100).default(50),
});
const deviceQuery = query.extend({ atLimit: z.enum(['true', 'false']).default('false') });
const requestQuery = query.extend({ days: z.coerce.number().int().min(1).max(90).default(7), client:z.string().max(64).optional(), hostId:z.uuid().optional() });

interface DeviceRow {
  id:string; userId:string; username:string; hwid:string; label:string|null; client:string|null;
  firstSeenAt:Date; lastSeenAt:Date; used:number; cap:number|null;
}
interface FetchRow {
  id:string; username:string; at:Date; client:string; userAgent:string|null; format:string|null; address:string|null;
}

async function devices(input: z.infer<typeof deviceQuery>) {
  const source = Prisma.sql`WITH inventory AS (
    SELECT d.id, d.user_id AS "userId", u.username, d.hwid, d.label, d.client_family AS client,
      d.first_seen_at AS "firstSeenAt", d.last_seen_at AS "lastSeenAt",
      COUNT(*) OVER (PARTITION BY d.user_id)::int AS used,
      NULLIF(LEAST(COALESCE(u.hwid_device_limit, (
        SELECT MAX(g.hwid_device_limit) FROM group_members gm JOIN groups g ON g.id=gm.group_id
        WHERE gm.user_id=u.id AND g.hwid_device_limit>0
      ), 0), ${config.HWID_MAX_DEVICES_PER_USER}::int), 0)::int AS cap
    FROM hwid_user_devices d JOIN users u ON u.id=d.user_id WHERE u.deleted_at IS NULL
  ), filtered AS (SELECT * FROM inventory WHERE
    (${input.atLimit !== 'true'} OR used>=cap) AND
    strpos(lower(concat_ws(' ',username,label,hwid,client)),lower(${input.search}::text))>0)`;
  const [rows, [counts]] = await prisma.$transaction([
    prisma.$queryRaw<DeviceRow[]>(Prisma.sql`${source} SELECT * FROM filtered ORDER BY "lastSeenAt" DESC,id LIMIT ${input.limit} OFFSET ${input.offset}`),
    prisma.$queryRaw<{ total: number; users: number; atLimit: number; sizes: number[] }[]>(Prisma.sql`${source},
      matched_users AS (
        SELECT "userId", used, cap, COUNT(*) AS matches FROM filtered GROUP BY "userId", used, cap
      )
      SELECT COALESCE(SUM(matches), 0)::int AS total, COUNT(*)::int AS users,
        COUNT(*) FILTER (WHERE used >= cap)::int AS "atLimit",
        ARRAY[COUNT(*) FILTER (WHERE used=1), COUNT(*) FILTER (WHERE used=2),
          COUNT(*) FILTER (WHERE used=3), COUNT(*) FILTER (WHERE used=4),
          COUNT(*) FILTER (WHERE used>=5)]::int[] AS sizes
      FROM matched_users`),
  ], {isolationLevel:'RepeatableRead'});
  const { sizes, ...summary } = counts;
  const distribution = ['1', '2', '3', '4', '5+'].map((bucket, index) => ({ bucket, users: sizes[index] }));
  return { rows, ...summary, distribution };
}

// Apply the same ordered family rules to old and new observations. PostgreSQL's
// word-boundary spelling differs from JavaScript's, used in classifyClient.
const clientName = Prisma.sql`CASE WHEN r.user_agent IS NULL OR r.user_agent ~ '^[[:space:]]*$' THEN 'Unknown'
  ${Prisma.join(CLIENT_PATTERNS.map(([pattern, name]) => Prisma.sql`WHEN r.user_agent ~* ${pattern.source.replaceAll('\\b','\\y')} THEN ${name}::text`), ' ')}
  ELSE 'Other' END`;

async function fetches(input: z.infer<typeof requestQuery>) {
  const since = new Date(Date.now() - input.days * 86_400_000);
  const host = input.hostId ? await getHostFreshness(input.hostId) : null;
  if (input.hostId && !host) return null;
  const audience = input.hostId ? Prisma.sql`AND u.status='active' AND EXISTS (
    SELECT 1 FROM hosts h JOIN profile_node_bindings b ON b.id=h.binding_id
    JOIN group_profiles gp ON gp.profile_id=b.profile_id JOIN group_members gm ON gm.group_id=gp.group_id AND gm.user_id=u.id
    WHERE h.id=${input.hostId}::uuid AND (NOT EXISTS (SELECT 1 FROM group_hosts x WHERE x.group_id=gp.group_id)
      OR EXISTS (SELECT 1 FROM group_hosts y WHERE y.group_id=gp.group_id AND y.host_id=h.id)))` : Prisma.empty;
  const source = Prisma.sql`WITH history AS (SELECT r.id, r.user_id, r.requested_at AS at, r.user_agent AS "userAgent", r.format, r.request_ip AS address,
    u.username, ${clientName} AS client FROM subscription_request_history r JOIN users u ON u.id=r.user_id
    WHERE u.deleted_at IS NULL AND r.requested_at>=${since} ${audience}), filtered AS (SELECT * FROM history
    WHERE (${input.client ?? ''}::text='' OR client=${input.client ?? ''}) AND
    strpos(lower(concat_ws(' ',username,client,format,"userAgent",address)),lower(${input.search}::text))>0)`;
  const [rows, summary, clients, hours] = await prisma.$transaction([
    prisma.$queryRaw<FetchRow[]>(Prisma.sql`${source} SELECT id::text,username,at,"userAgent",format,address,client FROM filtered ORDER BY at DESC,filtered.id DESC LIMIT ${input.limit} OFFSET ${input.offset}`),
    prisma.$queryRaw<{total:number;users:number}[]>(Prisma.sql`${source} SELECT count(*)::int total,count(DISTINCT user_id)::int users FROM filtered`),
    prisma.$queryRaw<{client:string;count:number}[]>(Prisma.sql`${source} SELECT client,count(*)::int AS count FROM filtered GROUP BY client ORDER BY count DESC,client`),
    prisma.$queryRaw<{hour:number;count:number}[]>(Prisma.sql`${source} SELECT extract(hour from at AT TIME ZONE 'UTC')::int AS "hour",count(*)::int AS count FROM filtered GROUP BY 1`),
  ], {isolationLevel:'RepeatableRead'});
  const byHourUtc:number[] = Array(24).fill(0);
  for (const row of hours) byHourUtc[row.hour] = row.count;
  return {rows, ...summary[0], clients, byHourUtc, hostChangedAt:host?.configChangedAt ?? null};
}

export function registerInsightLists(app: FastifyInstance) {
  // Cross-account search includes device identifiers and request addresses.
  // Aggregated metrics remain accessible on the existing insights route.
  const auth = { onRequest:[requireAuth] };
  app.get('/api/hwid-devices',auth,async(req,reply) => {
    if (req.apiToken) return reply.code(403).send({error:'ADMIN_ONLY'});
    return reply.header('Cache-Control','no-store').send(await devices(deviceQuery.parse(req.query)));
  });
  app.get('/api/dashboard/subscription-requests',auth,async(req,reply) => {
    if (req.apiToken) return reply.code(403).send({error:'ADMIN_ONLY'});
    const list = await fetches(requestQuery.parse(req.query));
    return list ? reply.header('Cache-Control','no-store').send(list) : reply.code(404).send({error:'HOST_NOT_FOUND'});
  });
}
