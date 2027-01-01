import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'

const script = readFileSync(fileURLToPath(new URL('./production-presence-smoke.mjs', import.meta.url)), 'utf8')

test('presence smoke is portable and requires a complete six-scenario run', () => {
  assert.match(script, /--dist/)
  assert.match(script, /results\.length !== 7/)
  assert.match(script, /HTTP 500 on optional API/)
  assert.match(script, /PASS 6\/6 \$\{browserName/)
  assert.match(script, /waitForLoadState\('networkidle'\)/)
  assert.match(script, /async function reloadUsersPage\(page\)/)
  assert.doesNotMatch(script, /C:\\\\Users\\\\|iceslab-blackhole\\\\apps\\\\panel-web/)
  assert.doesNotMatch(script, /request\.url\(\)\s*\+|console\.log\([^\n]*request\.url/)
  for (const name of [
    'detail requests stop after Escape',
    'HWID refreshes on visible transition and stops after close',
    'stale server timestamp is not renewed by a local clock tick',
    'one HWID read does not make Offline user Online; traffic does',
    'hidden tab does not poll the user list',
    'visible HWID polling refreshes once at 30 seconds',
  ]) assert.match(script, new RegExp(name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')))
})

test('presence smoke accepts an explicit shipped launcher while keeping Chromium default', () => {
  assert.match(script, /--browser/)
  assert.match(script, /browserName === 'chromium'/)
  assert.match(script, /unknown browser launcher/)
  assert.match(script, /firefox.*webkit/)
  assert.match(script, /let distArg = 'dist'/)
  assert.match(script, /positionalDist/)
  assert.match(script, /unknown option/)
})

test('presence smoke keeps API and mutating requests strict while allowing only shipped static GETs', () => {
  assert.match(script, /if \(method !== 'GET'\) return \[405/)
  assert.match(script, /isAbortedLocalIconGet\(request, origin, dist, loadedIcons, page\.isClosed\(\)\)/)
  assert.match(script, /req\.method === 'GET' \? staticFilePath\(dist, pathname\) : null/)
  assert.match(script, /loadedIcons, page\.isClosed\(\)/)
  assert.match(script, /await response\.body\(\)/)
})
