import type { Node } from '../../generated/prisma/client.js';

type SyncRow = Pick<Node, 'createdAt' | 'lastInboundSyncAt' | 'status' | 'desiredRevision' | 'appliedRevision' | 'configChangedAt'>;

/** Facts shared by the fleet list and the detailed sync-status response. */
export function nodeConfigSync(node: SyncRow) {
  return {
    lastInboundSyncAt: node.lastInboundSyncAt?.toISOString() ?? null,
    configChangedAt: (node.configChangedAt ?? node.createdAt).toISOString(),
    applied: node.lastInboundSyncAt != null && node.appliedRevision >= node.desiredRevision,
    online: node.status === 'online',
  };
}
