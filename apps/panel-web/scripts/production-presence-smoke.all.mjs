import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const args = process.argv.slice(2)
const raw = process.env.PRESENCE_BROWSERS
const requested = raw === undefined ? ['chromium'] : raw.split(',').map((value) => value.trim()).filter(Boolean)
if (requested.length === 0) throw new Error('PRESENCE_BROWSERS must name at least one browser')
const supported = new Set(['chromium', 'firefox', 'webkit'])
const unknown = [...new Set(requested.filter((name) => !supported.has(name)))]
if (unknown.length) throw new Error(`unknown browser launcher(s): ${unknown.join(', ')}`)
const launchers = [...new Set(requested)]
const smoke = fileURLToPath(new URL('./production-presence-smoke.mjs', import.meta.url))
const childEnv = { ...process.env }
delete childEnv.PRESENCE_BROWSERS

for (const name of launchers) {
  const result = spawnSync(process.execPath, [smoke, '--browser', name, ...args], { stdio: 'inherit', env: childEnv })
  assert.equal(result.error, undefined, `${name} child failed to start: ${result.error?.message}`)
  assert.equal(result.status, 0, `${name} child exited with ${result.status}`)
}
console.log(`PASS launchers ${launchers.join(',')}`)
