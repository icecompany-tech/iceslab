import { arr, obj, oneOf, optional, str } from '@/lib/net/parse'
import { readStored } from '@/lib/storage'
import { normalizeRegistryColumns } from '@/lib/registry/columns'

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
export function normalizeHostColumnOrder(order: readonly string[]): HostColumnId[] {
  return normalizeRegistryColumns(HOST_COLUMNS, order, [], 'host').order
}

export function loadHostColumnOrder(): HostColumnId[] {
  return loadHostColumnView().order
}

export function loadHostColumnView(): HostColumnView {
  const value = readStored(HOST_COLUMN_KEY, stored)
  const columns = normalizeRegistryColumns(HOST_COLUMNS, value?.order ?? HOST_COLUMNS, value?.hidden, 'host')
  return { ...columns, density: value?.density ?? 'normal' }
}
