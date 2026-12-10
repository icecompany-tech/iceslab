// The fence of every script here. A copy of a base holds node addresses and
// keys, so nothing a service does may leave this process: the agent is a stub,
// fetch refuses, and only the copy's database and its own Redis number are taken.
import { createHash } from 'node:crypto';
import { pathToFileURL } from 'node:url';

// A checkout of the old backend with its packages installed (run.ps1 sets it).
export const backend = pathToFileURL(process.env['ICESLAB_BACKEND'] ?? '').href;

export function assertCopy(): void {
  const db = new URL(process.env['DATABASE_URL'] ?? '').pathname;
  const redis = new URL(process.env['REDIS_URL'] ?? '').pathname;
  if (db !== '/iceslab_c2copy') throw new Error(`DATABASE_URL is ${db}, this runs on /iceslab_c2copy only`);
  if (redis !== '/7') throw new Error(`REDIS_URL is ${redis}, this runs on Redis number 7 only`);
}

export function blockFetch(): void {
  globalThis.fetch = (async (input: unknown) => {
    throw new Error(`no network from a copy: ${String(input).slice(0, 80)}`);
  }) as typeof fetch;
}

/**
 * `localeCompare` with no locale takes the process's. The panel runs on
 * node:22.22-alpine with no LANG, which is en-US; this machine says ru-RU, and
 * ru-RU puts Cyrillic before Latin (vectors/compare-names.json). So the pass is
 * held to the container's locale, without touching the panel's code.
 */
export function pinLocale(locale = 'en-US'): void {
  const original = String.prototype.localeCompare;
  String.prototype.localeCompare = function (this: string, that: string, loc?: Intl.LocalesArgument, opts?: Intl.CollatorOptions): number {
    return original.call(this, that, loc ?? locale, opts);
  } as typeof String.prototype.localeCompare;
}

export interface AgentCalls {
  applied: unknown[];
  roster: { userId: string }[];
  puts: string[];
}

/** The agent as a stub: it takes everything and says so. */
export async function stubAgent(calls: AgentCalls): Promise<void> {
  const { NodeTransport, NodeRequestError } = await import(`${backend}/src/modules/nodes/nodes.transport.ts`);
  const p = NodeTransport.prototype as Record<string, unknown>;
  for (const name of Object.getOwnPropertyNames(p)) {
    if (name === 'constructor') continue;
    const d = Object.getOwnPropertyDescriptor(p, name);
    if (typeof d?.value !== 'function') continue;
    p[name] = async () => {
      throw new Error(`agent call ${name} on a copy`);
    };
  }
  p['listAssets'] = async () => ({ files: [] });
  p['putAsset'] = async (name: string, bytes: Uint8Array, sha256: string) => {
    calls.puts.push(name);
    return { name, size: bytes.length, sha256 };
  };
  p['applyInbounds'] = async (req: { inbounds: unknown[] }) => {
    calls.applied.push(req);
    return { ok: true, applied: req.inbounds.length, skipped: 0 };
  };
  p['addUsers'] = async (req: { users: { userId: string }[] }) => {
    calls.roster.push(...req.users);
    return { results: req.users.map((u) => ({ userId: u.userId, ok: true })) };
  };
  p['addUser'] = async (u: { userId: string }) => {
    calls.roster.push(u);
  };

  // Answers the panel has to read, one of each shape per node's address: every
  // form of the agent's reply reaches the parsing on both sides, the same on
  // every run. Shapes from packages/shared/src/transport.ts:2259, :2287.
  const variantOf = (self: unknown, n: number): number => {
    const address = (self as { node?: { address?: string } }).node?.address ?? '';
    return createHash('sha256').update(address).digest()[0]! % n;
  };
  const check = (source: 'journal' | 'syslog', state: string, since: string | null = null, error?: string) => ({ source, state, since, ...(error ? { error } : {}) });
  const CONN_LOG = [
    { present: false, since: null, sources: [], checks: [check('journal', 'clean'), check('syslog', 'clean')] },
    { present: true, since: '2026-10-01T03:04:05.678Z', sources: ['journal'], checks: [check('journal', 'found', '2026-10-01T03:04:05.678Z'), check('syslog', 'clean')] },
    { present: true, since: '2026-09-01T00:00:00.000Z', sources: ['journal', 'syslog'], checks: [check('journal', 'found', '2026-10-01T03:04:05.678Z'), check('syslog', 'found', '2026-09-01T00:00:00.000Z')] },
    { present: null, since: null, sources: [], checks: [check('journal', 'failed', null, 'journalctl: exit status 1 <&>'), check('syslog', 'clean')] },
    { present: false, since: null, sources: [], checks: [check('journal', 'absent'), check('syslog', 'absent')] },
  ];
  p['getConnLog'] = async function (this: unknown) {
    const v = variantOf(this, CONN_LOG.length + 2);
    if (v === CONN_LOG.length) throw new NodeRequestError('not found', 404, null);
    if (v === CONN_LOG.length + 1) throw new NodeRequestError('agent said no', 500, { error: 'INTERNAL', message: 'agent said no' });
    return CONN_LOG[v];
  };
  const UFW = [
    { managed: false, ports: [] },
    { managed: true, ports: [] },
    { managed: true, ports: [{ port: 22, proto: 'tcp' }, { port: 443, proto: 'tcp' }, { port: 443, proto: 'udp' }, { port: 1337, proto: 'tcp' }, { port: 51820, proto: 'udp' }, { port: 9999, proto: 'udp' }] },
  ];
  p['getUfwPorts'] = async function (this: unknown) {
    const v = variantOf(this, UFW.length + 2);
    if (v === UFW.length) throw new NodeRequestError('not found', 404, null);
    if (v === UFW.length + 1) throw new Error('connect ECONNREFUSED');
    return UFW[v];
  };
}

/** One instant for a whole run: the roster's filter reads the clock. */
export const FROZEN_NOW = '2026-12-01T12:00:00.000Z';

export function freezeClock(iso = FROZEN_NOW): void {
  const RealDate = Date;
  const at = new RealDate(iso).getTime();
  class FrozenDate extends RealDate {
    constructor(...args: unknown[]) {
      if (args.length === 0) super(at);
      else super(...(args as [string]));
    }
    static override now(): number {
      return at;
    }
  }
  globalThis.Date = FrozenDate as DateConstructor;
}
