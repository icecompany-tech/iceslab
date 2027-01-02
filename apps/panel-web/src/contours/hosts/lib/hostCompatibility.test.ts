import { describe, expect, it } from 'vitest'
import { hostCompatibility } from '@/contours/hosts/lib/hostCompatibility'

const report = (cores: object[]) => ({ observedAt: '2026-12-15T00:00:00Z', cores })
const node = (cores: object | null | undefined) => ({ cores, coreVersions: null }) as never

describe('hostCompatibility', () => {
  it('keeps missing inventory unknown rather than claiming incompatibility', () => {
    expect(hostCompatibility(node(null), 'xray')).toMatchObject({ kind: 'unknown', reason: 'not-reported' })
    expect(hostCompatibility(node(report([])), 'xray')).toMatchObject({ kind: 'unknown', reason: 'not-reported' })
    expect(hostCompatibility(undefined, 'xray')).toMatchObject({ kind: 'unknown', reason: 'selection' })
  })

  it('blocks a reported core which is explicitly not installed', () => {
    expect(hostCompatibility(node(report([{ name: 'xray', engine: 'xray', installed: false }])), 'xray')).toMatchObject({ kind: 'incompatible', fit: { kind: 'missing' } })
  })

  it('allows a reported installed core', () => {
    expect(hostCompatibility(node(report([{ name: 'xray', engine: 'xray', installed: true }])), 'xray')).toMatchObject({ kind: 'compatible', fit: { kind: 'present' } })
  })
})
