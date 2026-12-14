import { arr, obj, oneOf, optional, str } from '@/lib/net/parse'
import { readStored } from '@/lib/storage'

export type HostColumnId = 'host' | 'address' | 'profile' | 'protocol' | 'node' | 'squads' | 'users' | 'state'
export type HostDensity = 'compact' | 'normal' | 'relaxed'

export interface HostColumnView {
  order: HostColumnId[]
  hidden: HostColumnId[]
  density: HostDensity
}

export const HOST_COLUMNS: readonly HostColumnId[] = ['host', 'address', 'profile', 'protocol', 'node', 'squads', 'users', 'state']
export const HOST_COLUMN_KEY = 'iceslab:host-columns:v1'

export const DEFAULT_HOST_COLUMN_VIEW: HostColumnView = { order: [...HOST_COLUMNS], hidden: [], density: 'normal' }
const stored = obj({ order: arr(str), hidden: optional(arr(str)), density: optional(oneOf(['compact', 'normal', 'relaxed'] as const)) })
const isHostColumn = (id: string): id is HostColumnId => (HOST_COLUMNS as readonly string[]).includes(id)

export function normalizeHostColumnOrder(order: readonly string[]): HostColumnId[] {
  const seen = new Set<HostColumnId>()
  const next: HostColumnId[] = []
  for (const id of order) {
    if (isHostColumn(id) && !seen.has(id)) {
      seen.add(id)
      next.push(id)
    }
  }
  for (const id of HOST_COLUMNS) if (!seen.has(id)) next.push(id)
  return next
}

export function loadHostColumnOrder(): HostColumnId[] {
  return loadHostColumnView().order
}

export function loadHostColumnView(): HostColumnView {
  const value = readStored(HOST_COLUMN_KEY, stored)
  const order = normalizeHostColumnOrder(value?.order ?? HOST_COLUMNS)
  const hidden = (value?.hidden ?? []).filter(isHostColumn).filter((id) => id !== 'host')
  return { order, hidden: [...new Set(hidden)], density: value?.density ?? 'normal' }
}
