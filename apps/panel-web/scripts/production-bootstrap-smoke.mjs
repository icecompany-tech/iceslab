import assert from 'node:assert/strict'
import { randomBytes } from 'node:crypto'
import { createServer } from 'node:http'
import { createRequire } from 'node:module'
import { existsSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { extname, join, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { spawnSync } from 'node:child_process'
import { assertExistingDist, isExpectedBootstrapError } from './production-bootstrap-smoke.assertions.mjs'

const cliArgs = process.argv.slice(2)
const distFlag = cliArgs.indexOf('--dist')
const distOnly = distFlag >= 0
const distArgument = distOnly ? cliArgs[distFlag + 1] : undefined
const productArgument = cliArgs.find((value, index) => !value.startsWith('--') && index !== distFlag + 1)
const product = resolve(productArgument ?? fileURLToPath(new URL('..', import.meta.url)))
const temp = distOnly ? null : mkdtempSync(join(tmpdir(), 'iceslab-panel-bootstrap-'))
const currentDist = temp ? join(temp, 'current') : null
const oldDist = temp ? join(temp, 'old') : null
const oldConfig = temp ? join(temp, 'vite-old.mjs') : null
const requestedDist = distOnly ? resolve(product, distArgument ?? 'dist') : null
const { fixture } = await import(new URL('./fixtures/users-paper.mjs', import.meta.url))
const { chromium } = createRequire(join(product, 'package.json'))('playwright')

function run(command, args) {
  const windows = process.platform === 'win32'
  const executable = windows ? (process.env.ComSpec ?? 'cmd.exe') : command
  const executableArgs = windows
    ? ['/d', '/c', ['pnpm.cmd', ...args].map((value) => /[\s"]/.test(value) ? `"${value.replaceAll('"', '\\"')}"` : value).join(' ')]
    : args
  const result = spawnSync(executable, executableArgs, { cwd: product, stdio: 'inherit', windowsHide: true })
  assert.equal(result.error, undefined, result.error?.message)
  assert.equal(result.status, 0, `${command} ${args.join(' ')} failed with ${result.status}`)
}

function build(outDir, config) {
  const pnpm = process.platform === 'win32' ? 'pnpm.cmd' : 'pnpm'
  const args = ['exec', 'vite', 'build', '--outDir', outDir, '--emptyOutDir']
  if (config) args.push('--config', config)
  run(pnpm, args)
}

function writeOldConfig() {
  const source = pathToFileURL(join(product, 'vite.config.ts')).href
  writeFileSync(oldConfig, `import current from ${JSON.stringify(source)};
export default (env) => {
  const config = typeof current === 'function' ? current(env) : current;
  const groups = config.build?.rolldownOptions?.output?.codeSplitting?.groups;
  const catalog = groups?.find((group) => group.name === 'core-catalog-data');
  if (!catalog) throw new Error('core-catalog-data group missing');
  catalog.test = /\\/packages\\/shared\\/(?:src|dist)\\/core-(?:versions|install-recipes)\\.[jt]s$/;
  return config;
};
`)
}

function bodyFor(url) {
  if (url.pathname === '/api/users') {
    const body = structuredClone(fixture(url, 1, false))
    const user = body.users[0]
    user.id = 'smoke-user'
    user.username = 'smoke_presence_user'
    user.shortId = 'smoke01'
    return body
  }
  if (url.pathname === '/api/recipes/registry') {
    return { fetchedAt: '', source: 'synthetic', recipes: [], stale: false, sources: [], hidden: [] }
  }
  return fixture(url, 1, false) ?? {}
}

function serve(dist) {
  const index = readFileSync(join(dist, 'index.html'), 'utf8')
  const types = { '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.woff2': 'font/woff2' }
  const server = createServer((req, res) => {
    const url = new URL(req.url ?? '/', 'http://127.0.0.1')
    if (url.pathname.startsWith('/api/')) {
      res.writeHead(200, { 'Content-Type': 'application/json; charset=utf-8', 'Cache-Control': 'no-store' })
      res.end(JSON.stringify(bodyFor(url)))
      return
    }
    if (url.pathname === '/' || url.pathname === '/users' || url.pathname.startsWith('/profiles')) {
      const nonce = randomBytes(16).toString('hex')
      res.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8', 'Content-Security-Policy': `default-src 'self'; script-src 'self' 'nonce-${nonce}'; style-src 'self' 'unsafe-inline'; img-src 'self' data:` })
      res.end(index.replace('__CSP_NONCE__', nonce))
      return
    }
    const file = join(dist, url.pathname)
    if (/^\/assets\/[\w.-]+$/.test(url.pathname) && existsSync(file)) {
      res.writeHead(200, { 'Content-Type': types[extname(file)] ?? 'application/octet-stream' })
      res.end(readFileSync(file))
      return
    }
    res.writeHead(404).end()
  })
  return new Promise((resolveServer) => server.listen(0, '127.0.0.1', () => resolveServer(server)))
}

function assertAwgPinsInBuild(dist) {
  const found = readdirSync(join(dist, 'assets')).filter((name) => name.endsWith('.js')).some((name) => readFileSync(join(dist, 'assets', name), 'utf8').includes('amneziawg-module'))
  assert.ok(found, 'current build omitted the AmneziaWG module pin catalog')
}

async function browserSmoke(dist, expectBootstrapError) {
  const server = await serve(dist)
  const origin = `http://127.0.0.1:${server.address().port}`
  let browser
  let context
  try {
    const browserPath = [
      process.env.CHROMIUM_PATH,
      process.env.PRESENCE9_CHROMIUM,
      'C:/Users/dqdqd/AppData/Local/ms-playwright/chromium-1254/chrome-win64/chrome.exe',
      'C:/Users/dqdqd/AppData/Local/ms-playwright/chromium-1243/chrome-win64/chrome.exe',
      'C:/Users/dqdqd/AppData/Local/ms-playwright/chromium-1194/chrome-win/chrome.exe',
    ].find((candidate) => candidate && existsSync(candidate))
    browser = await chromium.launch({ ...(browserPath ? { executablePath: browserPath } : {}), args: ['--disable-gpu', '--force-color-profile=srgb'] })
    context = await browser.newContext({ viewport: { width: 1366, height: 768 }, locale: 'ru-RU', timezoneId: 'Europe/Moscow' })
    const page = await context.newPage()
    const pageErrors = []
    const failedRequests = []
    const mutatingRequests = []
    page.on('pageerror', (error) => pageErrors.push(error.message))
    page.on('requestfailed', (request) => failedRequests.push(`${request.method()} ${request.url()}`))
    page.on('request', (request) => {
      if (['POST', 'PUT', 'PATCH', 'DELETE'].includes(request.method())) {
        mutatingRequests.push(`${request.method()} ${new URL(request.url()).pathname}`)
      }
    })
    await page.route('**/*', async (route) => {
      const url = new URL(route.request().url())
      if (url.origin !== origin) return route.abort()
      return route.continue()
    })
    await page.goto(origin + '/users', { waitUntil: 'networkidle' })
    if (expectBootstrapError) {
      assert.ok(isExpectedBootstrapError(pageErrors), `old configuration did not reproduce amneziawg-module bootstrap error: ${pageErrors.join('; ')}`)
      return { pageErrors, failedRequests }
    }
    try {
      await page.getByText('smoke_presence_user', { exact: true }).waitFor()
    } catch (error) {
      if (pageErrors.length > 0) throw new Error(`production bootstrap pageerror: ${pageErrors.join('; ')}`, { cause: error })
      throw error
    }
    await page.goto(origin + '/profiles/new', { waitUntil: 'networkidle' })
    const awgTile = page.getByRole('radio', { name: 'AmneziaWG', exact: true })
    await awgTile.waitFor()
    await awgTile.click()
    assert.equal(await awgTile.getAttribute('aria-checked'), 'true', 'AmneziaWG tile did not become selected')
    const networkStep = page.getByRole('button', { name: /^Сеть/ })
    await networkStep.waitFor()
    await networkStep.click()
    await page.getByLabel(/Подсеть/).waitFor()
    assert.deepEqual(pageErrors, [], `production pageerror: ${pageErrors.join('; ')}`)
    assert.deepEqual(failedRequests, [], `production request failures: ${failedRequests.join('; ')}`)
    assert.deepEqual(mutatingRequests, [], `unexpected mutating requests: ${mutatingRequests.join('; ')}`)
    console.log('PASS AmneziaWG form route rendered and selected without writes')
    return { pageErrors, failedRequests, mutatingRequests }
  } finally {
    await context?.close()
    await browser?.close()
    await new Promise((resolveServer) => server.close(resolveServer))
  }
}

try {
  const pnpm = process.platform === 'win32' ? 'pnpm.cmd' : 'pnpm'
  if (distOnly) {
    assertExistingDist(requestedDist)
    assertAwgPinsInBuild(requestedDist)
    run(pnpm, ['exec', 'node', 'scripts/budget.mjs', requestedDist])
    await browserSmoke(requestedDist, false)
    console.log('PASS production bootstrap smoke: existing dist shows smoke_presence_user')
  } else {
    assert.ok(existsSync(join(product, 'index.html')), `panel-web not found: ${product}`)
    writeOldConfig()
    build(currentDist)
    build(oldDist, oldConfig)
    assertAwgPinsInBuild(currentDist)
    run(pnpm, ['exec', 'node', 'scripts/budget.mjs', currentDist])
    await browserSmoke(oldDist, true)
    await browserSmoke(currentDist, false)
    console.log('PASS production bootstrap smoke: old config rejected, current config shows smoke_presence_user')
  }
} finally {
  if (temp) rmSync(temp, { recursive: true, force: true })
}
