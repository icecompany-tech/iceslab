import { describe, expect, it } from 'vitest';
import { selectBindingHosts } from './subscription.host-grants.js';

const groups = (...ids: string[]) => ids.map((groupId) => ({ groupId }));
const key = 'entry|hysteria';
const hosts = [
  { id: 'first', groupHosts: groups('narrow') },
  { id: 'second', groupHosts: groups('off') },
];

describe('host grants on a binding', () => {
  it('uses one squad for the profile, host and entry even when two hosts share the inbound', () => {
    const result = selectBindingHosts(hosts, groups('narrow', 'off'), new Set(['narrow', 'off']),
      new Map([['off', new Set([key])]]), key);
    expect(result.hosts.map(({ id }) => id)).toEqual(['first']);
    expect([...result.grantingSquads]).toEqual(['narrow']);
    expect(hosts).toHaveLength(2);
  });

  it('keeps unrestricted and narrowed grants on the same profile, without duplicating hosts', () => {
    const result = selectBindingHosts(hosts, groups('open', 'narrow'), new Set(['narrow']), new Map(), key);
    expect(result.hosts).toEqual(hosts);
    expect(result.grantingSquads).toEqual(new Set(['open', 'narrow']));
  });

  it('gives no entry reach if the profile has no enabled hosts', () => {
    const result = selectBindingHosts([], groups('open'), new Set(), new Map(), key);
    expect(result.hosts).toEqual([]);
    expect(result.grantingSquads.size).toBe(0);
  });
});
