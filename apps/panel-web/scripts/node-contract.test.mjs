import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import {
  MAX_USERS, MULTIPLIER_MAX, maxUsersPatch, multiplierPatch,
} from '../src/contours/nodes/lib/nodeLimits.ts'

const spec = JSON.parse(readFileSync(new URL('../../panel/api/operator-openapi.json', import.meta.url), 'utf8'))

for (const [path, method] of [['/api/nodes', 'post'], ['/api/nodes/{id}', 'put']]) {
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
