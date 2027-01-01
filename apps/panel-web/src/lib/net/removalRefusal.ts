import { isApiError } from '@/lib/net/errors'

/**
 * U2: destructive catalog operations can be refused when removing the last
 * selected host would widen a squad.  Keep the machine list intact so the UI
 * can name every affected squad and never silently retry or bypass the refusal.
 */
export function hostSelectionRequired(err: unknown): string[] | null {
  if (!isApiError(err) || err.status !== 409 || err.code !== 'HOST_SELECTION_REQUIRED') return null
  const body = err.body
  if (!body || typeof body !== 'object' || !('squadIds' in body)) return null
  const values = (body as { squadIds?: unknown }).squadIds
  if (!Array.isArray(values)) return null
  const ids = values.filter((value): value is string => typeof value === 'string' && value.trim() !== '')
  return ids.length === values.length && ids.length > 0 ? ids : null
}
