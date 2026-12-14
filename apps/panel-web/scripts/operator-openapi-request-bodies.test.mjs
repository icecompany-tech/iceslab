import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'

const spec = JSON.parse(readFileSync(new URL('../../panel/api/operator-openapi.json', import.meta.url), 'utf8'))

function operation(path, method) {
  const op = spec.paths?.[path]?.[method]
  assert.ok(op, `${method.toUpperCase()} ${path} is present in operator-openapi.json`)
  return op
}

function resolve(value) {
  let current = value
  while (current?.$ref) {
    const parts = current.$ref.split('/').slice(1)
    current = parts.reduce((node, part) => node?.[part], spec)
  }
  return current
}

function bodySchema(path, method, mediaType = 'application/json') {
  const op = operation(path, method)
  const body = resolve(op.requestBody)
  assert.ok(body, `${method.toUpperCase()} ${path} declares requestBody`)
  assert.equal(body.required, true, `${method.toUpperCase()} ${path} requestBody is required`)
  const media = body.content?.[mediaType]
  assert.ok(media, `${method.toUpperCase()} ${path} accepts ${mediaType}`)
  const schema = resolve(media.schema)
  assert.ok(schema, `${method.toUpperCase()} ${path} has a request schema`)
  return schema
}

function objectSchema(path, method, mediaType = 'application/json') {
  const schema = bodySchema(path, method, mediaType)
  assert.equal(schema.type, 'object', `${method.toUpperCase()} ${path} body is an object`)
  assert.ok(schema.properties, `${method.toUpperCase()} ${path} body lists properties`)
  return schema
}

function hasProperties(schema, path, method, names) {
  for (const name of names) assert.ok(schema.properties[name], `${method.toUpperCase()} ${path} property ${name}`)
}

function requires(schema, path, method, names) {
  for (const name of names) assert.ok(schema.required?.includes(name), `${method.toUpperCase()} ${path} requires ${name}`)
}

test('API token create and update bodies describe the forms used by panel-web', () => {
  const create = objectSchema('/api/api-tokens', 'post')
  hasProperties(create, '/api/api-tokens', 'post', ['name', 'scopes', 'operations'])
  requires(create, '/api/api-tokens', 'post', ['name'])
  assert.deepEqual(create.dependentRequired?.operations, ['scopes'], 'token operations require scopes')

  const update = objectSchema('/api/api-tokens/{id}', 'put')
  hasProperties(update, '/api/api-tokens/{id}', 'put', ['expectedRevision', 'name', 'scopes', 'operations'])
  requires(update, '/api/api-tokens/{id}', 'put', ['expectedRevision'])
})

test('node port-check body includes the node form fields', () => {
  const schema = objectSchema('/api/nodes/{id}/port-check', 'post')
  hasProperties(schema, '/api/nodes/{id}/port-check', 'post', ['port', 'transport', 'exceptBindingId'])
  requires(schema, '/api/nodes/{id}/port-check', 'post', ['port', 'transport'])
})

test('geo-set create and patch bodies describe URL sources and editable fields', () => {
  const create = objectSchema('/api/geo-sets', 'post')
  hasProperties(create, '/api/geo-sets', 'post', ['name', 'kind', 'source'])
  requires(create, '/api/geo-sets', 'post', ['name', 'kind', 'source'])

  const source = resolve(create.properties.source)
  assert.equal(source.type, 'object', 'geo-set source is an object')
  hasProperties(source, '/api/geo-sets', 'post', ['type', 'url', 'sha256Source', 'sha256', 'refreshHours'])
  requires(source, '/api/geo-sets', 'post', ['type', 'url', 'sha256Source'])

  const patch = objectSchema('/api/geo-sets/{id}', 'patch')
  hasProperties(patch, '/api/geo-sets/{id}', 'patch', ['name', 'url', 'sha256Source', 'sha256', 'refreshHours'])
  assert.deepEqual(patch.required ?? [], [], 'geo-set patch fields remain optional')
})

test('geo-set rollout body carries the selected version', () => {
  const schema = objectSchema('/api/geo-sets/{id}/rollout', 'post')
  hasProperties(schema, '/api/geo-sets/{id}/rollout', 'post', ['version'])
  requires(schema, '/api/geo-sets/{id}/rollout', 'post', ['version'])
})

test('geo-set upload and file replacement use multipart forms', () => {
  const upload = objectSchema('/api/geo-sets/upload', 'post', 'multipart/form-data')
  hasProperties(upload, '/api/geo-sets/upload', 'post', ['file', 'name', 'kind', 'sha256'])
  requires(upload, '/api/geo-sets/upload', 'post', ['file', 'name', 'kind'])

  const replace = objectSchema('/api/geo-sets/{id}/file', 'put', 'multipart/form-data')
  hasProperties(replace, '/api/geo-sets/{id}/file', 'put', ['file'])
  requires(replace, '/api/geo-sets/{id}/file', 'put', ['file'])
})

test('geo-set refresh has no request body', () => {
  const op = operation('/api/geo-sets/{id}/refresh', 'post')
  assert.equal(op.requestBody, undefined, 'refresh is a bodyless POST')
})

test('only three writes accept both an omitted body and a payload', () => {
  const optional = []
  for (const item of Object.values(spec.paths)) {
    for (const method of ['post', 'put', 'patch']) {
      const op = item[method]
      if (op?.requestBody && resolve(op.requestBody).required !== true) optional.push(op.operationId)
    }
  }
  assert.deepEqual(optional.sort(), ['changeQueue', 'restoreDefaultSubscriptionTemplate', 'rotateCascadeTunnels'])
})

test('only explicitly bodyless writes omit a request schema', () => {
  const withoutBody = []
  for (const [path, item] of Object.entries(spec.paths)) {
    for (const method of ['post', 'put', 'patch']) {
      if (item[method] && !item[method].requestBody) withoutBody.push(method + ' ' + path)
    }
  }
  const bodyless = [
    '/api/auth/2fa/setup', '/api/auth/logout',
    '/api/core-releases/hysteria/scan', '/api/core-releases/{catalogId}/scan',
    '/api/geo-sets/{id}/refresh', '/api/rule-sets/{id}/refresh',
    '/api/nodes/{id}/bootstrap', '/api/nodes/{id}/cert/rotate', '/api/nodes/{id}/conn-log/clear',
    '/api/nodes/{id}/hysteria-tls/rotate', '/api/nodes/{id}/warp/register',
    '/api/profiles/generate-keypair', '/api/profiles/{id}/test-connect',
    '/api/settings/subscription/probe', '/api/users/{id}/reissue-credentials',
    '/api/users/{id}/reset-traffic', '/api/users/{id}/revoke', '/api/users/{id}/rotate-subscription',
  ]
  assert.deepEqual(withoutBody.sort(), bodyless.map(path => 'post ' + path).sort())
})

test('queue pause and full tunnel rotation accept an absent body', () => {
  const queue = operation('/api/queues/{name}/{action}', 'post').requestBody
  assert.notEqual(queue.required, true)
  const selection = queue.content['application/json'].schema
  assert.deepEqual(selection.required, ['refs'])
  assert.equal(selection.properties.refs.maxItems, 50)
  assert.equal(selection.properties.offset.maximum, 9950)
  const rotate = operation('/api/cascades/{id}/tunnels/rotate', 'post').requestBody
  assert.notEqual(rotate.required, true)
  const variants = rotate.content['application/json'].schema.oneOf
  assert.ok(variants.some(v => v.type === 'null'))
  assert.deepEqual(variants.find(v => v.required)?.required, ['fromNodeId', 'toNodeId'])
})

test('operator write schemas describe fields and work with JavaScript validators', () => {
  function check(schema, path) {
    if (!schema || typeof schema !== 'object') return
    if (schema.minLength !== undefined && schema.maxLength !== undefined) {
      assert.ok(schema.minLength <= schema.maxLength, path + ' string length range')
    }
    if (typeof schema.pattern === 'string') assert.doesNotThrow(() => new RegExp(schema.pattern, 'u'), path)
    if (Array.isArray(schema.type) && schema.type.includes('null') && schema.enum) {
      assert.ok(schema.enum.includes(null), path + ' enum must allow null')
    }
    for (const nested of Object.values(schema)) check(nested, path)
  }
  for (const [path, methods] of Object.entries(spec.paths)) {
    for (const method of ['post', 'put', 'patch']) {
      const schema = methods[method]?.requestBody?.content?.['application/json']?.schema
      if (!schema) continue
      assert.notDeepEqual(schema, { type: 'object' }, method + ' ' + path)
      check(schema, path)
    }
  }
})

test('host port moves and rule set revisions match the editor contract', () => {
  const host = objectSchema('/api/hosts/{id}', 'put')
  assert.deepEqual(host.properties.portMove.enum, ['host', 'binding'])
  const rules = objectSchema('/api/rule-sets/{id}', 'put')
  assert.ok(rules.required.includes('expectedRevision'))
  assert.ok(!objectSchema('/api/rule-sets', 'post').required.includes('expectedRevision'))
})

test('release sources, revisions and download modes stay distinct', () => {
  const entry = objectSchema('/api/core-releases', 'post')
  const github = entry.oneOf.find(v => v.properties.source.enum.includes('github'))
  assert.ok(github.required.includes('repository'))
  const repository = new RegExp(github.properties.repository.pattern, 'u')
  assert.match('Owner/Repo', repository)
  assert.match('https://github.com/Owner/Repo.git', repository)
  assert.doesNotMatch('https://example.org/Owner/Repo', repository)
  const draft = objectSchema('/api/core-releases/hysteria/custom', 'post')
  assert.deepEqual(draft.dependentRequired.id, ['revision'])
  assert.match('2.12.3+build.1', new RegExp(draft.properties.version.pattern))
  const download = bodySchema('/api/core-releases/{catalogId}/download', 'post')
  for (const branch of download.oneOf) {
    assert.deepEqual(branch.not.required, [branch.required.includes('tag') ? 'releaseUrl' : 'tag'])
  }
})
