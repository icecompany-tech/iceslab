import type { EngineName } from '@iceslab/shared'
import type { Node } from '@/lib/old/nodes'
import { nodeCoreFit, type NodeCoreFit } from '@/lib/old/nodeCoreFit'

export type HostCompatibility =
  | { kind: 'unknown'; reason: 'selection' | 'not-reported'; fit: NodeCoreFit | null }
  | { kind: 'compatible'; fit: Extract<NodeCoreFit, { kind: 'drift' | 'present' }> }
  | { kind: 'incompatible'; fit: Extract<NodeCoreFit, { kind: 'missing' | 'refused' }> }

/**
 * Predict only what the inventory can prove. A missing inventory row is not a
 * refusal: older agents and nodes which have not reported are both unknown.
 * The server remains the final authority when the host is saved.
 */
export function hostCompatibility(
  node: Pick<Node, 'cores' | 'coreVersions'> | undefined,
  engine: EngineName | null | undefined,
): HostCompatibility {
  if (!node || !engine) return { kind: 'unknown', reason: 'selection', fit: null }
  const fit = nodeCoreFit(node, engine)
  if (fit.kind === 'silent') return { kind: 'unknown', reason: 'not-reported', fit }
  if (fit.kind === 'missing' || fit.kind === 'refused') return { kind: 'incompatible', fit }
  return { kind: 'compatible', fit }
}
