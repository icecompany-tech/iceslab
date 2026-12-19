import { afterEach, describe, expect, it, vi } from 'vitest'
import { HOST_COLUMN_KEY, HOST_COLUMNS, loadHostColumnView, normalizeHostColumnOrder } from '@/contours/hosts/lib/columns'

afterEach(() => vi.unstubAllGlobals())

describe('host column preferences', () => {
  it('normalizes unknown, duplicate and missing columns without changing the v1 key', () => {
    expect(normalizeHostColumnOrder(['profile', 'profile', 'unknown', 'host'])).toEqual([
      'profile', 'host', 'address', 'protocol', 'node', 'squads', 'users', 'state',
    ])
  })

  it('reads legacy order and defaults new preferences independently', () => {
    const storage = new Map([[HOST_COLUMN_KEY, JSON.stringify({ order: ['state', 'host'] })]])
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key),
    })
    expect(loadHostColumnView()).toEqual({
      order: ['state', ...HOST_COLUMNS.filter((id) => id !== 'state')],
      hidden: [],
      density: 'normal',
    })
  })

  it('rejects malformed stored preferences and never hides the host column', () => {
    const storage = new Map([[HOST_COLUMN_KEY, JSON.stringify({ order: ['host'], hidden: ['host', 'address'], density: 'wide' })]])
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key),
    })
    expect(loadHostColumnView()).toEqual({ order: [...HOST_COLUMNS], hidden: [], density: 'normal' })
  })

  it('keeps valid hidden columns but filters the required host column', () => {
    const storage = new Map([[HOST_COLUMN_KEY, JSON.stringify({ order: ['host', 'address'], hidden: ['host', 'address'], density: 'compact' })]])
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key),
    })
    expect(loadHostColumnView()).toEqual({ order: [...HOST_COLUMNS], hidden: ['address'], density: 'compact' })
  })
})
