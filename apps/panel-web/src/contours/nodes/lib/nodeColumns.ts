import { arr, obj, str } from '@/lib/net/parse'
import { readStored } from '@/lib/storage'
import { moveRegistryColumn, normalizeRegistryColumns } from '@/lib/registry/columns'

export const NODE_COLUMNS = ['registryNode', 'cascade', 'address', 'engines', 'usersColumn', 'hostsColumn', 'today', 'cpu', 'ram', 'cert', 'registryState', 'region', 'disk', 'uptime', 'maxUsers', 'multiplier'] as const
export type NodeColumn = typeof NODE_COLUMNS[number]
export type NodeDensity = 'normal' | 'compact' | 'relaxed'

export interface NodeColumnView {
  order: NodeColumn[]
  hidden: NodeColumn[]
}

export const NODE_COLUMN_KEY = 'iceslab:node-columns:v1'
export const NODE_DENSITY_KEY = 'iceslab:node-density:v1'
export const DEFAULT_NODE_COLUMN_VIEW: NodeColumnView = {
  order: [...NODE_COLUMNS],
  hidden: NODE_COLUMNS.slice(11),
}

const stored = obj({ order: arr(str), hidden: arr(str) })
const densityStored = obj({ density: str })
export function normalizeNodeColumnView(value: { order: readonly string[]; hidden: readonly string[] } | null | undefined): NodeColumnView {
  return normalizeRegistryColumns(NODE_COLUMNS, value?.order, value?.hidden, 'registryNode')
}

export function loadNodeColumnView(): NodeColumnView {
  return normalizeNodeColumnView(readStored(NODE_COLUMN_KEY, stored))
}

export function loadNodeDensity(): NodeDensity {
  const value = readStored(NODE_DENSITY_KEY, densityStored)?.density
  return value === 'compact' || value === 'relaxed' ? value : 'normal'
}

export function visibleNodeColumns(view: NodeColumnView): NodeColumn[] {
  return view.order.filter((id) => !view.hidden.includes(id))
}

export function moveNodeColumn(view: NodeColumnView, source: NodeColumn, target: NodeColumn): NodeColumnView {
  return moveRegistryColumn(view, source, target)
}

export function autoNodePageSize(availableHeight: number, rowHeight = 46): number {
  if (!Number.isFinite(availableHeight) || availableHeight <= 0) return 10
  return Math.max(1, Math.floor(availableHeight / Math.max(1, rowHeight)))
}
