import { ALL_SQUAD_ID, narrowingFact, squadReach, type Squad } from '@/lib/domain/squads'

/** Adding a user to a wide squad (profiles, no host restriction) lifts the
 * narrowing of their other squads. A truly empty squad has no such effect. */
export function widenedBy(before: readonly string[], after: readonly string[], squads: readonly Squad[]): { wide: Squad; narrowed: Squad[] } | null {
  // The membership endpoint assigns All when the submitted list is empty.
  // Keep an explicit empty squad distinct: it remains in `after` and therefore
  // does not normalize to All.
  const effectiveBefore = before.length > 0 ? before : [ALL_SQUAD_ID]
  const effectiveAfter = after.length > 0 ? after : [ALL_SQUAD_ID]
  const added = effectiveAfter.filter((id) => !effectiveBefore.includes(id))
  const removedToEmpty = before.length > 0 && after.length === 0 && !before.includes(ALL_SQUAD_ID)
  const wide = squads.find((s) => added.includes(s.id) && (s.id === ALL_SQUAD_ID || squadReach(s) === 'wide')) ?? (removedToEmpty ? {
    id: ALL_SQUAD_ID,
    name: 'All',
    description: null,
    hostIds: [],
    profileIds: [],
    memberCount: 0,
    hwidDeviceLimit: null,
    routingPreset: null,
    customRoutingPresetId: null,
  } satisfies Squad : undefined)
  const currentNarrowed = narrowingFact(effectiveAfter, squads).narrowed
  const previousNarrowed = narrowingFact(effectiveBefore, squads).narrowed
  const narrowed = currentNarrowed.length > 0 ? currentNarrowed : previousNarrowed.filter((s) => s.id !== wide?.id)
  return wide && (narrowed.length > 0 || wide.id === ALL_SQUAD_ID) ? { wide, narrowed } : null
}
