import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import {
  MAX_USERS, MULTIPLIER_MAX, maxUsersPatch, multiplierPatch,
} from '../src/contours/nodes/lib/nodeLimits.ts'

const spec = JSON.parse(readFileSync(new URL('../../panel/api/operator-openapi.json', import.meta.url), 'utf8'))

for (const [path, method] of [['/api/nodes', 'post'], ['/api/nodes/{id}', 'put']]) {
  test(method + ' restricts recipes to known engines and preserves per-engine reset semantics', () => {
    const recipes = spec.paths[path][method].requestBody.content['application/json'].schema.properties.coreRecipes
    assert.equal(recipes.type, 'object')
    assert.equal(recipes.additionalProperties, false)
    const keys = {
      naive: ['caddy', 'xcaddy', 'forwardproxy'],
      amneziawg: ['moduleTag', 'moduleCommit', 'toolsTag', 'toolsCommit'],
      'tproxy-server': ['commit'],
    }
    assert.deepEqual(Object.keys(recipes.properties).sort(), Object.keys(keys).sort())
    for (const [engine, required] of Object.entries(keys)) {
      const recipe = recipes.properties[engine]
      assert.equal(recipe.type.includes('null'), method === 'put')
      assert.equal(recipe.additionalProperties, false)
      assert.deepEqual(recipe.properties.engine.enum, [engine])
      assert.deepEqual([...recipe.required].sort(), ['engine', ...required].sort())
    }
    const awg = recipes.properties.amneziawg
    assert.equal(awg.properties.moduleTag.maxLength, method === 'post' ? 64 : undefined)
    assert.equal(awg.properties.moduleCommit.pattern, '^[a-f0-9]{40}$')
    if (method === 'post') {
      const [modern, legacy] = awg.oneOf
      for (const tag of ['moduleTag', 'toolsTag']) {
        const pattern = new RegExp(modern.properties[tag].pattern)
        assert.match('v3.1.7', pattern)
        assert.doesNotMatch(legacy.properties[tag].enum[0], pattern)
      }
      assert.deepEqual(Object.keys(legacy.properties).sort(), [...keys.amneziawg].sort())
    } else {
      assert.equal(awg.oneOf, undefined)
    }
  })

  test(method + ' node form and Go agree on weight, billing and reset values', () => {
    const editing = method === 'put'
    const body = spec.paths[path][method].requestBody
    assert.equal(body.required, true)
    const schema = body.content['application/json'].schema
    assert.deepEqual(schema.required ?? [], editing ? [] : ['name', 'address'])
    const fields = schema.properties
    for (const key of ['countryCode', 'domain', 'regionId', 'maxUsers', 'hardening', 'dns']) {
      assert.ok(fields[key].type.includes('null'), key)
    }
    assert.equal('policyId' in fields, editing)
    assert.equal('intendedEngines' in fields, !editing)
    assert.equal(fields.coreVersions.type.includes('null'), editing)
    assert.equal(fields.maxUsers.maximum, MAX_USERS)
    assert.equal(fields.maxUsers.minimum, 1)
    assert.deepEqual(maxUsersPatch(''), { maxUsers: null })
    assert.deepEqual(maxUsersPatch(MAX_USERS), { maxUsers: MAX_USERS })
    assert.deepEqual(maxUsersPatch(MAX_USERS + 1), {})
    const multiplier = fields.consumptionMultiplier
    assert.equal(multiplier.type, 'number')
    assert.equal(multiplier.minimum, 0)
    assert.equal(multiplier.maximum, MULTIPLIER_MAX)
    assert.equal(multiplier.multipleOf, 0.1)
    assert.deepEqual(multiplierPatch('0', editing), { consumptionMultiplier: 0 })
    assert.deepEqual(multiplierPatch('0,1', editing), { consumptionMultiplier: multiplier.multipleOf })
    assert.deepEqual(multiplierPatch('1.25', editing), {})
    assert.deepEqual(multiplierPatch('', editing), editing ? {} : { consumptionMultiplier: multiplier.default })
  })
}

test('port conflicts and other transport expose the same three kinds of owner', () => {
  const operation = spec.paths['/api/nodes/{id}/port-check'].post
  const result = operation.responses[200].content['application/json'].schema
  assert.deepEqual(result.required, ['ok', 'certainty', 'conflicts', 'otherTransport', 'note'])
  const { certainty, conflicts, otherTransport, note } = result.properties
  assert.deepEqual(certainty.enum, ['full', 'partial'])
  assert.deepEqual(note.enum, ['reserved-ports-unknown', null])
  assert.ok(otherTransport.type.includes('null'))
  assert.deepEqual(otherTransport.required, ['holder'])
  assert.deepEqual(otherTransport.properties.holder, conflicts.items)
  assert.deepEqual(conflicts.items.oneOf.map(x => x.properties.kind.enum[0]), ['profile', 'cascade', 'core-service'])
  for (const variant of conflicts.items.oneOf) {
    assert.equal(variant.additionalProperties, false)
    const label = variant.properties.kind.enum[0] === 'core-service' ? 'ownerKey' : 'name'
    assert.deepEqual(variant.required, ['kind', 'port', 'transport', label])
    assert.deepEqual(variant.properties.transport.enum, ['tcp', 'udp'])
  }
})
