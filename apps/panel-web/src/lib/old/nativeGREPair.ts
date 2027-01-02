import { ApiError, isApiError } from '@/lib/net/errors'
import { requestLoose } from '@/lib/net/client'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const IPV4 = /^(?:0|[1-9][0-9]{0,2})(?:\.(?:0|[1-9][0-9]{0,2})){3}$/
const PAIR_STATUSES = ['unassigned', 'approved', 'revoked'] as const

export type NativeGrePairStatus = typeof PAIR_STATUSES[number]

export interface NativeGrePairSnapshot {
  version: number
  status: NativeGrePairStatus
}

export type NativeGrePairWriteInput =
  | { action: 'approve'; expectedVersion: number; entryNodeId: string; entryOuter: string; exitNodeId: string; exitOuter: string }
  | { action: 'rotate'; expectedVersion: number; entryNodeId: string; entryOuter: string; exitNodeId: string; exitOuter: string }
  | { action: 'revoke'; expectedVersion: number }

function fail(message: string): never {
  throw new TypeError(message)
}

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
  if (typeof value !== 'string' || !UUID.test(value) || /^0{8}-0{4}-0{4}-0{4}-0{12}$/i.test(value)) fail(`${name} must be a non-zero UUID`)
  return value.toLowerCase()
}

function expectedVersion(value: unknown): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0 || value >= Number.MAX_SAFE_INTEGER) fail('expectedVersion must be a safe integer below MAX_SAFE_INTEGER')
  return value
}

function safeVersion(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0 || value > Number.MAX_SAFE_INTEGER) fail(`${name} must be a safe integer`)
  return value
}

function positiveVersion(value: unknown, name: string): number {
  const parsed = safeVersion(value, name)
  if (parsed === 0) fail(`${name} must be positive`)
  return parsed
}

function ipv4(value: unknown, name: string): string {
  if (typeof value !== 'string' || !IPV4.test(value)) fail(`${name} must be canonical IPv4`)
  const octets = value.split('.').map(Number) as [number, number, number, number]
  if (octets.some((octet) => octet > 255)) fail(`${name} must be canonical IPv4`)
  const [first, second] = octets
  const unspecified = first === 0 && second === 0 && octets[2] === 0 && octets[3] === 0
  const broadcast = first === 255 && second === 255 && octets[2] === 255 && octets[3] === 255
  const loopback = first === 127
  const linkLocal = first === 169 && second === 254
  const multicast = first >= 224 && first <= 239
  if (unspecified || broadcast || loopback || linkLocal || multicast) fail(`${name} must be global-unicast IPv4`)
  return value
}

function parsedSnapshot(value: unknown): NativeGrePairSnapshot {
  try {
    const root = record(value, 'native GRE pair response')
    exactKeys(root, ['version', 'status'], 'native GRE pair response')
    if (typeof root.status !== 'string' || !(PAIR_STATUSES as readonly string[]).includes(root.status)) fail('native GRE pair status is invalid')
    if (root.status === 'unassigned') {
      if (root.version !== 0) fail('unassigned native GRE pair must have version zero')
      return { version: 0, status: 'unassigned' }
    }
    return { version: positiveVersion(root.version, 'native GRE pair version'), status: root.status as 'approved' | 'revoked' }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function pairPath(pairId: string): string {
  return `/api/product-access/native-gre-pairs/${encodeURIComponent(uuid(pairId, 'pairId'))}`
}

function validateWrite(input: NativeGrePairWriteInput): Record<string, unknown> {
  const value = record(input, 'native GRE pair write')
  if (value.action === 'approve' || value.action === 'rotate') {
    exactKeys(value, ['action', 'expectedVersion', 'entryNodeId', 'entryOuter', 'exitNodeId', 'exitOuter'], `native GRE pair ${value.action}`)
    const expected = expectedVersion(value.expectedVersion)
    if (value.action === 'rotate' && expected === 0) fail('expectedVersion must be positive when rotating a native GRE pair')
    const entryNodeId = uuid(value.entryNodeId, 'entryNodeId')
    const exitNodeId = uuid(value.exitNodeId, 'exitNodeId')
    const entryOuter = ipv4(value.entryOuter, 'entryOuter')
    const exitOuter = ipv4(value.exitOuter, 'exitOuter')
    if (entryNodeId === exitNodeId) fail('entryNodeId and exitNodeId must differ')
    if (entryOuter === exitOuter) fail('entryOuter and exitOuter must differ')
    return { action: value.action, expectedVersion: expected, entryNodeId, entryOuter, exitNodeId, exitOuter }
  }
  if (value.action === 'revoke') {
    exactKeys(value, ['action', 'expectedVersion'], 'native GRE pair revoke')
    return { action: 'revoke', expectedVersion: positiveVersion(value.expectedVersion, 'expectedVersion') }
  }
  fail('native GRE pair action is invalid')
}

/** GET is read-only; absent pairs are represented by the server as version 0/unassigned. */
export async function getNativeGrePair(pairId: string): Promise<NativeGrePairSnapshot> {
  return parsedSnapshot(await requestLoose(pairPath(pairId)))
}

/** Explicit approve/revoke only. 400/409 responses are surfaced without retry. */
export async function updateNativeGrePair(pairId: string, input: NativeGrePairWriteInput): Promise<NativeGrePairSnapshot> {
  const body = validateWrite(input)
  const snapshot = parsedSnapshot(await requestLoose(pairPath(pairId), { method: 'PUT', body }))
  const expectedStatus = input.action === 'approve' ? 'approved' : 'revoked'
  const expected = input.expectedVersion
  if (snapshot.version !== expected + 1 || snapshot.status !== expectedStatus) {
    throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: `native GRE ${input.action} response must advance to ${expected + 1} with status ${expectedStatus}`, body: snapshot })
  }
  return snapshot
}

export function isNativeGrePairConflict(error: unknown): boolean {
  return isApiError(error) && error.status === 409
}

export function nativeGrePairBadResponse(error: unknown): boolean {
  return isApiError(error) && error.code === 'BAD_RESPONSE'
}

export { ApiError }
