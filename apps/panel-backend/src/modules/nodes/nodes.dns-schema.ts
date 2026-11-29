import { isIP } from 'node:net';
import { z } from 'zod';
import { classifyPolicyEntry } from '../cascades/policy-entries.js';
import { DnsSchema } from './nodes.schemas.js';

function resolverAddress(raw: string): boolean {
  if (isIP(raw)) return true;
  if (!/^https:\/\//i.test(raw) || /\s/.test(raw)) return false;
  try {
    const url = new URL(raw);
    return !url.username && !url.password && !url.hash && url.port !== '0';
  } catch {
    return false;
  }
}

export const DnsEditorBody = z.strictObject({
  dns: DnsSchema.unwrap().superRefine((dns, ctx) => {
    const seen = new Set<string>();
    dns?.servers.forEach((server, i) => {
      const issue = (field: string, message: string, index?: number) =>
        ctx.addIssue({ code: 'custom', path: ['servers', i, field, ...(index === undefined ? [] : [index])], message });
      if (!resolverAddress(server.address)) issue('address', 'Expected an IP or an HTTPS DNS resolver');
      if (seen.has(server.address)) issue('address', 'Duplicate resolver address');
      seen.add(server.address);
      server.domains.forEach((d, j) => {
        if (classifyPolicyEntry(d) !== 'domain') issue('domains', 'Expected a domain matcher', j);
      });
      server.expectIps.forEach((ip, j) => {
        if (classifyPolicyEntry(ip) !== 'ip') issue('expectIps', 'Expected an IP network or address matcher', j);
      });
    });
  }),
});
