import type { InstallTarget } from '@/lib/domain/nodeCoreInstall'

export type InstallationReview = { target: InstallTarget; requestId: string; mode?: 'submit' | 'check' }
type PendingIntent = { review: InstallationReview; savedAt: number }

const pendingIntents = new Map<string, PendingIntent>()
const PENDING_INTENT_TTL_MS = 10 * 60 * 1000
let sessionMarker: unknown = null

export function pendingKey(sessionId: string, nodeId: string) {
  return `${sessionId}\u0000${nodeId}`
}

export function readPending(key: string, nowMs: number): InstallationReview | null {
  const value = pendingIntents.get(key)
  if (!value) return null
  if (nowMs - value.savedAt >= PENDING_INTENT_TTL_MS) {
    pendingIntents.delete(key)
    return null
  }
  return value.review
}

export function rememberPending(key: string, review: InstallationReview, nowMs: number) {
  pendingIntents.set(key, { review, savedAt: nowMs })
}

export function forgetPending(key: string, requestId: string) {
  if (pendingIntents.get(key)?.review.requestId === requestId) pendingIntents.delete(key)
}

export function clearPendingInstallIntentsForTests() {
  pendingIntents.clear()
  sessionMarker = null
}

export function syncInstallationSession(session: unknown) {
  if (sessionMarker !== null && sessionMarker !== session) pendingIntents.clear()
  if (!session) pendingIntents.clear()
  sessionMarker = session ?? null
}
