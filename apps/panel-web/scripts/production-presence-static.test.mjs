import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, rmSync, symlinkSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { tmpdir } from 'node:os'
import { test } from 'node:test'
import { isAbortedLocalIconGet, staticFilePath } from './production-presence-static.mjs'

const request = (method, url, errorText = null) => ({
  method: () => method,
  url: () => url,
  failure: () => errorText === null ? null : { errorText },
})

test('accepts only existing same-origin GET static files from dist', () => {
  const dist = mkdtempSync(join(tmpdir(), 'presence-static-'))
  try {
    mkdirSync(join(dist, 'assets'))
    writeFileSync(join(dist, 'assets', 'icons-synthetic.svg'), '<svg />')
    writeFileSync(join(dist, 'assets', 'app-synthetic.js'), 'export {}')
    const origin = 'http://127.0.0.1:4173'
    assert.ok(staticFilePath(dist, '/assets/icons-synthetic.svg'))
    assert.equal(isAbortedLocalIconGet(request('GET', `${origin}/assets/icons-synthetic.svg`, 'net::ERR_ABORTED'), origin, dist), false)
    assert.equal(isAbortedLocalIconGet(request('GET', `${origin}/assets/icons-synthetic.svg`, 'net::ERR_ABORTED'), origin, dist, new Set(['/assets/icons-synthetic.svg'])), true)
    assert.equal(isAbortedLocalIconGet(request('GET', `${origin}/assets/icons-synthetic.svg`, 'net::ERR_ABORTED'), origin, dist, new Set(), true), true)
    assert.equal(isAbortedLocalIconGet(request('GET', `${origin}/assets/missing.svg`, 'net::ERR_ABORTED'), origin, dist), false)
    assert.equal(isAbortedLocalIconGet(request('GET', `${origin}/assets/icons-synthetic.svg`, 'net::ERR_FAILED'), origin, dist), false)
    assert.equal(isAbortedLocalIconGet(request('GET', `${origin}/assets/app-synthetic.js`, 'net::ERR_ABORTED'), origin, dist), false)
    assert.equal(isAbortedLocalIconGet(request('GET', `http://localhost:4173/assets/icons-synthetic.svg`, 'net::ERR_ABORTED'), origin, dist), false)
    assert.equal(isAbortedLocalIconGet(request('POST', `${origin}/assets/icons-synthetic.svg`, 'net::ERR_ABORTED'), origin, dist), false)
    assert.equal(isAbortedLocalIconGet(request('GET', `${origin}/api/unknown`, 'net::ERR_ABORTED'), origin, dist), false)
    assert.equal(staticFilePath(dist, '/assets/../index.html'), null)
    try {
      symlinkSync(join(dist, 'assets', 'icons-synthetic.svg'), join(dist, 'assets', 'icons-link.svg'))
      assert.equal(staticFilePath(dist, '/assets/icons-link.svg'), null)
    } catch (error) {
      assert.equal(error.code, 'EPERM')
    }
  } finally {
    rmSync(dist, { recursive: true, force: true })
  }
})
