// The token form offers what the Go server grants (B3): the two lists are held against each
// other, so a resource added on the server shows up here as a red test, not as a section nobody
// can tick. Read the independent Go switch instead of copying its values into this test.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { test } from 'node:test'

const here = import.meta.dirname
const goInput = readFileSync(resolve(here, '../../panel/internal/access/tokens/input.go'), 'utf8').replace(/\r\n?/g, '\n')
const form = readFileSync(resolve(here, '../src/contours/account/lib/tokenBody.ts'), 'utf8')

const knownScope = /func knownScope\(value string\) bool \{([\s\S]*?)\n\}\n\nfunc /.exec(goInput)?.[1]
assert.ok(knownScope, 'Go knownScope function is missing or changed shape')

const switches = [...knownScope.matchAll(/\bswitch\s+resource\s*\{/g)]
assert.equal(switches.length, 1, 'Go resource switch is missing or ambiguous')
const resourceSwitch = /switch\s+resource\s*\{([\s\S]*?)\n\s*\}\s*return false/.exec(knownScope)?.[1]
assert.ok(resourceSwitch, 'Go resource switch body is missing or changed shape')
const resourceCase = /\bcase\s+([^:]+):\s*return true/.exec(resourceSwitch)?.[1]
assert.ok(resourceCase, 'Go resource case is missing or changed shape')
const server = [...resourceCase.matchAll(/"([a-z][a-z0-9-]*)"/g)].map((m) => m[1])
const formResources = /RESOURCES\s*=\s*\[([^\]]*)\]\s+as const/.exec(form)?.[1]
assert.ok(formResources, 'token form RESOURCES list is missing or changed shape')
const screen = [...formResources.matchAll(/'([a-z][a-z0-9-]*)'/g)].map((m) => m[1])

function assertUnique(label, values) {
  assert.ok(values.length > 10, `${label} ${values.length}`)
  assert.equal(new Set(values).size, values.length, `${label} contains duplicate resources`)
}

test('both lists read at all', () => {
  assertUnique('Go server', server)
  assertUnique('token form', screen)
})

test('the token form offers exactly what the server grants', () => {
  assert.deepEqual([...screen].sort(), [...server].sort())
})
