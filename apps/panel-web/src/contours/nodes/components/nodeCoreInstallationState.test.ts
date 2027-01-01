import { afterEach, describe, expect, it } from 'vitest'
import { clearPendingInstallIntentsForTests, pendingKey, readPending, rememberPending } from './nodeCoreInstallationState'

const review = { target: { engine: 'xray', release: '1.2.3' }, requestId: 'op-1', mode: 'check' as const }

afterEach(() => clearPendingInstallIntentsForTests())

describe('node core installation pending intents', () => {
  it('expires an unanswered request after the session TTL', () => {
    const key = pendingKey('admin', 'n1')
    rememberPending(key, review, 1_000)
    expect(readPending(key, 1_000 + 9 * 60 * 1000)).toEqual(review)
    expect(readPending(key, 1_000 + 10 * 60 * 1000)).toBeNull()
  })

  it('keeps node and session intents isolated', () => {
    const n1 = pendingKey('admin', 'n1')
    const n2 = pendingKey('admin', 'n2')
    const otherAdmin = pendingKey('other-admin', 'n1')
    rememberPending(n1, review, 1_000)
    rememberPending(n2, { ...review, requestId: 'op-2' }, 1_000)
    expect(readPending(n1, 1_001)?.requestId).toBe('op-1')
    expect(readPending(n2, 1_001)?.requestId).toBe('op-2')
    expect(readPending(otherAdmin, 1_001)).toBeNull()
  })
})
