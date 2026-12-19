import { eventBus } from '../../lib/infra/event-bus.js';

/**
 * B6 - in-process cache for the heavy per-`/sub` binding query (the nested
 * findMany over profile_node_bindings + profiles + nodes + hosts).
 *
 * Keyed by the user's SQUAD SET (sorted group ids), not per-user: every user
 * in the same squads resolves the identical binding set, so a single entry
 * serves them all and stays warm across their periodic refreshes. A user's
 * membership changing needs no invalidation - they simply map to a different
 * key on the next request.
 *
 * Invalidation:
 *  - A global version counter, bumped on every domain event that touches what
 *    the query reads (bindings, profiles, nodes, hosts, cascades), so an admin
 *    edit shows up on the next request rather than at the end of the TTL.
 *  - The TTL then only backstops what never reaches the bus at all: a row
 *    changed straight in the database, or an event a future mutation path
 *    forgets to emit.
 *
 * In-process (not Redis) on purpose: the cached value is the raw Prisma result
 * with nested objects and Date fields, so keeping it in-heap avoids a
 * serialize/revive round-trip (and the Date-revival bugs that invites) on the
 * hot path. The panel runs single-instance today; revisit if it ever scales
 * horizontally (then a Redis mirror or pub/sub bust would be needed).
 *
 * The cached bindings and squad grants belong to the same database snapshot.
 * Callers build their own filtered lists and leave all cached rows untouched.
 */
const TTL_MS = 60_000;
const MAX_ENTRIES = 500;

let version = 0;

interface Entry<T> {
  /** Version the value was loaded under; stale once `version` moves past it. */
  version: number;
  expiresAt: number;
  value: T;
}

const store = new Map<string, Entry<unknown>>();
/** A load under way, with the version it started under (A-165). */
const inflight = new Map<string, { version: number; p: Promise<unknown> }>();

/** Stable cache key for a set of group ids (order-independent). */
export function bindingsCacheKey(groupIds: string[]): string {
  return [...groupIds].sort().join(',');
}

/** Invalidate every cached binding set (next read reloads). */
export function bustBindingsCache(): void {
  version++;
}

/**
 * Return the cached binding set for `key`, or run `loader` and cache it.
 * `nowMs` is injected (callers pass Date.now()) so the TTL is unit-testable.
 * Concurrent misses on the same key share one loader call (single-flight).
 */
export async function getCachedBindings<T>(
  key: string,
  nowMs: number,
  loader: () => Promise<T>,
): Promise<T> {
  const hit = store.get(key);
  if (hit && hit.version === version && hit.expiresAt > nowMs) {
    return hit.value as T;
  }
  // A-165: a load started BEFORE a bust is not shared with a request that came
  // after it: that request would get the rows from before the change (the
  // old hysteria pin, say) while the cache already counts as busted.
  const pending = inflight.get(key);
  if (pending && pending.version === version) return pending.p as Promise<T>;

  // Capture the version BEFORE loading. If a bust lands while the query is in
  // flight, the stored entry keeps the older version and the next read misses
  // - we never serve data loaded before a config change as if it were current.
  const loadedVersion = version;
  const flight = { version: loadedVersion } as { version: number; p: Promise<unknown> };
  const p = (async () => {
    try {
      const value = await loader();
      // Bounded, insertion-order eviction (Map preserves insertion order, so
      // the first key is the oldest). Only evicts when inserting a new key.
      if (store.size >= MAX_ENTRIES && !store.has(key)) {
        const oldest = store.keys().next().value;
        if (oldest !== undefined) store.delete(oldest);
      }
      // A newer entry (a load started after a bust that finished first) is not
      // overwritten by this older one.
      const current = store.get(key);
      if (!current || current.version <= loadedVersion) {
        store.set(key, { version: loadedVersion, expiresAt: nowMs + TTL_MS, value });
      }
      return value;
    } finally {
      // Only our own: a newer load for the key may have replaced it.
      if (inflight.get(key) === flight) inflight.delete(key);
    }
  })();
  flight.p = p;
  inflight.set(key, flight);
  return p as Promise<T>;
}

/** Subscribe cache-busting to config-change domain events. Call once at boot. */
export function registerBindingsCacheBust(): void {
  const bust = (): void => bustBindingsCache();
  eventBus.on('binding.created', bust);
  eventBus.on('binding.updated', bust);
  eventBus.on('binding.deleted', bust);
  eventBus.on('profile.created', bust);
  eventBus.on('profile.updated', bust);
  eventBus.on('profile.deleted', bust);
  eventBus.on('node.created', bust);
  // Everything the cached query reads must bust it, or an admin's edit sits
  // invisible behind the TTL while they refresh the page wondering why. The
  // query spans bindings, profiles, nodes and hosts:
  //   node.changed    → any node edit, including the address a client dials
  //   node.deleted    → its endpoints must stop being served immediately
  //   host.changed    → per-binding endpoint override added/edited/reordered
  //   cascade.changed → hops came or went, which moves what is exposed
  //   squad.changed   → which profiles/hosts a squad reaches; the key is the
  //                     squad SET, so an edit changes contents, not the key
  eventBus.on('squad.changed', bust);
  eventBus.on('node.changed', bust);
  //   node.updated    → what the node's config is pushed from changed: its
  //                     domain, address or resolver, and the hysteria pin on a
  //                     rotation (A-165). The pin and the 3.1 geometry minted
  //                     by a push bust where they are written
  //                     (hysteria-tls.ts, awg3-geometry.ts), not through here:
  //                     node.updated starts a push.
  eventBus.on('node.updated', bust);
  // A node going down changes WHICH endpoints a subscription may hand out, so
  // the cached binding set is stale the moment liveness flips. The poller
  // writes status straight to the database (bypassing the service that emits
  // node.changed), so without this event the cache would serve a dead node
  // until its TTL expired.
  eventBus.on('node.status-changed', bust);
  eventBus.on('node.deleted', bust);
  eventBus.on('host.changed', bust);
  eventBus.on('cascade.changed', bust);
}

// ───── Test seams ─────
export function _resetBindingsCacheForTest(): void {
  store.clear();
  inflight.clear();
  version = 0;
}
