import assert from 'node:assert/strict'
import { randomBytes } from 'node:crypto'
import { existsSync, mkdtempSync, readFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { createRequire } from 'node:module'
import { tmpdir } from 'node:os'
import { extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { isAbortedLocalIconGet, staticFilePath } from './production-presence-static.mjs'

// Portable, loopback-only regression for the six Presence-4 Users scenarios.
// It intentionally exercises the built panel and a synthetic API only.
const product = fileURLToPath(new URL('..', import.meta.url))
const args = process.argv.slice(2)
let distArg = 'dist'
let browserName = 'chromium'
let positionalDist = false
let distFlagSeen = false
let browserFlagSeen = false
for (let index = 0; index < args.length; index += 1) {
  const arg = args[index]
  if (arg === '--dist') {
    const value = args[++index]
    if (!value || value.startsWith('--')) throw new Error('--dist requires a path')
    if (distFlagSeen || positionalDist) throw new Error('dist was specified more than once')
    distArg = value
    distFlagSeen = true
    continue
  }
  if (arg === '--browser') {
    const value = args[++index]
    if (!value || value.startsWith('--')) throw new Error('--browser requires a launcher')
    if (browserFlagSeen) throw new Error('browser was specified more than once')
    browserName = value
    browserFlagSeen = true
    continue
  }
  if (arg.startsWith('--')) throw new Error(`unknown option: ${arg}`)
  if (positionalDist || distFlagSeen) throw new Error('dist was specified more than once')
  distArg = arg
  positionalDist = true
}
const dist = resolve(product, distArg)
const { chromium, firefox, webkit } = createRequire(join(product, 'package.json'))('playwright')
const launchers = { chromium, firefox, webkit }
const launcher = launchers[browserName]
if (!launcher) throw new Error(`unknown browser launcher: ${browserName}`)
const browserCandidates = browserName === 'chromium'
  ? [
      process.env.CHROMIUM_PATH,
      process.env.PRESENCE_CHROMIUM,
      process.env.PRESENCE4_CHROMIUM,
      process.env.PLAYWRIGHT_CHROMIUM,
      chromium.executablePath(),
    ]
  : [process.env[`${browserName.toUpperCase()}_PATH`], launcher.executablePath()]
const browserPath = browserCandidates.filter(Boolean).find((candidate) => existsSync(candidate))

if (!existsSync(join(dist, 'index.html'))) throw new Error(`dist not found: ${dist}`)
const index = readFileSync(join(dist, 'index.html'), 'utf8')
const template = readFileSync(join(product, 'nginx.conf.template'), 'utf8')
const policy = template.match(/set \$csp_spa "([^"]+)"/)?.[1]
assert.ok(policy, 'Panel CSP is missing from nginx.conf.template')
const { fixture } = await import(new URL('./fixtures/users-paper.mjs', import.meta.url))
const BASE_NOW = Date.parse('2026-12-15T00:00:00Z')
const state = {
  now: BASE_NOW,
  traffic: false,
  deviceSeenAt: BASE_NOW - 3_600_000,
  httpFailure: false,
  requests: [],
}

function freshRow(lastOnlineAt) {
  const row = structuredClone(fixture(new URL('/api/users', 'http://127.0.0.1'), 13, false).users[0])
  Object.assign(row, {
    id: 'presence-user', shortId: 'pr4u01', username: 'presence_user', lastOnlineAt,
    lastConnectedNodeId: 'de-01', lastConnectedNodeName: 'de-01',
    firstConnectedAt: new Date(state.now - 86_400_000).toISOString(),
  })
  return row
}

function listBody(url) {
  const lastOnlineAt = state.traffic ? new Date(state.now - 15_000).toISOString() : new Date(state.now - 285_000).toISOString()
  const row = freshRow(lastOnlineAt)
  const search = url.searchParams.get('search')
  return search && !row.username.includes(search) ? { users: [], total: 0 } : { users: [row], total: 1 }
}

function apiReply(req) {
  const url = new URL(req.url(), 'http://127.0.0.1')
  const route = url.pathname
  const method = req.method()
  if (method !== 'GET') return [405, { error: 'METHOD_NOT_ALLOWED' }]
  if (method === 'GET' && route === '/api/users') {
    state.requests.push({ method, route })
    return [200, listBody(url)]
  }
  if (method === 'GET' && route === '/api/users/presence-user/hwid-devices') {
    state.requests.push({ method, route })
    return [200, { devices: [{ id: 'presence-device', hwid: 'synthetic-hwid', label: 'loopback', firstSeenAt: new Date(state.now - 7_200_000).toISOString(), lastSeenAt: new Date(state.deviceSeenAt).toISOString() }] }]
  }
  if (method === 'GET' && route === '/api/users/presence-user/endpoints') {
    state.requests.push({ method, route })
    return [200, { endpoints: [] }]
  }
  if (method === 'GET' && route === '/api/users/presence-user/delivery') {
    state.requests.push({ method, route })
    return [200, {}]
  }
  if (method === 'GET' && route === '/api/users/presence-user/optional') {
    return state.httpFailure ? [500, { error: 'SYNTHETIC_FAILURE' }] : [204, null]
  }
  const body = fixture(url, 13, false)
  return body === undefined ? [404, { error: 'NOT_FOUND' }] : [200, body]
}

const types = { '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.woff2': 'font/woff2', '.png': 'image/png' }
const server = createServer((req, res) => {
  const { pathname } = new URL(req.url, 'http://127.0.0.1')
  if (pathname === '/users') {
    const nonce = randomBytes(16).toString('hex')
    res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': policy.replaceAll('$request_id', nonce) })
    res.end(index.replace('__CSP_NONCE__', nonce))
    return
  }
  const file = req.method === 'GET' ? staticFilePath(dist, pathname) : null
  if (file) {
    res.setHeader('Content-Type', types[extname(file)] ?? 'application/octet-stream'); res.end(readFileSync(file)); return
  }
  res.writeHead(404).end()
})

const results = []
function count(route) { return state.requests.filter((request) => request.route === route).length }
function resetScenario() {
  state.now = BASE_NOW
  state.traffic = false
  state.deviceSeenAt = BASE_NOW - 3_600_000
  state.httpFailure = false
  state.requests = []
}
async function setVisibility(page, hidden) {
  await page.evaluate((value) => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => value ? 'hidden' : 'visible' })
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => value })
    document.dispatchEvent(new Event('visibilitychange'))
  }, hidden)
}
async function newPage(browser, origin, hidden = false) {
  const context = await browser.newContext({ viewport: { width: 1366, height: 768 }, locale: 'ru-RU', timezoneId: 'Europe/Moscow', reducedMotion: 'reduce' })
  if (hidden) await context.addInitScript(() => {
    Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' })
    Object.defineProperty(document, 'hidden', { configurable: true, get: () => true })
  })
  const page = await context.newPage()
  page.setDefaultTimeout(10_000)
  const failures = []
  const httpErrors = []
  const loadedIcons = new Set()
  page.on('requestfailed', (request) => {
    // A lazy local sprite can be aborted by page teardown after it was served.
    // It is not panel traffic. Keep API, external and mutating requests strict.
    if (!isAbortedLocalIconGet(request, origin, dist, loadedIcons, page.isClosed())) failures.push(`${request.method()} ${new URL(request.url()).pathname}`)
  })
  page.on('pageerror', (error) => failures.push(`PAGEERROR ${error.message}`))
  page.on('response', async (response) => {
    if (response.status() >= 400) httpErrors.push(`${response.request().method()} ${new URL(response.url()).pathname}`)
    const url = new URL(response.url())
    if (response.status() === 200 && url.origin === origin && /^\/assets\/icons-[\w.-]+\.svg$/.test(url.pathname)) {
      try { if ((await response.body()).length > 0) loadedIcons.add(url.pathname) } catch { /* the request failed and remains strict */ }
    }
  })
  await page.clock.setFixedTime(state.now)
  await context.route('**/*', async (route) => {
    const request = route.request(); const url = new URL(request.url())
    if (url.origin !== origin) return route.abort()
    if (!url.pathname.startsWith('/api/')) return route.continue()
    const [status, body] = apiReply(request)
    return route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) })
  })
  await page.goto(`${origin}/users`)
  try { await page.getByText('presence_user', { exact: true }).waitFor() }
  catch (error) {
    const body = await page.locator('body').innerText().catch(() => '')
    throw new Error(`${error.message}; body=${body.slice(0, 240)}; api=${JSON.stringify(state.requests.slice(-6))}`)
  }
  // The sprite is fetched lazily by <use href>.  Wait for the initial document
  // to settle before a reload/close can turn that request into a false
  // requestfailed event. HTTP errors remain recorded and are still asserted.
  await page.waitForLoadState('networkidle')
  return { context, page, failures, httpErrors }
}
async function reloadUsersPage(page) {
  await page.reload()
  await page.getByText('presence_user', { exact: true }).waitFor()
  await page.waitForLoadState('networkidle')
}
function assertNoErrors(failures, httpErrors) {
  assert.deepEqual(failures, [])
  assert.deepEqual(httpErrors, [])
}
async function openCard(page) {
  await page.getByText('presence_user', { exact: true }).click()
  const dialog = page.getByRole('dialog')
  await dialog.waitFor(); await page.getByText('Устройства', { exact: true }).waitFor(); await page.getByText('1 ч 0 мин назад', { exact: true }).waitFor()
  return dialog
}
async function scenario(name, fn) {
  try { await fn(); results.push({ name, status: 'PASS' }); console.log(`PASS ${name}`) }
  catch (error) { results.push({ name, status: 'FAIL', error: error instanceof Error ? error.message : String(error) }); console.log(`FAIL ${name}: ${error instanceof Error ? error.message : String(error)}`) }
}

await new Promise((ready) => server.listen(0, '127.0.0.1', ready))
const browser = await launcher.launch({ ...(browserPath ? { executablePath: browserPath } : {}), args: browserName === 'chromium' ? ['--disable-gpu', '--force-color-profile=srgb'] : [] })
const origin = `http://127.0.0.1:${server.address().port}`
try {
  await scenario('detail requests stop after Escape', async () => {
    resetScenario(); const { context, page, failures, httpErrors } = await newPage(browser, origin)
    try {
      await openCard(page)
      const opened = {
        devices: count('/api/users/presence-user/hwid-devices'),
        endpoints: count('/api/users/presence-user/endpoints'),
        delivery: count('/api/users/presence-user/delivery'),
      }
      await page.keyboard.press('Escape')
      await page.getByRole('dialog').waitFor({ state: 'hidden' })
      await page.clock.fastForward(31_000)
      await page.waitForTimeout(0)
      assert.equal(count('/api/users/presence-user/hwid-devices'), opened.devices)
      assert.equal(count('/api/users/presence-user/endpoints'), opened.endpoints)
      assert.equal(count('/api/users/presence-user/delivery'), opened.delivery)
      assertNoErrors(failures, httpErrors)
    } finally { await context.close() }
  })
  await scenario('HWID refreshes on visible transition and stops after close', async () => {
    resetScenario(); const { context, page, failures, httpErrors } = await newPage(browser, origin)
    try {
      await openCard(page)
      const initial = count('/api/users/presence-user/hwid-devices')
      state.deviceSeenAt = BASE_NOW - 60_000
      await setVisibility(page, true)
      await page.clock.fastForward(30_000)
      await page.waitForTimeout(0)
      assert.equal(count('/api/users/presence-user/hwid-devices'), initial)
      const refreshed = page.waitForRequest((request) => new URL(request.url()).pathname === '/api/users/presence-user/hwid-devices')
      await setVisibility(page, false)
      await refreshed
      await page.getByText('1 мин назад', { exact: true }).waitFor()
      assert.equal(count('/api/users/presence-user/hwid-devices'), initial + 1)
      await page.keyboard.press('Escape')
      await page.getByRole('dialog').waitFor({ state: 'hidden' })
      state.deviceSeenAt = BASE_NOW
      await page.clock.fastForward(30_000)
      await page.waitForTimeout(0)
      assert.equal(count('/api/users/presence-user/hwid-devices'), initial + 1)
      assertNoErrors(failures, httpErrors)
    } finally { await context.close() }
  })
  await scenario('stale server timestamp is not renewed by a local clock tick', async () => {
    resetScenario(); const { context, page, failures, httpErrors } = await newPage(browser, origin)
    try {
      const initial = count('/api/users')
      await page.getByText('Online', { exact: true }).waitFor()
      await page.clock.setSystemTime(new Date(BASE_NOW + 93_000))
      await reloadUsersPage(page)
      await reloadUsersPage(page)
      assert.ok(count('/api/users') >= initial + 2)
      await page.locator('td[data-col="connection"]').filter({ hasText: 'Offline' }).first().waitFor()
      assert.equal(state.traffic, false)
      assertNoErrors(failures, httpErrors)
    } finally { await context.close() }
  })
  await scenario('one HWID read does not make Offline user Online; traffic does', async () => {
    resetScenario(); const { context, page, failures, httpErrors } = await newPage(browser, origin)
    try {
      await page.clock.setSystemTime(new Date(BASE_NOW + 20_000))
      await reloadUsersPage(page)
      await page.locator('td[data-col="connection"]').filter({ hasText: 'Offline' }).first().waitFor()
      await openCard(page)
      assert.ok(count('/api/users/presence-user/hwid-devices') > 0)
      await page.keyboard.press('Escape'); await page.getByRole('dialog').waitFor({ state: 'hidden' })
      await page.locator('td[data-col="connection"]').filter({ hasText: 'Offline' }).first().waitFor()
      state.traffic = true
      await page.clock.setSystemTime(new Date(BASE_NOW + 113_000))
      await reloadUsersPage(page)
      await page.getByText('Online', { exact: true }).waitFor()
      assertNoErrors(failures, httpErrors)
    } finally { await context.close() }
  })
  await scenario('hidden tab does not poll the user list', async () => {
    resetScenario(); const { context, page, failures, httpErrors } = await newPage(browser, origin, true)
    try {
      const loaded = count('/api/users')
      await page.clock.fastForward(65_000)
      await page.waitForTimeout(0)
      assert.equal(count('/api/users'), loaded)
      assertNoErrors(failures, httpErrors)
    } finally { await context.close() }
  })
  await scenario('visible HWID polling refreshes once at 30 seconds', async () => {
    resetScenario(); const { context, page, failures, httpErrors } = await newPage(browser, origin)
    try {
      await openCard(page)
      const initial = count('/api/users/presence-user/hwid-devices')
      state.deviceSeenAt = BASE_NOW - 60_000
      await page.clock.fastForward(29_000)
      await page.waitForTimeout(0)
      assert.equal(count('/api/users/presence-user/hwid-devices'), initial)
      const refreshed = page.waitForRequest((request) => new URL(request.url()).pathname === '/api/users/presence-user/hwid-devices')
      await page.clock.fastForward(1_000)
      await refreshed
      await page.getByText('1 мин назад', { exact: true }).waitFor()
      assert.equal(count('/api/users/presence-user/hwid-devices'), initial + 1)
      assertNoErrors(failures, httpErrors)
    } finally { await context.close() }
  })
  await scenario('HTTP 500 on optional API is reported without query data', async () => {
    resetScenario()
    state.httpFailure = true
    const { context, page, httpErrors } = await newPage(browser, origin)
    try {
      const response = await page.evaluate(async () => {
        const result = await fetch('/api/users/presence-user/optional?probe=synthetic-secret')
        return result.status
      })
      assert.equal(response, 500)
      await page.waitForTimeout(0)
      assert.deepEqual(httpErrors, ['GET /api/users/presence-user/optional'])
      assert.equal(httpErrors.some((entry) => entry.includes('?')), false)
    } finally { await context.close() }
  })
} finally { await browser.close(); server.close() }

if (results.length !== 7 || results.slice(0, 6).some((result) => result.status !== 'PASS') || results[6]?.status !== 'PASS') {
  console.log(JSON.stringify({ browser: browser.version(), results }, null, 2))
  process.exitCode = 1
} else {
  console.log(`PASS 6/6 ${browserName[0].toUpperCase()}${browserName.slice(1)} (${browser.version()})`)
}
