import { readStored, writeStored } from '@/lib/storage'
import { arr, bool, obj, optional, oneOf, str } from '@/lib/net/parse'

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
const isColumn = (value: string): value is ProfileColumn => (PROFILE_COLUMNS as readonly string[]).includes(value)

export function normalizeProfileColumnView(value: ReturnType<typeof parseStoredView> | null): ProfileColumnView {
  if (!value) return DEFAULT_PROFILE_COLUMN_VIEW
  const order = value.order.filter(isColumn)
  for (const column of PROFILE_COLUMNS) if (!order.includes(column)) order.push(column)
  const hidden = value.hidden.filter(isColumn).filter((column, index, list) => list.indexOf(column) === index && column !== 'name')
  return { order, hidden, density: value.density ?? (value.compact ? 'compact' : 'normal') }
}

export function loadProfileColumnView(): ProfileColumnView {
  return normalizeProfileColumnView(readStored(PROFILE_COLUMN_VIEW_KEY, parseStoredView))
}

export function saveProfileColumnView(view: ProfileColumnView): void {
  writeStored(PROFILE_COLUMN_VIEW_KEY, view)
}
