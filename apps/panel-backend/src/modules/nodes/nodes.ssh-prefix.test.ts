import { describe, expect, it } from 'vitest';
import { HardeningSchema } from './nodes.schemas.js';

describe('node SSH allowlist IPv6 prefix width', () => {
  it.each(['2001:db8::/1.5', '2001:db8::/NaN', '::/129', '::/-1', '::/'])('rejects %s', (entry) => {
    expect(HardeningSchema.safeParse({ sshAllowlist: [entry] }).success).toBe(false);
  });
  it.each(['::/0', '2001:db8::1/64', '::1/128', '::ffff:192.0.2.1/120', '2001:db8::1', '192.0.2.1/32'])('preserves %s', (entry) => {
    expect(HardeningSchema.parse({ sshAllowlist: [entry] })).toEqual({ sshAllowlist: [entry] });
  });
});
