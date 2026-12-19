import { readStored, writeStored } from '@/lib/storage'
import { arr, bool, obj, optional, oneOf, str } from '@/lib/net/parse'
import { normalizeRegistryColumns } from '@/lib/registry/columns'

export const PROFILE_COLUMNS = ['name', 'protocol', 'engine', 'hosts', 'nodes', 'users', 'enabled', 'created', 'updated', 'id'] as const
export type ProfileColumn = typeof PROFILE_COLUMNS[number]
export type ProfileDensity = 'normal' | 'compact' | 'relaxed'

export interface ProfileColumnView {
  order: ProfileColumn[]
  hidden: ProfileColumn[]
  density: ProfileDensity
}

export const DEFAULT_PROFILE_COLUMN_VIEW: ProfileColumnView = {
  order: [...PROFILE_COLUMNS],
  hidden: ['enabled', 'created', 'updated', 'id'],
  density: 'normal',
}

export const PROFILE_COLUMN_VIEW_KEY = 'iceslab:profiles-columns:v1'

const parseStoredView = obj({ order: arr(str), hidden: arr(str), compact: optional(bool), density: optional(oneOf(['normal', 'compact', 'relaxed'] as const)) })
export function normalizeProfileColumnView(value: ReturnType<typeof parseStoredView> | null): ProfileColumnView {
  if (!value) return DEFAULT_PROFILE_COLUMN_VIEW
  const columns = normalizeRegistryColumns(PROFILE_COLUMNS, value.order, value.hidden, 'name')
  return { ...columns, density: value.density ?? (value.compact ? 'compact' : 'normal') }
}

export function loadProfileColumnView(): ProfileColumnView {
  return normalizeProfileColumnView(readStored(PROFILE_COLUMN_VIEW_KEY, parseStoredView))
}

export function saveProfileColumnView(view: ProfileColumnView): void {
  writeStored(PROFILE_COLUMN_VIEW_KEY, view)
}
