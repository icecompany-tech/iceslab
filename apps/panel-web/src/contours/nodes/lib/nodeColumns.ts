import { arr, obj, str } from '@/lib/net/parse'
import { readStored } from '@/lib/storage'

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
const isNodeColumn = (value: string): value is NodeColumn => (NODE_COLUMNS as readonly string[]).includes(value)

export function normalizeNodeColumnView(value: { order: readonly string[]; hidden: readonly string[] } | null | undefined): NodeColumnView {
  const order: NodeColumn[] = []
  const seen = new Set<NodeColumn>()
  for (const id of value?.order ?? []) {
    if (isNodeColumn(id) && !seen.has(id)) {
      seen.add(id)
      order.push(id)
    }
  }
  for (const id of NODE_COLUMNS) if (!seen.has(id)) order.push(id)
  const hidden = (value?.hidden ?? []).filter(isNodeColumn).filter((id, index, all) => all.indexOf(id) === index && id !== 'registryNode')
  return { order, hidden }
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
  if (source === target) return view
  const order = view.order.filter((id) => id !== source)
  const index = order.indexOf(target)
  order.splice(index < 0 ? order.length : index, 0, source)
  return { ...view, order }
}

export function autoNodePageSize(availableHeight: number, rowHeight = 46): number {
  if (!Number.isFinite(availableHeight) || availableHeight <= 0) return 10
  return Math.max(1, Math.floor(availableHeight / Math.max(1, rowHeight)))
}
