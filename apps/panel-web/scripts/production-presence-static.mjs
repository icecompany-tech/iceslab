import { lstatSync } from 'node:fs'
import { resolve, sep } from 'node:path'

const LOCAL_STATIC_PATH = /^\/(?:assets\/[\w.-]+|favicon\.svg)$/

export function staticFilePath(dist, pathname) {
  if (!LOCAL_STATIC_PATH.test(pathname)) return null
  const root = resolve(dist)
  const file = resolve(root, `.${pathname}`)
  if (file !== root && !file.startsWith(`${root}${sep}`)) return null
  try { return lstatSync(file).isFile() ? file : null } catch { return null }
}

export function isAbortedLocalIconGet(request, origin, dist, loadedIcons = new Set(), pageClosed = false) {
  if (request.method() !== 'GET') return false
  const url = new URL(request.url())
  if (url.origin !== origin || !/^\/assets\/icons-[\w.-]+\.svg$/.test(url.pathname)) return false
  if (request.failure?.()?.errorText !== 'net::ERR_ABORTED') return false
  if (!pageClosed && !loadedIcons.has(url.pathname)) return false
  return staticFilePath(dist, url.pathname) !== null
}
