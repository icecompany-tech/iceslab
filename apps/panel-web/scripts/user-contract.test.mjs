import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { createBody, deviceLimitValid, limitToGb, STRATEGIES, updateBody } from '../src/contours/users/lib/userBody.ts'

const spec = JSON.parse(readFileSync(new URL('../../panel/api/operator-openapi.json', import.meta.url), 'utf8'))
const initial = {
  status: 'active', groupIds: [], unlimited: true, limitText: '', limitUnit: 'GB',
  strategy: 'no_reset', noExpiry: true, expireAt: null, email: '', telegramId: '',
  deviceLimit: '', tag: '', description: '',
}
const populated = {
  ...initial, status: 'disabled', groupIds: ['aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'],
  unlimited: false, limitText: '32', strategy: 'month', noExpiry: false,
  expireAt: '2027-01-01T00:00:00Z', email: 'demo@example.com', telegramId: '123',
  deviceLimit: '3', tag: 'demo', description: 'Test',
}

for (const [path, method, body] of [
  ['/api/users', 'post', draft => createBody({ username: 'demo', subscriptionToken: 'sample-token' }, draft)],
  ['/api/users/{id}', 'put', draft => updateBody(draft === initial ? populated : initial, draft)],
]) {
  const schema = spec.paths[path][method].requestBody.content['application/json'].schema
  const fields = schema.properties

  test(method + ' user form keys, cleared fields and enum values match the Go contract', () => {
    assert.deepEqual(new Set(STRATEGIES), new Set(fields.trafficLimitStrategy.enum))
    if (method === 'post') {
      const utc = new RegExp(fields.createdAt.pattern)
      assert.ok(utc.test('2027-01-01T00:00:00Z'))
      assert.ok(!utc.test('2027-01-01T00:00:00+01:00'))
    }
    for (const draft of [initial, populated]) {
      const payload = body(draft)
      for (const key of schema.required ?? []) assert.ok(Object.hasOwn(payload, key), key)
      for (const [key, value] of Object.entries(payload)) {
        const field = fields[key]
        assert.ok(field, key)
        if (field.enum) assert.ok(field.enum.includes(value), key)
        const types = (field.anyOf ?? [field]).flatMap(option => option.type)
        const type = value === null ? 'null' : Array.isArray(value) ? 'array' : Number.isInteger(value) ? 'integer' : typeof value
        assert.ok(types.includes(type), key + ' must accept ' + type)
      }
    }
  })

  test(method + ' quota boundaries agree with PostgreSQL storage and UI validation', () => {
    const traffic = fields.trafficLimitGb
    const devices = fields.hwidDeviceLimit
    assert.equal(traffic.minimum, 1)
    assert.equal(traffic.maximum, 2 ** 33 - 1)
    assert.equal(devices.minimum, 0)
    assert.equal(devices.maximum, 2 ** 31 - 1)
    assert.equal(limitToGb(String(traffic.maximum), 'GB'), traffic.maximum)
    assert.equal(limitToGb(String(traffic.maximum + 1), 'GB'), null)
    assert.equal(limitToGb(String((traffic.maximum + 1) / 1024), 'TB'), null)
    assert.equal(deviceLimitValid(String(devices.maximum)), true)
    assert.equal(deviceLimitValid(String(devices.maximum + 1)), false)
    assert.equal(deviceLimitValid('9'.repeat(400)), false)
  })
}
