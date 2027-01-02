import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { mkdir } from 'node:fs/promises'
import { createRequire } from 'node:module'
import { fileURLToPath } from 'node:url'
import { newCascadeReview, readCascadeReview, writeCascadeReview } from './fixtures/cascades-paper.mjs'
import { newReviewUsers, reviewUsersReply } from './fixtures/review-users.mjs'
import { newHostReview, hostReviewReply } from './fixtures/hosts-paper.mjs'
import { newProfileReview, profileReviewReply } from './fixtures/profiles-paper.mjs'
import { createReviewNode, newNodesReview, nodesReviewReply } from './fixtures/nodes-paper.mjs'
import { readPanel } from './fixtures/panel-review.mjs'

const require = createRequire(import.meta.url)
const { chromium, firefox, webkit } = require('playwright')
const port = Number(process.env.PANEL_BROWSER_PORT ?? 4177)
const out = process.env.PANEL_BROWSER_SCREENSHOTS ?? 'browser-artifacts'
const screens = (process.env.PANEL_BROWSER_SCREENS ?? 'users,hosts,profiles,nodes,cascades').split(',').filter(Boolean)
const viewports = [[1366, 768], [1920, 1080], [390, 844]]
const locales = ['ru', 'en']
const allBrowserSpecs = [
  { name: 'chromium', launcher: chromium, options: { args: ['--disable-gpu', '--force-color-profile=srgb'] } },
  { name: 'firefox', launcher: firefox, options: {} },
  { name: 'webkit', launcher: webkit, options: {} },
]
const requestedBrowsers = (process.env.PANEL_BROWSER_BROWSERS ?? 'chromium,firefox,webkit').split(',').filter(Boolean)
const browserSpecs = allBrowserSpecs.filter((spec) => requestedBrowsers.includes(spec.name))
const expected = {
  users: { ru: /Юзер|Создать/, en: /User|Create/ }, hosts: { ru: /Хост|Профиль/, en: /Host|Profile/ },
  profiles: { ru: /VLESS|Hysteria|AmneziaWG|Создать/, en: /VLESS|Hysteria|AmneziaWG|Create/ }, nodes: { ru: /Нод|Каскад/, en: /Node|Cascade/ },
  cascades: { ru: /Каскад|Вход/, en: /Cascade|Entry/ },
}
const fixtureMarkers = { users: 'alex_dev', hosts: 'Amsterdam', profiles: 'vless-1', nodes: 'nl-ams-01', cascades: 'a4-test' }
const json = (route, status, value) => route.fulfill({ status, contentType: 'application/json; charset=utf-8', body: JSON.stringify(value) })
const pathIsPreview = (url) => url.pathname === '/api/settings/subscription/preview-url' || url.pathname.startsWith('/api/settings/subscription/preview/')

function stateFor(screen) {
  return { screen, users: newReviewUsers(), hosts: newHostReview(), profiles: newProfileReview(), nodes: screen === 'cascades' ? newCascadeReview() : newNodesReview() }
}
async function bodyOf(request) {
  if (!request.postData()) return {}
  try { return request.postDataJSON() } catch { return {} }
}
async function replyFor(state, method, url, body) {
  const path = url.pathname
  if (state.screen === 'users') { const result = reviewUsersReply(state.users, method, url, body); if (result) return result }
  if (state.screen === 'hosts') { const result = hostReviewReply(state.hosts, method, url, body); if (result) return result }
  if (state.screen === 'profiles') { const result = profileReviewReply(state.profiles, method, url, body); if (result) return result }
  if (state.screen === 'nodes') {
    if (method === 'POST' && path === '/api/nodes') return createReviewNode(state.nodes, body)
    const value = nodesReviewReply(state.nodes, path, url.searchParams); if (value !== undefined) return [200, value]
  }
  if (state.screen === 'cascades') {
    if (['POST', 'PUT', 'DELETE'].includes(method) && /^\/api\/cascades(?:\/[^/]+)?$/.test(path)) return writeCascadeReview(state.nodes, method, path, body)
    const value = readCascadeReview(state.nodes, path); if (value !== undefined) return [200, value]
  }
  const value = readPanel(url)
  return value === undefined ? null : [200, value]
}
async function installApi(page, state, origin) {
  await page.route('**/*', async (route) => {
    if (new URL(route.request().url()).origin === origin) return route.continue()
    return route.abort()
  })
  await page.route('**/api/**', async (route) => {
    const request = route.request(); const url = new URL(request.url()); const method = request.method(); const body = await bodyOf(request)
    if (pathIsPreview(url)) {
      if (url.pathname.endsWith('/preview-url')) return json(route, 200, { url: '/api/settings/subscription/preview/synthetic?lang=en' })
      return route.fulfill({ status: 200, contentType: 'text/html', body: '<!doctype html><title>Synthetic subscription preview</title><p>Synthetic preview</p>' })
    }
    const result = await replyFor(state, method, url, body)
    if (!result) return json(route, 404, { error: 'SYNTHETIC_NOT_FOUND', path: url.pathname })
    if (result[0] === 204) return route.fulfill({ status: 204 })
    return json(route, result[0], result[1])
  })
}
async function runScreen(browser, browserName, screen, locale, width, height, output) {
  const context = await browser.newContext({ viewport: { width, height }, locale: locale === 'ru' ? 'ru-RU' : 'en-US', timezoneId: 'Europe/Moscow', reducedMotion: 'reduce', deviceScaleFactor: 1 })
  const page = await context.newPage(); const errors = []; const failed = []; const apiErrors = []; const pendingApi = new Set()
  page.setDefaultNavigationTimeout(60_000)
  page.on('request', (request) => { if (new URL(request.url()).pathname.startsWith('/api/')) pendingApi.add(request) })
  page.on('requestfinished', (request) => pendingApi.delete(request)); page.on('requestfailed', (request) => {
    pendingApi.delete(request)
    const url = new URL(request.url())
    if (url.pathname.startsWith('/api/')) apiErrors.push(`requestfailed ${request.method()} ${url.pathname}`)
  })
  page.on('pageerror', (error) => errors.push(error.message)); page.on('response', (response) => {
    const url = new URL(response.url())
    if (response.status() >= 500) failed.push(`${response.status()} ${url.pathname}`)
    if (url.pathname.startsWith('/api/') && response.status() >= 400) apiErrors.push(`${response.status()} ${url.pathname}`)
  })
  try {
    const origin = `http://127.0.0.1:${port}`
    await installApi(page, stateFor(screen), origin)
    await page.goto(`${origin}/browser-contract.html?screen=${screen}&lang=${locale}`, { waitUntil: 'domcontentloaded' })
    const fixtureRecord = page.getByText(fixtureMarkers[screen], { exact: true }).first()
    await fixtureRecord.waitFor({ state: 'visible', timeout: 15_000 })
    const apiDeadline = Date.now() + 15_000
    while (pendingApi.size > 0 && Date.now() < apiDeadline) await new Promise((resolve) => setTimeout(resolve, 50))
    assert.equal(pendingApi.size, 0, `${browserName}/${screen}/${locale} API did not settle: ${pendingApi.size} request(s)`)
    await page.waitForFunction(() => document.body.innerText.trim().length > 24)
    const text = await page.locator('body').innerText()
    assert.ok(expected[screen][locale].test(text), `${screen}/${locale} did not render its localized registry: ${JSON.stringify(text.slice(0, 300))}`)
    assert.equal(await fixtureRecord.isVisible(), true, `${screen}/${locale} fixture record is not visible: ${fixtureMarkers[screen]}`)
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth), true, `${screen}/${locale} overflows viewport`)
    assert.equal(errors.length, 0, `${browserName}/${screen}/${locale} page errors: ${errors.join('; ')}`); assert.equal(failed.length, 0, `${browserName}/${screen}/${locale} failed responses: ${failed.join('; ')}`)
    assert.equal(apiErrors.length, 0, `${browserName}/${screen}/${locale} unexpected API errors: ${apiErrors.join('; ')}`)
    await page.screenshot({ path: `${output}/${browserName}-${screen}-${locale}-${width}x${height}.png`, fullPage: true, animations: 'disabled', caret: 'hide' })
    return { browser: browserName, screen, locale, width, height, status: 'PASS' }
  } finally { await page.close(); await context.close() }
}

async function runHarness() {
await mkdir(out, { recursive: true })
const viteBin = fileURLToPath(new URL('../node_modules/vite/bin/vite.js', import.meta.url))
const vite = spawn(process.execPath, [viteBin, '--host', '127.0.0.1', '--port', String(port), '--strictPort'], { stdio: 'inherit', cwd: fileURLToPath(new URL('..', import.meta.url)) })
const stop = () => { if (!vite.killed) vite.kill() }; process.on('SIGINT', stop); process.on('SIGTERM', stop)
const results = []
const skips = []
try {
  const origin = `http://127.0.0.1:${port}`
  let ready = false
  for (let attempt = 0; attempt < 60 && !ready; attempt++) {
    try { ready = (await fetch(`${origin}/browser-contract.html`)).ok } catch { /* Vite is still starting. */ }
    if (!ready) await new Promise((resolve) => setTimeout(resolve, 250))
  }
  if (!ready) throw Error(`Vite did not become ready at ${origin}`)
  for (const spec of browserSpecs) {
    let browser
    try { browser = await spec.launcher.launch({ headless: true, ...spec.options }) }
    catch (error) { skips.push(`${spec.name}: ${String(error).split('\n')[0]}`); continue }
    try {
      for (const screen of screens) for (const locale of locales) for (const [width, height] of viewports) {
        try { results.push(await runScreen(browser, spec.name, screen, locale, width, height, out)) }
        catch (error) { results.push({ browser: spec.name, screen, locale, width, height, status: 'FAIL', error: String(error).split('\n')[0] }) }
      }
    } finally { await browser.close() }
  }
} finally { stop() }
const failed = results.filter((result) => result.status !== 'PASS')
const expectedRuns = browserSpecs.length * screens.length * locales.length * viewports.length
if (browserSpecs.length === 0) {
  console.error('browser-contract FAIL no browser launchers selected')
  process.exitCode = 1
} else if (results.length === 0) {
  console.error('browser-contract FAIL no browser scenarios ran; all launchers skipped')
  process.exitCode = 1
} else if (results.length !== expectedRuns) {
  console.error(`browser-contract FAIL incomplete matrix: ${results.length}/${expectedRuns} scenarios ran`)
  process.exitCode = 1
}
for (const spec of browserSpecs) {
  const own = results.filter((result) => result.browser === spec.name)
  if (own.length) console.log(`browser-contract ${spec.name}: ${own.filter((result) => result.status === 'PASS').length}/${own.length} PASS`)
}
for (const skip of skips) console.log(`browser-contract SKIP ${skip}`)
for (const item of failed) console.error('FAIL', item)
if (failed.length) process.exitCode = 1
}

const knownBrowserNames = new Set(allBrowserSpecs.map((spec) => spec.name))
const unknownBrowsers = [...new Set(requestedBrowsers.filter((name) => !knownBrowserNames.has(name)))]
if (unknownBrowsers.length) {
  console.error(`browser-contract FAIL unknown browser launcher(s): ${unknownBrowsers.join(', ')}`)
  process.exitCode = 1
} else {
  await runHarness()
}
