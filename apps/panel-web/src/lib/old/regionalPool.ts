import { ApiError, isApiError } from '@/lib/net/errors'
import { requestLoose } from '@/lib/net/client'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const ZERO_UUID = /^0{8}-0{4}-0{4}-0{4}-0{12}$/i
const DIGEST = /^[0-9a-f]{64}$/

export type RegionalPoolMode = 'preview' | 'apply'
export type RegionalPoolAction = 'add' | 'remove'

export interface RegionalPoolInput {
  mode: RegionalPoolMode
  action: RegionalPoolAction
  directionId: string
  regionId: string
  nodeId: string
  expectedDigest?: string
}

export interface RegionalPoolPreview {
  status: 'preview'
  tag: number
  before: string[]
  after: string[]
  syncNodes: string[]
  digest: string
}

export interface RegionalPoolQueued { status: 'queued' }

function fail(message: string): never { throw new TypeError(message) }
function record(value: unknown, name: string): Record<string, unknown> {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) fail(`${name} must be an object`)
  return value as Record<string, unknown>
}
function exactKeys(value: Record<string, unknown>, expected: readonly string[], name: string) {
  const keys = Object.keys(value).sort()
  const wanted = [...expected].sort()
  if (keys.length !== wanted.length || keys.some((key, index) => key !== wanted[index])) fail(`${name} contains unexpected fields`)
}
function uuid(value: unknown, name: string): string {
  if (typeof value !== 'string' || !UUID.test(value) || ZERO_UUID.test(value)) fail(`${name} must be a non-zero UUID`)
  return value.toLowerCase()
}
function digest(value: unknown, name: string): string {
  if (typeof value !== 'string' || !DIGEST.test(value)) fail(`${name} must be a lowercase SHA-256 digest`)
  return value
}
function ids(value: unknown, name: string): string[] {
  if (!Array.isArray(value)) fail(`${name} must be an array`)
  const result = value.map((item) => uuid(item, `${name} item`))
  if (new Set(result).size !== result.length) fail(`${name} must not contain duplicates`)
  return result
}
function parsed(value: unknown): RegionalPoolPreview {
  try {
    const root = record(value, 'regional pool preview')
    exactKeys(root, ['status', 'tag', 'before', 'after', 'syncNodes', 'digest'], 'regional pool preview')
    if (root.status !== 'preview') fail('regional pool status must be preview')
    if (typeof root.tag !== 'number' || !Number.isInteger(root.tag) || root.tag < 1 || root.tag > 255) fail('regional pool tag must be from 1 to 255')
    return { status: 'preview', tag: root.tag, before: ids(root.before, 'before'), after: ids(root.after, 'after'), syncNodes: ids(root.syncNodes, 'syncNodes'), digest: digest(root.digest, 'digest') }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}
function parsedQueued(value: unknown): RegionalPoolQueued {
  try {
    const root = record(value, 'regional pool apply')
    exactKeys(root, ['status'], 'regional pool apply')
    if (root.status !== 'queued') fail('regional pool apply status must be queued')
    return { status: 'queued' }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}
function path(cascadeId: string): string { return `/api/cascades/${encodeURIComponent(uuid(cascadeId, 'cascadeId'))}/regional-pool` }
function body(input: RegionalPoolInput): Record<string, unknown> {
  const root = record(input, 'regional pool input')
  if (root.mode !== 'preview' && root.mode !== 'apply') fail('regional pool mode is invalid')
  if (root.action !== 'add' && root.action !== 'remove') fail('regional pool action is invalid')
  const expected = root.mode === 'apply' ? ['mode', 'action', 'directionId', 'regionId', 'nodeId', 'expectedDigest'] : ['mode', 'action', 'directionId', 'regionId', 'nodeId']
  exactKeys(root, expected, 'regional pool input')
  const result: Record<string, unknown> = { mode: root.mode, action: root.action, directionId: uuid(root.directionId, 'directionId'), regionId: uuid(root.regionId, 'regionId'), nodeId: uuid(root.nodeId, 'nodeId') }
  if (root.mode === 'apply') result.expectedDigest = digest(root.expectedDigest, 'expectedDigest')
  return result
}

export async function changeRegionalPool(cascadeId: string, input: RegionalPoolInput): Promise<RegionalPoolPreview | RegionalPoolQueued> {
  const normalized = body(input)
  const result = await requestLoose(path(cascadeId), { method: 'POST', body: normalized })
  return normalized.mode === 'preview' ? parsed(result) : parsedQueued(result)
}

export function isRegionalPoolConflict(error: unknown): boolean { return isApiError(error) && error.status === 409 }
