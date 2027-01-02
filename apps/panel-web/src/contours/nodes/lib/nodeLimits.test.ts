import { describe, expect, it } from 'vitest'
import { MAX_USERS, parseMaxUsers } from '@/contours/nodes/lib/nodeLimits'

describe('node distribution weight', () => {
  it('keeps the server boundary and empty default', () => {
    expect(MAX_USERS).toBe(100_000)
    expect(parseMaxUsers('')).toEqual({ ok: true, value: null })
    expect(parseMaxUsers('1')).toEqual({ ok: true, value: 1 })
    expect(parseMaxUsers('100000')).toEqual({ ok: true, value: 100_000 })
  })

  it.each(['0', '100001', '1.5', '1e3', '-1', 'NaN'])('refuses %s', (value) => {
    expect(parseMaxUsers(value)).toEqual({ ok: false })
  })
})
