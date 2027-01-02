import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { spawnSync } from 'node:child_process'
import test from 'node:test'
import { fileURLToPath } from 'node:url'

const dispatcher = fileURLToPath(new URL('./production-presence-smoke.all.mjs', import.meta.url))

for (const value of ['', 'none', 'chromium,none']) {
  test(`rejects invalid launcher list before child launch: ${JSON.stringify(value)}`, () => {
    const result = spawnSync(process.execPath, [dispatcher], { env: { ...process.env, PRESENCE_BROWSERS: value }, encoding: 'utf8' })
    assert.notEqual(result.status, 0)
    assert.doesNotMatch(`${result.stdout}\n${result.stderr}`, /PASS 6\/6/)
  })
}

test('preserves --dist and reports a child failure', () => {
  const result = spawnSync(process.execPath, [dispatcher, '--dist', 'missing-go112-dist'], {
    env: { ...process.env, PRESENCE_BROWSERS: 'chromium' },
    encoding: 'utf8',
  })
  assert.notEqual(result.status, 0)
  assert.match(`${result.stdout}\n${result.stderr}`, /child exited|dist not found/i)
})

test('rejects unknown child options before opening a browser', () => {
  const result = spawnSync(process.execPath, [dispatcher, '--bogus'], { encoding: 'utf8' })
  assert.notEqual(result.status, 0)
  assert.match(`${result.stdout}\n${result.stderr}`, /unknown option: --bogus/i)
})

test('keeps Chromium as the default and exposes the shipped launchers', () => {
  const script = readFileSync(dispatcher, 'utf8')
  assert.match(script, /raw === undefined \? \['chromium'\]/)
  assert.match(script, /chromium.*firefox.*webkit/)
  assert.match(script, /\.\.\.args/)
})
