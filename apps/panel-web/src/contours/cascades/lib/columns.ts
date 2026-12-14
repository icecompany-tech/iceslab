import { readStored } from '@/lib/storage'

export const CASCADE_COLUMNS = ['cascade', 'hops', 'path', 'reach', 'today', 'push'] as const
export type CascadeColumnId = typeof CASCADE_COLUMNS[number]

export interface CascadeColumnView {
  order: CascadeColumnId[]
  hidden: CascadeColumnId[]
}

export const CASCADE_COLUMN_VIEW_KEY = 'iceslab:cascade-columns:v1'
export const DEFAULT_CASCADE_COLUMN_VIEW: CascadeColumnView = {
  order: [...CASCADE_COLUMNS],
  hidden: [],
}

const isColumn = (value: string): value is CascadeColumnId => (CASCADE_COLUMNS as readonly string[]).includes(value)

export function loadCascadeColumnView(): CascadeColumnView {
  const stored = readStored(CASCADE_COLUMN_VIEW_KEY, (value) => {
    if (!value || typeof value !== 'object') throw new Error('invalid cascade column view')
    const candidate = value as { order?: unknown; hidden?: unknown }
    if (!Array.isArray(candidate.order) || !Array.isArray(candidate.hidden)) throw new Error('invalid cascade column view')
    return {
      order: candidate.order.filter((id): id is CascadeColumnId => typeof id === 'string' && isColumn(id)),
      hidden: candidate.hidden.filter((id): id is CascadeColumnId => typeof id === 'string' && isColumn(id)),
    }
  })
  if (!stored) return DEFAULT_CASCADE_COLUMN_VIEW
  const order = [...stored.order]
  for (const id of CASCADE_COLUMNS) if (!order.includes(id)) order.push(id)
  const hidden = stored.hidden.filter((id) => order.includes(id))
  return { order, hidden }
}

export function visibleCascadeColumns(view: CascadeColumnView): CascadeColumnId[] {
  return view.order.filter((id) => !view.hidden.includes(id))
}
