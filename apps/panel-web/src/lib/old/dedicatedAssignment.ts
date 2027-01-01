import { ApiError, isApiError } from '@/lib/net/errors'
import { requestLoose } from '@/lib/net/client'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const ZERO_UUID = /^0{8}-0{4}-0{4}-0{4}-0{12}$/i
const STATUSES = ['unassigned', 'reserved', 'applying', 'active', 'paused', 'withdrawing', 'quarantine', 'released'] as const
const MAX_TTL_SECONDS = 9_223_372_036

export type DedicatedAssignmentStatus = typeof STATUSES[number]

export interface DedicatedAssignmentSnapshot {
  version: number
  status: DedicatedAssignmentStatus
  leaseVersion: number
}

export interface DedicatedAssignmentWriteResult {
  version: number
  status: DedicatedAssignmentStatus
}

export type DedicatedAssignmentWriteInput =
  | { action: 'reserve'; expectedVersion: number; expectedProductVersion: number; nodeId: string; ttlSeconds: number; quarantineSeconds: number }
  | { action: 'revoke'; expectedVersion: number; expectedLeaseVersion: number }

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
  if (typeof value !== 'string' || !UUID.test(value) || ZERO_UUID.test(value)) fail(`${name} must be a non-zero UUID`)
  return value.toLowerCase()
}

function positiveSafe(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 1 || value > Number.MAX_SAFE_INTEGER) fail(`${name} must be a positive safe integer`)
  return value
}

function expectedVersion(value: unknown): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 1 || value >= Number.MAX_SAFE_INTEGER) fail('expectedVersion must be a positive safe integer below MAX_SAFE_INTEGER')
  return value
}

function leaseVersion(value: unknown, status: DedicatedAssignmentStatus): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0 || value >= Number.MAX_SAFE_INTEGER) fail('leaseVersion must be zero or a positive safe integer below MAX_SAFE_INTEGER')
  if (status === 'unassigned' && value !== 0) fail('unassigned leaseVersion must be zero')
  if (status !== 'unassigned' && value < 1) fail('assigned leaseVersion must be positive')
  return value
}

function seconds(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 1 || value > MAX_TTL_SECONDS) fail(`${name} must be an integer from 1 to ${MAX_TTL_SECONDS}`)
  return value
}

function parsedSnapshot(value: unknown, includeLeaseVersion: boolean): DedicatedAssignmentSnapshot {
  try {
    const root = record(value, 'dedicated assignment response')
    exactKeys(root, includeLeaseVersion ? ['version', 'status', 'leaseVersion'] : ['version', 'status'], 'dedicated assignment response')
    if (typeof root.status !== 'string' || !(STATUSES as readonly string[]).includes(root.status)) fail('dedicated assignment status is invalid')
    const status = root.status as DedicatedAssignmentStatus
    return { version: positiveSafe(root.version, 'dedicated assignment version'), status, leaseVersion: includeLeaseVersion ? leaseVersion(root.leaseVersion, status) : 0 }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function parsedWriteResult(value: unknown): DedicatedAssignmentWriteResult {
  const parsed = parsedSnapshot(value, false)
  return { version: parsed.version, status: parsed.status }
}

function assignmentPath(assignmentId: string): string {
  return `/api/product-access/assignments/${encodeURIComponent(uuid(assignmentId, 'assignmentId'))}/dedicated-node`
}

function validateWrite(input: DedicatedAssignmentWriteInput): Record<string, unknown> {
  const value = record(input, 'dedicated assignment write')
  if (value.action === 'reserve') {
    exactKeys(value, ['action', 'expectedVersion', 'expectedProductVersion', 'nodeId', 'ttlSeconds', 'quarantineSeconds'], 'dedicated assignment reserve')
    return {
      action: 'reserve',
      expectedVersion: expectedVersion(value.expectedVersion),
      expectedProductVersion: positiveSafe(value.expectedProductVersion, 'expectedProductVersion'),
      nodeId: uuid(value.nodeId, 'nodeId'),
      ttlSeconds: seconds(value.ttlSeconds, 'ttlSeconds'),
      quarantineSeconds: seconds(value.quarantineSeconds, 'quarantineSeconds'),
    }
  }
  if (value.action === 'revoke') {
    exactKeys(value, ['action', 'expectedVersion', 'expectedLeaseVersion'], 'dedicated assignment revoke')
    return { action: 'revoke', expectedVersion: expectedVersion(value.expectedVersion), expectedLeaseVersion: expectedVersion(value.expectedLeaseVersion) }
  }
  fail('dedicated assignment action is invalid')
}

/** Read-only state for one product assignment's dedicated-node reservation. No retry or fallback is performed. */
export async function getDedicatedAssignment(assignmentId: string): Promise<DedicatedAssignmentSnapshot> {
  return parsedSnapshot(await requestLoose(assignmentPath(assignmentId)), true)
}

/** Explicit reserve/revoke only. 400/409 responses are surfaced unchanged and are never retried. */
export async function updateDedicatedAssignment(assignmentId: string, input: DedicatedAssignmentWriteInput): Promise<DedicatedAssignmentWriteResult> {
  const body = validateWrite(input)
  const snapshot = parsedWriteResult(await requestLoose(assignmentPath(assignmentId), { method: 'PUT', body }))
  const expected = input.expectedVersion + 1
  const expectedStatus = input.action === 'reserve' ? 'reserved' : 'withdrawing'
  if (snapshot.version !== expected || snapshot.status !== expectedStatus) {
    throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: `dedicated assignment ${input.action} response must be ${expected}/${expectedStatus}`, body: snapshot })
  }
  return snapshot
}

export function isDedicatedAssignmentConflict(error: unknown): boolean {
  return isApiError(error) && error.status === 409
}

export function dedicatedAssignmentBadResponse(error: unknown): boolean {
  return isApiError(error) && error.code === 'BAD_RESPONSE'
}

export { ApiError }
