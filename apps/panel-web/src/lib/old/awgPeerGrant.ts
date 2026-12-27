import { ApiError, isApiError } from '@/lib/net/errors'
import { requestLoose } from '@/lib/net/client'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const GRANT_STATUSES = ['unassigned', 'assigned', 'revoked'] as const

export type AwgPeerGrantStatus = typeof GRANT_STATUSES[number]

export interface AwgPeerGrantSnapshot {
  version: number
  status: AwgPeerGrantStatus
}

export type AwgPeerGrantWriteInput =
  | { action: 'assign'; expectedVersion: number; deviceRevision: number; deliveryRevision: number; bindingId: string; leaseId: string; leaseVersion: number }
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

function uuid(value: string, name: string): string {
  if (typeof value !== 'string' || !UUID.test(value) || /^0{8}-0{4}-0{4}-0{4}-0{12}$/i.test(value)) fail(`${name} must be a non-zero UUID`)
  return value.toLowerCase()
}

function nonNegativeVersion(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0) fail(`${name} must be a non-negative safe integer`)
  return value
}

function positiveVersion(value: unknown, name: string): number {
  const parsed = nonNegativeVersion(value, name)
  if (parsed === 0) fail(`${name} must be positive`)
  return parsed
}

function expectedVersion(value: unknown): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0 || value >= Number.MAX_SAFE_INTEGER) fail('expectedVersion must be a safe integer below MAX_SAFE_INTEGER')
  return value
}

function parsedSnapshot(value: unknown): AwgPeerGrantSnapshot {
  try {
    const root = record(value, 'AWG peer grant response')
    exactKeys(root, ['version', 'status'], 'AWG peer grant response')
    if (typeof root.status !== 'string' || !(GRANT_STATUSES as readonly string[]).includes(root.status)) fail('AWG peer grant status is invalid')
    if (root.status === 'unassigned') {
      if (root.version !== 0) fail('unassigned AWG peer grant must have version zero')
      return { version: 0, status: 'unassigned' }
    }
    return { version: positiveVersion(root.version, 'AWG peer grant version'), status: root.status as 'assigned' | 'revoked' }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function devicePath(deviceId: string): string {
  return `/api/product-access/awg-devices/${encodeURIComponent(uuid(deviceId, 'deviceId'))}/exit`
}

function validateWrite(input: AwgPeerGrantWriteInput): Record<string, unknown> {
  const value = record(input, 'AWG peer grant write')
  if (value.action === 'assign') {
    exactKeys(value, ['action', 'expectedVersion', 'deviceRevision', 'deliveryRevision', 'bindingId', 'leaseId', 'leaseVersion'], 'AWG peer grant assign')
    const expected = expectedVersion(value.expectedVersion)
    return {
      action: 'assign',
      expectedVersion: expected,
      deviceRevision: positiveVersion(value.deviceRevision, 'deviceRevision'),
      deliveryRevision: positiveVersion(value.deliveryRevision, 'deliveryRevision'),
      bindingId: uuid(value.bindingId as string, 'bindingId'),
      leaseId: uuid(value.leaseId as string, 'leaseId'),
      leaseVersion: positiveVersion(value.leaseVersion, 'leaseVersion'),
    }
  }
  if (value.action === 'revoke') {
    exactKeys(value, ['action', 'expectedVersion'], 'AWG peer grant revoke')
    const expected = expectedVersion(value.expectedVersion)
    if (expected === 0) fail('expectedVersion must be positive when revoking an AWG peer grant')
    return { action: 'revoke', expectedVersion: expected }
  }
  fail('AWG peer grant action is invalid')
}

/** Read-only state for one server-issued AWG device exit grant. No retry or fallback is performed. */
export async function getAwgPeerGrant(deviceId: string): Promise<AwgPeerGrantSnapshot> {
  return parsedSnapshot(await requestLoose(devicePath(deviceId)))
}

/** Explicit assignment or revocation only. A 409 is surfaced unchanged and is never retried. */
export async function updateAwgPeerGrant(deviceId: string, input: AwgPeerGrantWriteInput): Promise<AwgPeerGrantSnapshot> {
  return parsedSnapshot(await requestLoose(devicePath(deviceId), { method: 'PUT', body: validateWrite(input) }))
}

export function isAwgPeerGrantConflict(error: unknown): boolean {
  return isApiError(error) && error.status === 409
}

export function awgPeerGrantBadResponse(error: unknown): boolean {
  return isApiError(error) && error.code === 'BAD_RESPONSE'
}

export { ApiError }
