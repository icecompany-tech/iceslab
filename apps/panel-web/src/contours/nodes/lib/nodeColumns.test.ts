import { describe, expect, it } from 'vitest'
import { autoNodePageSize, DEFAULT_NODE_COLUMN_VIEW, moveNodeColumn, normalizeNodeColumnView, visibleNodeColumns } from '@/contours/nodes/lib/nodeColumns'

describe('node column layout', () => {
  it('keeps the registry column visible and fills missing columns', () => {
    const view = normalizeNodeColumnView({ order: ['address', 'registryNode', 'address'], hidden: ['registryNode', 'address'] })
    expect(view.order).toHaveLength(16)
    expect(view.hidden).toEqual(['address'])
    expect(visibleNodeColumns(view)[0]).toBe('registryNode')
  })

  it('moves headers without changing visibility', () => {
    const next = moveNodeColumn(DEFAULT_NODE_COLUMN_VIEW, 'address', 'registryState')
    expect(next.order.indexOf('address')).toBeLessThan(next.order.indexOf('registryState'))
    expect(next.hidden).toEqual(DEFAULT_NODE_COLUMN_VIEW.hidden)
  })

  it('fits complete rows in the available parent height', () => {
    expect(autoNodePageSize(460, 46)).toBe(10)
    expect(autoNodePageSize(20, 46)).toBe(1)
    expect(autoNodePageSize(0, 46)).toBe(10)
  })
})
