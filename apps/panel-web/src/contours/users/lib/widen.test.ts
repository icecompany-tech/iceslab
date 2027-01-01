import { describe, expect, it } from 'vitest'
import { widenedBy } from '@/contours/users/lib/widen'
import { ALL_SQUAD_ID } from '@/lib/domain/squads'
import type { Squad } from '@/lib/domain/squads'

const squad = (id: string, hostIds: string[], profileIds: string[]): Squad => ({ id, name: id, description: null, hostIds, profileIds, memberCount: 0, hwidDeviceLimit: null, routingPreset: null, customRoutingPresetId: null })
const all = [squad('n', ['h'], ['p']), squad('e', [], []), squad('w', [], ['p'])]

describe('adding to a wide squad', () => {
  it('asks when the user keeps a narrowed squad', () => {
    expect(widenedBy(['n'], ['n', 'w'], all)?.wide.id).toBe('w')
  })
  it('does not ask for a truly empty squad, an old membership or no narrowing', () => {
    expect(widenedBy(['n'], ['n', 'e'], all)).toBeNull()
    expect(widenedBy(['n', 'w'], ['n', 'w'], all)).toBeNull()
    expect(widenedBy([], ['e'], all)).toBeNull()
  })

  it('treats clearing every membership as the server-assigned All squad', () => {
    const withAll = [squad(ALL_SQUAD_ID, [], ['p']), ...all]
    expect(widenedBy(['n'], [], withAll)?.wide.id).toBe(ALL_SQUAD_ID)
  })

  it('warns about All even when the system squad was not returned', () => {
    const result = widenedBy(['e'], [], all)
    expect(result?.wide.id).toBe(ALL_SQUAD_ID)
    expect(result?.narrowed).toEqual([])
  })
})
