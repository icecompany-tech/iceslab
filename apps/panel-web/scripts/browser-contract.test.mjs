import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { readFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import test from 'node:test'

const harness = await readFile(new URL('./browser-contract.mjs', import.meta.url), 'utf8')
const entry = await readFile(new URL('./browser-contract.entry.tsx', import.meta.url), 'utf8')

test('browser contract covers the five operator registries and the requested matrix', () => {
  for (const screen of ['users', 'hosts', 'profiles', 'nodes', 'cascades']) assert.match(harness, new RegExp(`['"]${screen}['"]`))
  for (const size of ['1366, 768', '1920, 1080', '390, 844']) assert.match(harness, new RegExp(size.replace(', ', '\\s*,\\s*')))
  assert.match(harness, /const locales = \['ru', 'en'\]/)
  for (const browser of ['chromium', 'firefox', 'webkit']) assert.match(harness, new RegExp(`name: '${browser}'`))
  for (const marker of ['alex_dev', 'Amsterdam', 'vless-1', 'nl-ams-01', 'a4-test']) assert.match(harness, new RegExp(marker))
  assert.match(harness, /unexpected API errors/)
  assert.match(harness, /getByText\(fixtureMarkers\[screen\], \{ exact: true \}\)/)
  assert.match(harness, /pendingApi\.size/)
  assert.match(harness, /no browser scenarios ran/)
  assert.match(harness, /incomplete matrix/)
  assert.match(harness, /requestfailed \$\{request\.method\(\)\} \$\{url\.pathname\}/)
  assert.doesNotMatch(harness, /requestfailed[^\n]*postData/)
})

test('browser contract rejects an unknown launcher before starting Vite', () => {
  const script = fileURLToPath(new URL('./browser-contract.mjs', import.meta.url))
  const result = spawnSync(process.execPath, [script], {
    env: { ...process.env, PANEL_BROWSER_BROWSERS: 'chromium,none', PANEL_BROWSER_PORT: '0' },
    encoding: 'utf8',
  })
  assert.notEqual(result.status, 0)
  assert.match(`${result.stdout}\n${result.stderr}`, /unknown browser launcher.*none/i)
  assert.doesNotMatch(`${result.stdout}\n${result.stderr}`, /VITE .*ready/i)
})

test('browser contract entry renders real pages behind a router and locale provider', () => {
  for (const component of ['UsersPage', 'HostsPage', 'ProfilesPage', 'NodesPage', 'CascadesPage']) assert.match(entry, new RegExp(`import ${component} from`))
  assert.match(entry, /<BrowserRouter>/)
  assert.match(entry, /<LocaleProvider locale=\{locale\}/)
})
