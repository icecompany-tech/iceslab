import type { Prisma } from '../../generated/prisma/client.js';
import { prisma } from '../../prisma.js';
import type { DeviceRouteRule } from '../routing-presets/routing-presets.builtins.js';

const referencePattern = /^ext(-ip)?:(rs-[a-f0-9]{26}):list$/;
const slugOf = (matcher: string) => referencePattern.exec(matcher)?.[2];
export const ruleReference = (kind: string, slug: string) => (kind === 'geoip' ? 'ext-ip:' : 'ext:') + slug + ':list';

function namesOf(matchers: string[]) {
  return [...new Set(matchers.map(slugOf).filter((name): name is string => !!name))];
}

export async function availableDeviceLists(matchers: string[]) {
  const names = namesOf(matchers);
  if (!names.length) return new Set<string>();
  const rows = await prisma.geoSet.findMany({
    where: { name: { in: names }, ruleName: { not: null } }, select: { name: true, kind: true },
  });
  return new Set(rows.map(row => ruleReference(row.kind, row.name)));
}

async function deviceListEntries(matchers: string[]) {
  const names = namesOf(matchers);
  const lists = new Map<string, string[]>();
  let chars = 0;
  let count = 0;
  for (let start = 0; start < names.length; start += 4) {
    const rows = await prisma.geoSet.findMany({
      where: { name: { in: names.slice(start, start + 4) }, ruleName: { not: null } },
      select: { name: true, kind: true, ruleEntries: true },
    });
    for (const row of rows) {
      count += row.ruleEntries.length;
      chars += row.ruleEntries.reduce((total, e) => total + e.length, 0);
      if (chars > MAX_CHARS || count > MAX_ENTRIES) throw tooLarge();
      lists.set(ruleReference(row.kind, row.name), row.ruleEntries);
    }
  }
  return lists;
}

export class DeviceListLimitError extends Error {}
const MAX_ENTRIES = 65536;
const MAX_CHARS = 4 * 1024 * 1024;
const tooLarge = () => new DeviceListLimitError('Device routing rules exceed the client file limit');

/** Embed the literal matchers in the client file; a device cannot open a file on the node. */
export async function expandDeviceLists(rules: DeviceRouteRule[]) {
  const all = rules.flatMap(r => r.match);
  if (!all.some(slugOf)) return rules;
  const lists = await deviceListEntries(all);
  let entryCount = 0;
  let textSize = 0;
  return rules.flatMap(rule => {
    const match = new Set<string>();
    for (const m of new Set(rule.match)) {
      const values = lists.get(m);
      if (!values && slugOf(m)) throw new DeviceListLimitError('A referenced device rule list is unavailable');
      for (const entry of values ?? [m]) {
        if (match.has(entry)) continue;
        if (++entryCount > MAX_ENTRIES || (textSize += entry.length) > MAX_CHARS) throw tooLarge();
        match.add(entry);
      }
    }
    return match.size ? [{ ...rule, match: [...match] }] : [];
  });
}

export type DeviceUse = { kind: 'routing-preset' | 'squad'; id: string; name: string };
export async function deviceListUses(db: Prisma.TransactionClient = prisma) {
  const presets = await db.routingPreset.findMany({ select: { id: true, name: true, rules: true, groups: { select: { id: true, name: true } } } });
  const uses = new Map<string, DeviceUse[]>();
  for (const p of presets) {
    if (!Array.isArray(p.rules)) continue;
    const names = new Set((p.rules as unknown as DeviceRouteRule[]).flatMap(rule => Array.isArray(rule?.match) ? rule.match.map(slugOf) : []));
    for (const slug of names) {
      if (!slug) continue;
      const owners = uses.get(slug) ?? [];
      owners.push({ kind: 'routing-preset', id: p.id, name: p.name }, ...p.groups.map(group => ({ kind: 'squad' as const, ...group })));
      uses.set(slug, owners);
    }
  }
  return uses;
}
