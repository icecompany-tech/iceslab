import { isIP } from 'node:net';
import { z } from 'zod';
import { classifyPolicyEntry } from '../cascades/policy-entries.js';
import { encodeGeoIPList, encodeGeoSiteList, parseCidr, type GeoSiteDomain } from '../geo-sets/geo-formats.js';

export class RuleSetError extends Error {
  constructor(readonly status: number, readonly code: string, message: string, readonly detail: Record<string, unknown> = {}) {
    super(message);
  }
}

export const RuleSetInput = z.strictObject({
  name: z.string().trim().min(1).max(100),
  kind: z.enum(['domain', 'ip']),
  source: z.enum(['manual', 'url']),
  entries: z.array(z.string().max(1024)).max(16384).default([]),
  url: z.string().max(2048).nullish(),
  refreshHours: z.number().int().min(1).max(720).default(24),
  expectedRevision: z.number().int().positive().optional(),
});
export type RuleSetInput = z.infer<typeof RuleSetInput>;

const domainTypes = new Map<string, GeoSiteDomain['type']>([
  ['domain', 'domain'], ['full', 'full'], ['keyword', 'plain'], ['regexp', 'regex'],
]);

export function compileEntries(kind: RuleSetInput['kind'], input: string[]) {
  const entries: string[] = [];
  const domains: GeoSiteDomain[] = [];
  const cidrs = [];
  for (const [index, raw] of input.entries()) {
    const entry = raw.trim();
    if (!entry) continue;
    const line = index + 1;
    const invalid = () => new RuleSetError(400, 'RULE_SET_INVALID', 'Invalid ' + kind + ' entry at line ' + line, { field: 'entries', line });
    if (entry.length > 1024 || entries.length >= 16384 || /[\p{Cc}\p{Zl}\p{Zp}]/u.test(entry)) throw invalid();
    if (kind === 'ip') {
      if (entry.includes('%')) throw invalid();
      if (!isIP(entry) && !/^[\da-f:.]+\/\d{1,3}$/i.test(entry)) throw invalid();
      const range = parseCidr(entry);
      if (!range) throw invalid();
      cidrs.push(range);
    } else {
      const cut = entry.indexOf(':');
      const prefix = cut < 0 ? 'domain' : entry.slice(0, cut);
      const value = cut < 0 ? entry : entry.slice(cut + 1);
      const type = domainTypes.get(prefix);
      if (!type || classifyPolicyEntry(entry) !== 'domain' || !value) throw invalid();
      if (type === 'full' || type === 'domain') {
        if (value.length > 253 || !value.split('.').every(label => /^[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?$/i.test(label))) throw invalid();
      }
      if (type === 'regex' && /\(\?(?:[=!<]|>)|\\[1-9]/.test(value)) throw invalid();
      domains.push({ type, value });
    }
    entries.push(entry);
  }
  const code = 'LIST';
  const bytes = kind === 'ip' ? encodeGeoIPList([{ code, cidrs }]) : encodeGeoSiteList([{ code, domains }]);
  return { entries, bytes };
}
