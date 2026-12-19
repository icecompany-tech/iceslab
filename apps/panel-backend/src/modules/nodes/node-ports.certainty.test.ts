import { describe, expect, it } from 'vitest';
import { certaintyOf } from './node-ports.js';

const observedAt = '2026-12-14T00:00:00Z';

describe('certaintyOf', () => {
  it.each([
    ['missing', {}],
    ['null', { reservedPorts: null }],
    ['object', { reservedPorts: {} }],
    ['string', { reservedPorts: 'not-an-array' }],
  ] as const)('returns partial for %s reservedPorts', (_name, fields) => {
    const core = { name: 'xray' } as const;
    Object.assign(core, fields);
    expect(certaintyOf({ observedAt, cores: [core] })).toBe('partial');
  });

  it('treats an explicit empty array as a complete answer', () => {
    expect(certaintyOf({ observedAt, cores: [{ name: 'xray', reservedPorts: [] }] })).toBe('full');
  });

  it('requires every reported core to answer', () => {
    expect(
      certaintyOf({
        observedAt,
        cores: [
          { name: 'xray', reservedPorts: [] },
          { name: 'hysteria' },
        ],
      }),
    ).toBe('partial');
  });
});
