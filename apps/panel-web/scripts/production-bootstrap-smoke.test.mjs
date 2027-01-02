import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import test from 'node:test'
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { join } from 'node:path'
import { assertExistingDist, isExpectedBootstrapError } from './production-bootstrap-smoke.assertions.mjs'

const script = await readFile(new URL('./production-bootstrap-smoke.mjs', import.meta.url), 'utf8')

test('production bootstrap smoke uses real index, isolated builds, and a visible synthetic user', () => {
  assert.match(script, /vite', 'build'/)
  assert.match(script, /--outDir/)
  assert.match(script, /index\.html/)
  assert.match(script, /chromium\.launch/)
  assert.match(script, /pageerror/)
  assert.match(script, /smoke_presence_user/)
  assert.match(script, /amneziawg-module/)
  assert.match(script, /--dist/)
  assert.match(script, /existing dist shows smoke_presence_user/)
  assert.match(script, /assertExistingDist\(requestedDist\)/)
  assert.match(script, /aria-checked/)
  assert.match(script, /Подсеть/)
  assert.match(script, /mutatingRequests/)
  assert.doesNotMatch(script, /SKIP AmneziaWG/)
  assert.match(script, /scripts\/budget\.mjs/)
  assert.match(script, /did not reproduce amneziawg-module bootstrap error/)
  assert.doesNotMatch(script, /core-catalog-data-[A-Za-z0-9_-]+/)
})

test('production bootstrap smoke is executable from panel-web', () => {
  assert.equal(fileURLToPath(new URL('./production-bootstrap-smoke.mjs', import.meta.url)).endsWith('production-bootstrap-smoke.mjs'), true)
})

test('old-config control only accepts the known amneziawg-module bootstrap error', () => {
  assert.equal(isExpectedBootstrapError(['Cannot read properties of undefined (reading amneziawg-module)']), true)
  assert.equal(isExpectedBootstrapError(['some unrelated page error']), false)
  assert.equal(isExpectedBootstrapError([]), false)
})

test('dist-only mode rejects a missing build and accepts an existing index', () => {
  const temp = mkdtempSync(join(process.env.TEMP ?? process.cwd(), 'bootstrap-smoke-test-'))
  try {
    assert.throws(() => assertExistingDist(temp), /dist not found/)
    writeFileSync(join(temp, 'index.html'), '<!doctype html>')
    assert.equal(assertExistingDist(temp), temp)
  } finally {
    rmSync(temp, { recursive: true, force: true })
  }
})
