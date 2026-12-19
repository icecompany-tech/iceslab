import type { GeoSetUse } from '@iceslab/shared';
import type { Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import { parseGeoRef, type GeoRef, type GeoRefField } from './geo-names.js';
import { splitPolicyEntries } from '../cascades/policy-entries.js';

export { chainRuleSetFileName, nodeFileName, parseGeoRef, xrayGeoEntry } from './geo-names.js';
export type { GeoRef, GeoRefField } from './geo-names.js';

/**
 * Where rules name geo sets. Three places and only three (checked by ARCH over
 * the tree, 24.09; geo-contract.md section 6): the rules of node policies, the
 * domain lists of route policies, and a node's resolver. Nothing the panel or
 * the agent renders carries a hard-coded `geosite:`/`geoip:`.
 */

export interface GeoUseSite {
  ref: GeoRef;
  owner: GeoSetUse;
  /** The nodes this entry reaches. */
  nodeIds: string[];
}

function refs(entries: readonly string[] | undefined, field: GeoRefField): GeoRef[] {
  return (entries ?? []).flatMap((e) => parseGeoRef(e, field) ?? []);
}

/**
 * Every geo reference the panel holds, with who owns it and which nodes it
 * reaches. Read whole: three small tables, and every caller (the list, the
 * delete guard, the rollout plan) needs the full picture anyway.
 *
 * Which nodes:
 *   node policy    the nodes that run it;
 *   route policy   the ENTRY nodes of enabled cascades, because every policy
 *                  is rendered on every entry (cascade.service.ts:2398-2413);
 *   node DNS       that node.
 * Disabled policy rules count: switching one back on must not find its list
 * missing.
 */
export async function collectGeoUses(db: Prisma.TransactionClient = prisma): Promise<GeoUseSite[]> {
  const [policies, routePolicies, dnsNodes, entryNodeIds] = await Promise.all([
    db.nodePolicy.findMany({
      select: {
        id: true,
        name: true,
        rules: { select: { matchDomain: true, matchIp: true } },
        nodes: { where: { deletedAt: null }, select: { id: true } },
      },
    }),
    db.routePolicy.findMany({ select: { id: true, name: true, directDomains: true, blockDomains: true } }),
    // Filtered here, not in the query: "no resolver" is stored both as SQL
    // NULL and as JSON null (nodes.service.ts, the dns write).
    db.node.findMany({ where: { deletedAt: null }, select: { id: true, name: true, dns: true } }),
    cascadeEntryNodeIds(db),
  ]);

  const out: GeoUseSite[] = [];
  for (const p of policies) {
    const owner: GeoSetUse = { kind: 'node-policy', id: p.id, name: p.name };
    const nodeIds = p.nodes.map((n) => n.id);
    for (const r of p.rules) {
      for (const ref of [...refs(r.matchDomain, 'domain'), ...refs(r.matchIp, 'ip')]) {
        out.push({ ref, owner, nodeIds });
      }
    }
  }
  for (const p of routePolicies) {
    const owner: GeoSetUse = { kind: 'route-policy', id: p.id, name: p.name };
    // E55: the lists hold addresses too (geoip:, ext-ip:), read as such.
    const entries = splitPolicyEntries([...p.directDomains, ...p.blockDomains]);
    for (const ref of [...refs(entries.domain, 'domain'), ...refs(entries.ip, 'ip')]) {
      out.push({ ref, owner, nodeIds: entryNodeIds });
    }
  }
  for (const n of dnsNodes) {
    const owner: GeoSetUse = { kind: 'node-dns', id: n.id, name: n.name };
    const servers = (n.dns as { servers?: { domains?: string[]; expectIps?: string[] }[] } | null)?.servers ?? [];
    for (const s of servers) {
      for (const ref of [...refs(s.domains, 'domain'), ...refs(s.expectIps, 'ip')]) {
        out.push({ ref, owner, nodeIds: [n.id] });
      }
    }
  }
  return out;
}

/** Entry nodes of enabled cascades: position 0 of the topology tables, and
 *  hop 0 of a cascade from before them. Deleted nodes left out. */
async function cascadeEntryNodeIds(db: Prisma.TransactionClient): Promise<string[]> {
  const [positions, hops] = await Promise.all([
    db.cascadePositionNode.findMany({
      where: { position: { position: 0, cascade: { enabled: true } }, node: { deletedAt: null } },
      select: { nodeId: true },
    }),
    db.cascadeHop.findMany({
      where: { position: 0, cascade: { enabled: true }, node: { deletedAt: null } },
      select: { nodeId: true },
    }),
  ]);
  return [...new Set([...positions, ...hops].map((r) => r.nodeId))];
}

/** The owners of references to `setName`, each once, in a stable order. */
export function usesOf(sites: GeoUseSite[], setName: string): GeoSetUse[] {
  const seen = new Map<string, GeoSetUse>();
  for (const s of sites) {
    if (s.ref.set !== setName) continue;
    seen.set(`${s.owner.kind}:${s.owner.id}`, s.owner);
  }
  return [...seen.values()].sort((a, b) => a.kind.localeCompare(b.kind) || a.name.localeCompare(b.name));
}
