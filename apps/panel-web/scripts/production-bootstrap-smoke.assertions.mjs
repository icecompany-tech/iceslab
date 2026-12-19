import { existsSync } from 'node:fs'
import { join } from 'node:path'

export const BOOTSTRAP_ERROR_MARKER = 'amneziawg-module'

export function isExpectedBootstrapError(pageErrors) {
  return pageErrors.some((message) => message.includes(BOOTSTRAP_ERROR_MARKER))
}

export function assertExistingDist(dist) {
  if (!existsSync(join(dist, 'index.html'))) throw new Error(`dist not found: ${dist}`)
  return dist
}
