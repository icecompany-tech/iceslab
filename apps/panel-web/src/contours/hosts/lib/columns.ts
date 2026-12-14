import { arr, obj, str } from '@/lib/net/parse'
import { readStored } from '@/lib/storage'

export type HostColumnId = 'host' | 'address' | 'profile' | 'protocol' | 'node' | 'squads' | 'users' | 'state'

export const HOST_COLUMNS: readonly HostColumnId[] = ['host', 'address', 'profile', 'protocol', 'node', 'squads', 'users', 'state']
export const HOST_COLUMN_KEY = 'iceslab:host-columns:v1'

const stored = obj({ order: arr(str) })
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
  const value = readStored(HOST_COLUMN_KEY, stored)
  return normalizeHostColumnOrder(value?.order ?? HOST_COLUMNS)
}
