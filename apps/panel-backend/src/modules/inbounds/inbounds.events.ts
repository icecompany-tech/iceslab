import { eventBus } from '../../lib/infra/event-bus.js';
import { prisma } from '../../prisma.js';
import { enqueueNodePush } from './inbounds.queue.js';

/**
 * Register inbound-related event handlers.
 *
 * `inbound.{created,updated,deleted}` and `node.created` all collapse to a
 * single job: "recompute the full inbound set for this node and push it
 * through mTLS." Idempotent, re-firing for an unchanged set is a node-side
 * no-op, so we don't try to dedupe at the producer level.
 *
 * The job ID is per-node so multiple back-to-back inbound mutations on the
 * same node coalesce into one push instead of triggering N restarts.
 */
export function registerInboundEventHandlers(): void {
  const enqueue = (nodeId: string, reason: string, revisionRecorded = false): void => {
    console.log(`[event] ${reason}: enqueue applyInbounds for node ${nodeId}`);
    // A-162: the node's revision grows here, and the jobId coalesces a push
    // already queued. An edit during a running push of the same node is not
    // lost: the job acknowledges the revision it read at its start, and the
    // worker queues it again when it ends (enqueueNodePush, requeueIfMoved).
    void enqueueNodePush(nodeId, revisionRecorded).catch((err) =>
      console.error(`[event] ${reason}: enqueue for node ${nodeId} failed`, err),
    );
  };

  eventBus.on('inbound.created', ({ inboundId, nodeId }) => {
    enqueue(nodeId, `inbound.created ${inboundId}`);
    // Note: attaching the inbound to the "All" squad now happens
    // synchronously inside `createInbound` (same transaction as the row
    // insert) so subscriptions can see it immediately. No async upsert
    // here anymore.
  });
  eventBus.on('inbound.updated', ({ inboundId, nodeId }) => {
    enqueue(nodeId, `inbound.updated ${inboundId}`);
  });
  eventBus.on('inbound.deleted', ({ inboundId, nodeId }) => {
    enqueue(nodeId, `inbound.deleted ${inboundId}`);
  });

  // When a node is registered, also push its (currently empty) inbound set,
  // sets the node-agent into a known good state (no leftover from a previous
  // re-bootstrap) and exercises the auto-push pipeline immediately.
  eventBus.on('node.created', ({ nodeId, nodeName }) => {
    enqueue(nodeId, `node.created ${nodeName}`);
  });

  // node.updated → a config-affecting node field changed (the self-steal
  // REALITY domain). Re-push so the live node config tracks Node.domain
  // instead of drifting until an unrelated edit/restart fires.
  eventBus.on('node.updated', ({ nodeId, nodeName, revisionRecorded }) => {
    enqueue(nodeId, `node.updated ${nodeName}`, revisionRecorded);
  });

  // Э3: the node-level policy is rendered into the node's config, so an edited
  // rule does nothing until the node takes it. Every node running the policy
  // needs the push, including the ones that just LOST it (delete or detach):
  // their config has to be rewritten without the rules, or the node keeps
  // routing by a policy the operator has removed.
  eventBus.on('policy.changed', ({ policyId, nodeIds }) => {
    for (const nodeId of nodeIds) enqueue(nodeId, `policy.changed ${policyId}`);
  });

  // ───── Slice 27: Profile + Binding events ─────
  //
  // binding.* is per-(profile, node), only that node needs re-push.
  // profile.* changed shared config, every bound node needs re-push.

  // A-215: a host decides who reaches its inbound, so a change of hosts moves
  // the node's user reach; the push hands the users out again. A reorder
  // carries no node and changes no reach.
  eventBus.on('host.changed', ({ nodeId }) => {
    if (nodeId) enqueue(nodeId, 'host.changed');
  });
  eventBus.on('binding.created', ({ bindingId, nodeId }) => {
    enqueue(nodeId, `binding.created ${bindingId}`);
  });
  eventBus.on('binding.updated', ({ bindingId, nodeId }) => {
    enqueue(nodeId, `binding.updated ${bindingId}`);
  });
  eventBus.on('binding.deleted', ({ bindingId, nodeId }) => {
    enqueue(nodeId, `binding.deleted ${bindingId}`);
  });

  eventBus.on('profile.updated', ({ profileId }) => {
    void prisma.profileNodeBinding
      .findMany({ where: { profileId }, select: { nodeId: true } })
      .then((rows) => {
        const seen = new Set<string>();
        for (const r of rows) {
          if (seen.has(r.nodeId)) continue;
          seen.add(r.nodeId);
          enqueue(r.nodeId, `profile.updated ${profileId}`);
        }
      })
      .catch((err: unknown) =>
        console.error(`[event] profile.updated fan-out failed:`, err),
      );
  });

  eventBus.on('profile.deleted', ({ profileId, affectedNodeIds }) => {
    for (const nodeId of affectedNodeIds) {
      enqueue(nodeId, `profile.deleted ${profileId}`);
    }
  });

  // cascade.changed → re-push every node that is now or was a hop, so the xray
  // cascade fragments get injected (create/enable) or removed (disable/delete).
  // The cascade service computes the union of old+new hop nodes.
  eventBus.on('cascade.changed', ({ nodeIds }) => {
    for (const nodeId of nodeIds) {
      enqueue(nodeId, `cascade.changed`);
    }
  });

  eventBus.on('geo.rolledOut', ({ geoSetId, nodeIds }) => {
    for (const nodeId of nodeIds) enqueue(nodeId, `geo.rolledOut ${geoSetId}`);
  });
}
