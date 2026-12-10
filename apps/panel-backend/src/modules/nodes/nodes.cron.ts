import type {
  ChainStatus,
  EngineName,
  GeoStatus,
  HostMetricsResponse,
  NodeGeoFact,
  NodePolicyDrawn,
} from '@iceslab/shared';
import { prisma } from '../../prisma.js';
import { redis } from '../../lib/infra/redis.js';
import { NodeTransport, NodeRequestError } from './nodes.transport.js';
import { intendedFromReport } from './node-intended-engines.js';
import { inboundSyncQueue, reconcileNodeRevisions } from '../inbounds/inbounds.queue.js';
import { notifyTelegramAsync, escapeMarkdown } from '../../lib/notify/telegram-notify.js';
import { getLogger } from '../../lib/infra/logger.js';
import { eventBus } from '../../lib/infra/event-bus.js';
import { Prisma } from '../../generated/prisma/client.js';
import { AWG_PROTOCOLS, CORE_ARCHES, ENGINE_NAMES } from '@iceslab/shared';
import type { CoreArch, CoreStatus, NodeCoreRestarts, NodeCores } from '@iceslab/shared';

const METRICS_KEY_PREFIX = 'node:metrics:';
const METRICS_TTL_SECONDS = 60;

export function nodeMetricsKey(nodeId: string): string {
  return `${METRICS_KEY_PREFIX}${nodeId}`;
}

export async function readCachedNodeMetrics(
  nodeId: string,
): Promise<HostMetricsResponse | null> {
  const raw = await redis.get(nodeMetricsKey(nodeId));
  if (!raw) return null;
  try {
    return JSON.parse(raw) as HostMetricsResponse;
  } catch {
    return null;
  }
}

/**
 * Poll every active node's `/healthz` over mTLS and update `nodes.status`
 * + `lastStatusChange` + `lastStatusMessage`. Runs on a 30-second cron tick.
 *
 * Status mapping:
 *   - HTTP 200 + body.status === "ok"        → "online"
 *   - HTTP 200 + body.status === "degraded"  → "unreachable" (subprocess down etc.)
 *   - any error / timeout                    → "unreachable"
 *
 * `disabled` is admin-managed and never overwritten here. Soft-deleted nodes
 * are excluded by the same `deletedAt: null` filter we use for fan-out.
 *
 * Slice 23.1, added after VPS test 2026-05-06, where the panel never lifted
 * a freshly-installed node out of `unknown` because no poller existed.
 */
export async function pollNodeStatuses(): Promise<{ ok: number; down: number }> {
  const nodes = await prisma.node.findMany({
    where: { deletedAt: null, status: { not: 'disabled' } },
    select: {
      id: true,
      name: true,
      address: true,
      status: true,
      lastStatusMessage: true,
      coreVersion: true,
      coreRestarts: true,
      cores: true,
      chainStatus: true,
      chainSentAt: true,
      geo: true,
      intendedEngines: true,
      protocol: true,
      singboxEngine: true,
      certNotAfter: true,
      certFromHandshake: true,
      policyDrawn: true,
    },
  });

  if (nodes.length === 0) return { ok: 0, down: 0 };

  let ok = 0;
  let down = 0;

  await Promise.all(
    nodes.map(async (node) => {
      const result = await checkOne(node);
      // `degraded` counts with down on purpose: the agent answers, but a core
      // the operator configured is not serving anybody, and a summary that
      // called that "ok" is what let a dead cascade entry look healthy.
      if (result.status === 'online') ok++;
      else down++;
      // Write to DB when status OR message changed since last tick. We also
      // compare lastStatusMessage so that a "degraded → ok" transition
      // actually clears the old degraded blurb from the UI. Pre-wave-13 the
      // guard was `statusChanged || result.message`, which never re-wrote
      // when the new message was null, leaving stale `degraded: {...}` in
      // the row forever after the underlying subprocess came back.
      const statusChanged = result.status !== node.status;
      const messageChanged = result.message !== node.lastStatusMessage;
      // A degraded node whose agent named no cause: the message only says so,
      // and the answer itself is logged here, once per change of state rather
      // than every tick (E38).
      if ((statusChanged || messageChanged) && result.unnamedDetail !== undefined) {
        getLogger().warn(
          { node: node.name, health: result.unnamedDetail },
          `[cron] node ${node.name}: ${UNNAMED_DEGRADED}`,
        );
      }
      // T7: only touch coreVersion when this poll actually observed one (a
      // reachable agent that reported an xray core). Undefined = keep stored.
      const versionChanged =
        result.coreVersion !== undefined && result.coreVersion !== node.coreVersion;
      // Same rule for the restart tally: undefined = the node was unreachable
      // or runs a pre-2026-08 agent, so keep whatever is stored.
      const storedRestarts = (node.coreRestarts as NodeCoreRestarts | null) ?? null;
      const restartsChanged =
        result.coreRestarts !== undefined &&
        restartsWorthWriting(storedRestarts, result.coreRestarts, Date.now());
      // The core inventory, same rule again: undefined = unreachable node, keep
      // what is stored. This is where the panel learns which cores render the
      // operator's policy at all, so a node that never answers must not read as
      // "no cores", which would be indistinguishable from "renders nothing".
      const storedCores = (node.cores as NodeCores | null) ?? null;
      const coresChanged =
        result.cores !== undefined && coresWorthWriting(storedCores, result.cores, Date.now());
      // The chain process, same rule again: undefined = the node was
      // unreachable, keep what is stored. `null` is different and does get
      // written: it means the node answered and has no chain, which is what
      // every node says until the panel starts sending the block.
      const chainChanged =
        result.chain !== undefined &&
        JSON.stringify(result.chain) !== JSON.stringify(node.chainStatus ?? null);
      // The geo directory, same rule: undefined keeps what is stored. Compared
      // without its stamp, so an unchanged directory is not a write a tick;
      // `observedAt` is therefore when this content was first seen.
      const storedGeo = (node.geo as NodeGeoFact | null) ?? null;
      const geoChanged =
        result.geo !== undefined &&
        JSON.stringify(result.geo) !==
          JSON.stringify(storedGeo ? { version: storedGeo.version, files: storedGeo.files } : null);
      // The node's intended cores follow the env blocks its bootstraps wrote
      // (E42). null = nothing to write: an older agent, an unreadable env, or
      // the same set as stored.
      const intended = intendedFromReport(node, result.declaredEngines);
      // A-124: the certificate's end, same rule: undefined keeps what is
      // stored (unreachable, or an agent older than the field).
      const certChanged =
        result.certNotAfter !== undefined &&
        (result.certNotAfter.getTime() !== node.certNotAfter?.getTime() ||
          result.certFromHandshake !== node.certFromHandshake);
      // A-232: what xray did with the node policy. undefined keeps the stored
      // fact (unreachable, or an agent that does not report it); a report is
      // written when it changed, and on the heartbeat so observedAt stays true.
      const storedPolicy = (node.policyDrawn as NodePolicyDrawnFact | null) ?? null;
      const policyChanged =
        result.policyDrawn !== undefined && policyDrawnWorthWriting(storedPolicy, result.policyDrawn, Date.now());
      if (
        policyChanged ||
        certChanged ||
        statusChanged ||
        messageChanged ||
        versionChanged ||
        restartsChanged ||
        coresChanged ||
        chainChanged ||
        geoChanged ||
        intended
      ) {
        await prisma.node.update({
          where: { id: node.id },
          data: {
            ...(intended ?? {}),
            ...(certChanged
              ? { certNotAfter: result.certNotAfter, certFromHandshake: result.certFromHandshake === true }
              : {}),
            ...(policyChanged
              ? {
                  policyDrawn: {
                    ...result.policyDrawn!,
                    observedAt: new Date().toISOString(),
                  } satisfies NodePolicyDrawnFact as unknown as Prisma.InputJsonValue,
                }
              : {}),
            status: result.status,
            lastStatusChange: statusChanged ? new Date() : undefined,
            lastStatusMessage: result.message,
            ...(versionChanged ? { coreVersion: result.coreVersion } : {}),
            // Cast mirrors the jsonb-write pattern used for `hardening` in
            // nodes.service.ts: a typed interface has no index signature, so it
            // needs the explicit widening to InputJsonValue.
            ...(restartsChanged
              ? { coreRestarts: result.coreRestarts as unknown as Prisma.InputJsonValue }
              : {}),
            ...(coresChanged ? { cores: result.cores as unknown as Prisma.InputJsonValue } : {}),
            ...(chainChanged
              ? {
                  chainStatus:
                    result.chain === null
                      ? Prisma.DbNull
                      : (result.chain as unknown as Prisma.InputJsonValue),
                }
              : {}),
            ...(geoChanged
              ? {
                  geo: result.geo
                    ? ({
                        version: result.geo.version,
                        files: result.geo.files,
                        observedAt: new Date().toISOString(),
                      } satisfies NodeGeoFact as unknown as Prisma.InputJsonValue)
                    : Prisma.DbNull,
                }
              : {}),
          },
        });
      }
      // Alert on a core that restarted since the previous tick. This is the
      // whole reason the counter exists: a memory-ceiling restart drops live
      // connections, and without a notification it looks like nothing happened
      // (the node stays online, so the status alert below never fires).
      // Only on growth - a smaller total means the AGENT restarted and lost its
      // in-memory tally, which is not a core restart.
      if (result.coreRestarts && storedRestarts && result.coreRestarts.total > storedRestarts.total) {
        const delta = result.coreRestarts.total - storedRestarts.total;
        const reason = result.coreRestarts.lastReason === 'memory' ? 'memory ceiling' : 'crash';
        notifyTelegramAsync(
          `♻️ *Core restarted*\nnode: \`${escapeMarkdown(node.name)}\`\n` +
            `reason: ${escapeMarkdown(reason)}\ncount: +${delta} (total ${result.coreRestarts.total})`,
        );
      }
      // Tell the read caches that liveness moved. Deliberately NOT
      // node.changed: that one re-pushes config and would restart cores on
      // every flap. This only invalidates caches, which is what a subscription
      // filtered by liveness needs.
      if (statusChanged) {
        eventBus.emit('node.status-changed', {
          nodeId: node.id,
          from: node.status,
          to: result.status,
        });
      }
      // Re-push inbounds when a node comes back up. Without this, any
      // applyInbounds attempts that happened while the node was offline
      // (e.g. auto-deploy at node creation, or binding edits during a
      // network blip) get exhausted by BullMQ retries and never resume,
      // xray/etc would stay unconfigured even though the agent is alive.
      // Cheap: the node-agent dedupes identical pushes on its side.
      //
      // `degraded` counts as back up here, and that matters: a node whose core
      // will not start is exactly the one that needs the config again. Keying
      // this on `online` would have skipped the only nodes it was written for.
      if (statusChanged && result.status !== 'unreachable') {
        void inboundSyncQueue
          .add(
            'applyNodeInbounds',
            { nodeId: node.id },
            { jobId: `apply-${node.id}` },
          )
          .catch((err: unknown) => {
            getLogger().error({ err }, `[cron] re-enqueue applyInbounds for ${node.name} failed`);
          });
      }
      // Slice 32: admin alerts on node status flips. Skip the initial
      // `unknown → online` transition (new node coming up isn't an alert
      // event) but alert on every later flip in either direction. The
      // notifyTelegramAsync helper is a no-op when env isn't configured,
      // so this stays free for operators who don't use Telegram.
      if (statusChanged && node.status !== 'unknown') {
        const icon =
          result.status === 'online' ? '✅' : result.status === 'degraded' ? '⚠️' : '🔴';
        notifyTelegramAsync(
          `${icon} *Node ${result.status}*\nname: \`${escapeMarkdown(node.name)}\`\naddress: \`${escapeMarkdown(node.address)}\`` +
            (result.message ? `\nlast: ${escapeMarkdown(result.message)}` : ''),
        );
      }
    }),
  );

  // A-162, P1: a node that is online and behind its desired revision (its
  // last push failed and nobody has edited since) is pushed again, without
  // waiting for an event. After the statuses above are written, so a node
  // that just came back counts as online.
  await reconcileNodeRevisions().catch((err) =>
    getLogger().warn({ err }, '[cron] revision reconciliation failed'),
  );

  return { ok, down };
}

interface PollResult {
  /**
   * The geo directory from the same /healthz (phase 9.2). undefined: the node
   * was unreachable, keep what is stored. null: it answered without the field,
   * an agent older than geo. Otherwise what lies on its disk.
   */
  geo?: GeoStatus | null;
  /** E42: the cores the node's env declares. undefined keeps the stored intent. */
  declaredEngines?: EngineName[];
  /** A-124: notAfter of the node's mTLS certificate; undefined keeps the stored one. */
  certNotAfter?: Date;
  /** A-221: certNotAfter came off the handshake, the agent does not report it. */
  certFromHandshake?: boolean;
  /** A-232: the policy report of /healthz; undefined keeps the stored one. */
  policyDrawn?: NodePolicyDrawn;
  /**
   * `online`   - the agent answers and every configured core is serving.
   * `degraded`   - the agent answers, a configured core is not running. Still
   *                served in subscriptions: its other endpoints work, and the
   *                liveness filter is keyed on `unreachable`, not on this.
   * `unreachable`- the panel could not reach the AGENT. Says nothing about the
   *                proxy ports, which fail independently.
   */
  status: 'online' | 'degraded' | 'unreachable';
  message: string | null;
  /** The agent's whole answer when `message` is UNNAMED_DEGRADED (E38). */
  unnamedDetail?: unknown;
  // T7: xray core version reported by this poll's /healthz, or undefined when
  // the node was unreachable / reported no xray core / runs a pre-T7 agent.
  // Undefined means "leave the stored coreVersion untouched".
  coreVersion?: string;
  // 2026-08-04: restart tally from the same /healthz. Undefined follows the
  // same rule as coreVersion - unreachable node or pre-2026-08 agent.
  coreRestarts?: NodeCoreRestarts;
  /**
   * The chain process from the same /healthz.
   *
   * THREE values, and the middle one carries the day this shipped:
   *   undefined - the node was unreachable, keep whatever is stored;
   *   null      - it answered and runs no chain, which is every node until
   *               the panel starts sending the block;
   *   object    - it runs one, and this is what it said.
   */
  chain?: ChainStatus | null;
  // The core inventory from the same /healthz, including which cores render the
  // node-level policy and resolver. Undefined = the node was unreachable, keep
  // what is stored.
  cores?: NodeCores;
}

/**
 * Heartbeat for `observedAt`: even when nothing changed, refresh the row this
 * often so the stamp keeps meaning "we polled this node recently".
 *
 * Added 2026-08-04 after the frontend pointed out the original hole: writes
 * only happened when a counter or RSS moved, so on a healthy node `observedAt`
 * froze for hours and the card could not tell "quiet and fine" from "nobody has
 * polled this node since lunch". One write per node per 10 minutes is nothing
 * next to being unable to trust the freshness stamp at all.
 *
 * Consumers: treat data older than roughly twice this as "not being refreshed".
 */
const RESTARTS_HEARTBEAT_MS = 10 * 60 * 1000;

/**
 * Should this tally replace the stored one?
 *
 * The counters move rarely, but `rssBytes` moves on every 30s tick, and writing
 * a row per node per tick just to record memory jitter is pure WAL churn on a
 * fleet. So: write when anything meaningful changed, when RSS drifted more than
 * 10% (enough for the card to track the trend), or when the freshness stamp is
 * older than the heartbeat above.
 */
function restartsWorthWriting(
  stored: NodeCoreRestarts | null,
  fresh: NodeCoreRestarts,
  nowMs: number,
): boolean {
  if (!stored) return true;
  if (
    stored.core !== fresh.core ||
    stored.total !== fresh.total ||
    stored.crash !== fresh.crash ||
    stored.memory !== fresh.memory ||
    stored.lastAt !== fresh.lastAt ||
    stored.lastReason !== fresh.lastReason ||
    stored.sinceAt !== fresh.sinceAt ||
    stored.memoryLimitBytes !== fresh.memoryLimitBytes
  ) {
    return true;
  }
  const storedAt = Date.parse(stored.observedAt);
  // NaN (missing/garbled stamp on a row written by an older build) counts as
  // stale, so the next poll repairs it instead of freezing forever.
  if (!Number.isFinite(storedAt) || nowMs - storedAt >= RESTARTS_HEARTBEAT_MS) {
    return true;
  }
  const prevRss = stored.rssBytes ?? 0;
  const nextRss = fresh.rssBytes ?? 0;
  if (prevRss === 0) return nextRss !== 0;
  return Math.abs(nextRss - prevRss) / prevRss > 0.1;
}

/**
 * The core inventory as the panel keeps it: what the agent listed, minus the
 * parts that belong to liveness (`running`, `restarts`). See NodeCoreInfo.
 *
 * The flags are passed through exactly as reported, INCLUDING their absence: an
 * agent older than the field says nothing about rendersPolicy, and that has to
 * stay "unknown" rather than turn into false somewhere in here. A false would
 * tell the operator their policy is ignored on a core that may well apply it.
 */
export function observedCores(
  cores: CoreStatus[],
  observedAt: string,
  arch?: CoreArch,
  chainEngine?: EngineName,
  installer?: NodeCores['coreInstallations'],
): NodeCores {
  return {
    observedAt,
    // Only a name the manifest knows: the update command picks a release file
    // and its sha256 by it, and a guessed arch hands out the wrong download.
    ...(arch && (CORE_ARCHES as readonly string[]).includes(arch) ? { arch } : {}),
    // E46: legs on this node ride the chain process alone. A name outside
    // EngineName is not kept: the gate would compare it with nothing.
    ...(chainEngine && (ENGINE_NAMES as readonly string[]).includes(chainEngine) ? { chainEngine } : {}),
    ...(installer?.version === 1 ? { coreInstallations: {
      version: 1 as const,
      ...(typeof installer.webVersion === 'string' && /^[a-f0-9]{40}$/.test(installer.webVersion) ? { webVersion: installer.webVersion } : {}),
    } } : {}),
    cores: cores.map((c) => ({
      name: c.name,
      ...(c.engine !== undefined ? { engine: c.engine } : {}),
      ...(c.version ? { version: c.version } : {}),
      ...(c.toolsVersion ? { toolsVersion: c.toolsVersion } : {}),
      // t07-1: the module generation. Only a value the panel knows is kept:
      // the gate compares it, and a stray number would refuse on nothing.
      ...(c.awgProtocol !== undefined && AWG_PROTOCOLS.includes(c.awgProtocol) ? { awgProtocol: c.awgProtocol } : {}),
      // t07-6: what the agent can carry; only generations the panel knows.
      ...(Array.isArray(c.awgGenerations)
        ? { awgGenerations: c.awgGenerations.filter((g) => AWG_PROTOCOLS.includes(g)) }
        : {}),
      ...(c.provisioned !== undefined ? { provisioned: c.provisioned } : {}),
      ...(c.reason ? { reason: c.reason } : {}),
      ...(c.installed !== undefined ? { installed: c.installed } : {}),
      ...(c.rendersPolicy !== undefined ? { rendersPolicy: c.rendersPolicy } : {}),
      ...(c.rendersDns !== undefined ? { rendersDns: c.rendersDns } : {}),
      ...(c.rendersSockopt !== undefined ? { rendersSockopt: c.rendersSockopt } : {}),
      // Whether the core counts bytes per user; absent stays absent (unknown).
      ...(c.countsUsers !== undefined ? { countsUsers: c.countsUsers } : {}),
      // The fault as the agent words it, for the node screen.
      ...(c.error ? { error: c.error } : {}),
      // Kept, unlike `running`, because it is inventory: the ports a core holds
      // change when the node is reconfigured, and the port check has to answer
      // between two healthchecks rather than by calling the node.
      //
      // An EMPTY list is kept, and that is the point of it. The agent sends
      // `[]` from an adapter that reserves nothing and sends no key at all
      // from one that cannot speak, so the two are different answers and
      // dropping the empty one would turn them back into the same silence.
      ...(c.reservedPorts !== undefined ? { reservedPorts: c.reservedPorts } : {}),
      // E30a: the certificate the core serves, the fact beside the panel's
      // hysteriaTls. Inventory: it changes with a push.
      ...(c.tls !== undefined ? { tls: c.tls } : {}),
    })),
  };
}

/**
 * Should this inventory replace the stored one?
 *
 * Same shape of question as restartsWorthWriting, and for the same reason: the
 * poll runs every 30 seconds per node and the inventory changes about never, so
 * writing a row per tick would be WAL churn for a value that did not move.
 * Compared by content, refreshed on the heartbeat so `observedAt` keeps meaning
 * something.
 */
export function coresWorthWriting(
  stored: NodeCores | null,
  fresh: NodeCores,
  nowMs: number,
): boolean {
  if (!stored) return true;
  if (JSON.stringify(stored.cores) !== JSON.stringify(fresh.cores)) return true;
  if (stored.arch !== fresh.arch) return true;
  if (stored.chainEngine !== fresh.chainEngine) return true;
  if (stored.coreInstallations?.version !== fresh.coreInstallations?.version ||
      stored.coreInstallations?.webVersion !== fresh.coreInstallations?.webVersion) return true;
  const storedAt = Date.parse(stored.observedAt);
  // NaN (missing or garbled stamp from an older build) counts as stale, so the
  // next poll repairs it instead of freezing forever.
  return !Number.isFinite(storedAt) || nowMs - storedAt >= RESTARTS_HEARTBEAT_MS;
}

/**
 * Pull /metrics from every online node in parallel and cache in Redis with
 * TTL 60s. Per-node failures are swallowed (we just won't have fresh metrics
 * for that node, the dashboard will show the previous sample until TTL or
 * "-" if it's the first run).
 *
 * Runs on a 15-second tick. Disabled / unreachable nodes are skipped, no
 * point hammering them.
 */
export async function pollNodeMetrics(): Promise<{ ok: number; failed: number }> {
  const nodes = await prisma.node.findMany({
    where: {
      deletedAt: null,
      status: { notIn: ['disabled', 'unreachable'] },
    },
    select: { id: true, address: true },
  });
  if (nodes.length === 0) return { ok: 0, failed: 0 };

  let ok = 0;
  let failed = 0;
  await Promise.all(
    nodes.map(async (node) => {
      try {
        const transport = new NodeTransport(node);
        const m = await transport.getMetrics();
        await redis.set(
          nodeMetricsKey(node.id),
          JSON.stringify(m),
          'EX',
          METRICS_TTL_SECONDS,
        );
        ok++;
      } catch {
        failed++;
      }
    }),
  );
  return { ok, failed };
}

async function checkOne(node: {
  id: string;
  name: string;
  address: string;
  /** Whether the panel has ever sent this node a chain block. See
   *  statusFromHealth: it decides whether a missing chain is a fault. */
  chainSentAt?: Date | null;
  certNotAfter?: Date | null;
  certFromHandshake?: boolean;
}): Promise<PollResult> {
  try {
    const transport = new NodeTransport(node);
    const res = await transport.healthcheck();
    // T7: capture the xray core version if the agent reported one (pre-T7
    // agents and non-xray nodes omit it, leaving coreVersion undefined).
    const xrayCore = res.cores.find((c) => c.name === 'xray');
    const coreVersion = xrayCore?.version || undefined;
    // Restart tally: prefer xray (the only core that arms the watchdog today),
    // but fall back to whichever core reported one. The agent contract allows
    // any subprocess-backed core to report, so hard-coding xray would leave the
    // field empty on a node whose other core started reporting.
    // ⚠ Single tally by design: when a second core actually arms a watchdog,
    // this becomes a list and `core` inside the object is what disambiguates.
    const restartCore = xrayCore?.restarts ? xrayCore : res.cores.find((c) => c.restarts);
    // 2026-08-04: restart tally, stamped with the observation time so the card
    // can show how fresh it is. `total` is recomputed rather than trusted, so a
    // malformed agent response can't produce a tally that contradicts itself.
    const raw = restartCore?.restarts;
    const coreRestarts: NodeCoreRestarts | undefined = raw
      ? {
          // `core` comes from the agent (which core these numbers are for);
          // fall back to the core's own name for agents built before that
          // field existed.
          core: raw.core || restartCore?.name || 'xray',
          total: raw.crash + raw.memory,
          crash: raw.crash,
          memory: raw.memory,
          lastAt: raw.lastAt,
          lastReason: raw.lastReason,
          sinceAt: raw.sinceAt,
          // Normalise 0 to absent. On the wire the agent means the same thing
          // by both ("no ceiling" / "not sampled"), and storing one of the two
          // spellings keeps consumers from having to check for each.
          memoryLimitBytes: raw.memoryLimitBytes || undefined,
          rssBytes: raw.rssBytes || undefined,
          observedAt: new Date().toISOString(),
        }
      : undefined;
    const verdict = statusFromHealth(res, { chainExpected: node.chainSentAt != null });
    return {
      ...verdict,
      // The whole answer, kept only when the message could not name the cause:
      // the poller logs it once per change of state.
      unnamedDetail: verdict.message === UNNAMED_DEGRADED ? res : undefined,
      coreVersion,
      coreRestarts,
      cores: observedCores(res.cores, new Date().toISOString(), res.arch, res.chainEngine, res.coreInstallations),
      // `null` and `undefined` are different answers here: null is "the node
      // answered and has no chain", undefined never reaches this line because
      // an unreachable node returns from the catch below.
      chain: res.chain ?? null,
      geo: res.geo ?? null,
      declaredEngines: res.declaredEngines,
      ...(await certEndOf(transport, node, res.certNotAfter)),
      ...(res.policy ? { policyDrawn: res.policy } : {}),
    };
  } catch (err) {
    if (err instanceof NodeRequestError) {
      return { status: 'unreachable', message: `${err.status} ${err.message}`.slice(0, 200) };
    }
    return {
      status: 'unreachable',
      message: (err instanceof Error ? err.message : String(err)).slice(0, 200),
    };
  }
}

/** A-232: the policy report as the panel keeps it: the agent's, plus when the
 *  panel last saw it (its own clock, beside the node's renderedAt). */
export type NodePolicyDrawnFact = NodePolicyDrawn & { observedAt: string };

/** Changed in content, or older than the heartbeat (observedAt must mean
 *  "seen recently"), the same rule as the core inventory. */
export function policyDrawnWorthWriting(stored: NodePolicyDrawnFact | null, fresh: NodePolicyDrawn, nowMs: number): boolean {
  if (!stored) return true;
  const { observedAt, ...was } = stored;
  if (JSON.stringify(was) !== JSON.stringify(fresh)) return true;
  const at = Date.parse(observedAt);
  return !Number.isFinite(at) || nowMs - at >= RESTARTS_HEARTBEAT_MS;
}

/** How often the end of an old agent's certificate is read off a handshake. */
const HANDSHAKE_CERT_REREAD_MS = 6 * 60 * 60 * 1000;
const handshakeCertReadAt = new Map<string, number>();

/** Test hook: forget when each node's certificate was last read off a handshake. */
export function _resetHandshakeCertReadsForTest(): void {
  handshakeCertReadAt.clear();
}

/**
 * The certificate's end for this poll (A-124, A-221). The agent's own field
 * when it sends one. Without it (an agent older than rotation) the end is read
 * off the leaf the node presents on a handshake of its own, marked as such:
 * that node cannot be renewed in place, but its operator can be told by when
 * to update the agent. The extra handshake is made when nothing is stored, and
 * then every six hours: the leaf of an old agent only changes by a reinstall.
 * A failed read keeps what is stored.
 */
async function certEndOf(
  transport: NodeTransport,
  node: { id: string; certNotAfter?: Date | null; certFromHandshake?: boolean },
  reported: string | undefined,
): Promise<{ certNotAfter?: Date; certFromHandshake?: boolean }> {
  const fromAgent = parseCertNotAfter(reported);
  if (fromAgent) return { certNotAfter: fromAgent, certFromHandshake: false };
  const last = handshakeCertReadAt.get(node.id);
  const stale = !node.certNotAfter || !node.certFromHandshake || last === undefined || Date.now() - last >= HANDSHAKE_CERT_REREAD_MS;
  if (!stale) return {};
  try {
    const presented = await transport.presentedCert();
    handshakeCertReadAt.set(node.id, Date.now());
    if (!Number.isFinite(presented.notAfter.getTime())) return {};
    return { certNotAfter: presented.notAfter, certFromHandshake: true };
  } catch {
    return {};
  }
}

/** The agent's RFC3339 certNotAfter, or undefined for absent or unreadable. */
export function parseCertNotAfter(raw: string | undefined): Date | undefined {
  if (!raw) return undefined;
  const at = new Date(raw);
  return Number.isFinite(at.getTime()) ? at : undefined;
}

/**
 * What a reachable node's answer means. Pure, so the rule can be read and
 * tested without a transport.
 */
export function statusFromHealth(
  res: {
    status: string;
    cores: { name: string; running: boolean; provisioned?: boolean }[];
    chain?: { running: boolean; error?: string } | null;
    reason?: string;
  },
  opts: { chainExpected?: boolean } = {},
): { status: 'online' | 'degraded'; message: string | null } {
  /**
   * The chain process, and the one condition that keeps this honest.
   *
   * Only a node the panel has actually SENT a chain block can be degraded for
   * not running one. Without that condition the day this field ships is the
   * day every node on the fleet turns red: nothing sends the block yet, so
   * every agent reports no chain, and "no chain" would read as "chain down".
   *
   * Checked BEFORE the `ok` shortcut on purpose. The agent's own verdict is
   * about its cores; it knows nothing about a block the panel sent, so a node
   * whose cores are fine and whose chain is dead answers `ok` and would be
   * called online while its cascade carries nobody.
   */
  if (opts.chainExpected && res.chain && !res.chain.running) {
    return {
      status: 'degraded',
      // The reason is a KEY the screen can switch on, and the engine's own
      // words follow it when there are any: the panel is bilingual and writes
      // the sentence, but "why" comes from the process that failed.
      message: `chain-process: ${res.chain.error || 'not running'}`.slice(0, 200),
    };
  }

  if (res.status === 'ok') {
    return { status: 'online', message: null };
  }
  {
    // node-agent reachable, but one of the protocol sub-cores isn't running.
    // A fresh node with no Profile+Binding yet reports its cores unprovisioned,
    // and those are idle by design rather than down - see the filter below.
    //
    // Name the cores that are down instead of dumping the raw payload. The dump
    // used to fit, then the restart tally (2026-08-04) landed inside the first
    // core's object and pushed everything informative past the 160-char cut: all
    // four nodes of the field fleet stored a message that ends mid-JSON, before
    // any core that is actually down. A truncated explanation is worse than a
    // short one, because it still looks like an explanation.
    // A core with `provisioned: false` was never configured, so it is idle by
    // design, not down. Absent means an agent older than the field: read as
    // configured, which is how this behaved before.
    const down = res.cores
      .filter((c) => !c.running && c.provisioned !== false)
      .map((c) => c.name);
    // The node is reachable and its cores are not. Until 2026-08-15 this stayed
    // `online` and said so only in the message, so an operator's node list
    // showed a green card while the cascade entry behind it served nobody: the
    // core had been dead for hours and nothing in the panel said a word. A
    // status is what people read; it has to carry this.
    //
    // Still not `unreachable`: the subscription's liveness filter is keyed on
    // that word, and a core being down is not a reason to pull the node's other
    // endpoints out of every subscriber's client.
    //
    // The node's own reason travels beside the cores (E37: the host's resolver
    // not answering, every core running). Put before the down cores when both
    // hold, so the 200-char cut drops a core's name and not the node's reason.
    const parts: string[] = [];
    if (res.reason) parts.push(res.reason);
    if (down.length) parts.push(`not running: ${down.join(', ')}`);
    return {
      status: 'degraded',
      // No core reports itself down, yet the agent called the node degraded.
      // Said in words (E38): the raw answer used to be the message, cut at 160
      // characters mid-JSON, which read as an explanation and explained
      // nothing. The answer itself goes to the log, once per change of state
      // (pollNodeStatuses), where somebody can read all of it.
      message: parts.length ? capStatusMessage(parts) : UNNAMED_DEGRADED,
    };
  }
}

/** The message of a node the agent calls degraded without naming why. */
export const UNNAMED_DEGRADED = 'agent reports degraded without a core reason';

/** The stored status message's length: the column and the card are sized for it. */
export const STATUS_MESSAGE_MAX = 200;

/**
 * Joins the parts of a status message and fits it into `limit` characters
 * without breaking a word (E38). Whole parts first; the part that no longer
 * fits is cut at its last whole `, ` item, so "not running: a, b, ..." never
 * ends inside a core's name; anything cut ends in "…". A message that fits is
 * returned as it was. Only a single item longer than the whole limit is cut
 * inside itself, since there is no boundary left to cut at.
 */
export function capStatusMessage(parts: string[], limit = STATUS_MESSAGE_MAX): string {
  const whole = parts.join('; ');
  if (whole.length <= limit) return whole;
  const room = limit - 1; // the ellipsis
  let out = '';
  for (const part of parts) {
    const next = out ? `${out}; ${part}` : part;
    if (next.length <= room) {
      out = next;
      continue;
    }
    const lead = out ? `${out}; ` : '';
    let taken = '';
    for (const item of part.split(', ')) {
      const candidate = taken ? `${taken}, ${item}` : item;
      if ((lead + candidate).length > room) break;
      taken = candidate;
    }
    if (taken) out = lead + taken;
    break;
  }
  if (!out) out = whole.slice(0, room);
  return `${out}…`;
}
