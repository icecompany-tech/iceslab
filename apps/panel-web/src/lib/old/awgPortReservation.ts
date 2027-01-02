import { ApiError, isApiError } from '@/lib/net/errors'
import { requestLoose } from '@/lib/net/client'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const PORT_STATUSES = ['reserved', 'applying', 'active', 'withdrawing', 'released'] as const
const TRANSPORTS = ['tcp', 'udp'] as const

export type AwgPortReservationStatus = typeof PORT_STATUSES[number]
export type AwgPortReservationTransport = typeof TRANSPORTS[number]

export interface AwgPortReservationSnapshot {
  version: number
  status: AwgPortReservationStatus
}

export type AwgPortReservationWriteInput =
  | { action: 'reserve'; expectedVersion: 0; grantVersion: number; deviceRevision: number; deliveryRevision: number; routeAttemptId: string; routeRevision: number; transport: AwgPortReservationTransport; firstPort: number; lastPort: number; peerFirst: number }
  | { action: 'revoke'; expectedVersion: 1 | 2 | 3 }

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

function positiveVersion(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value <= 0) fail(`${name} must be a positive safe integer`)
  return value
}

function port(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 1 || value > 65535) fail(`${name} must be an integer from 1 to 65535`)
  return value
}

function parsedSnapshot(value: unknown): AwgPortReservationSnapshot {
  try {
    const root = record(value, 'AWG port reservation response')
    exactKeys(root, ['version', 'status'], 'AWG port reservation response')
    if (typeof root.status !== 'string' || !(PORT_STATUSES as readonly string[]).includes(root.status)) fail('AWG port reservation status is invalid')
    const version = positiveVersion(root.version, 'AWG port reservation version')
    if (root.status === 'reserved' && version !== 1) fail('reserved AWG port reservation must have version one')
    return { version, status: root.status as AwgPortReservationStatus }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function reservationPath(deviceId: string, reservationId: string): string {
  return `/api/product-access/awg-devices/${encodeURIComponent(uuid(deviceId, 'deviceId'))}/ports/${encodeURIComponent(uuid(reservationId, 'reservationId'))}`
}

function validateWrite(input: AwgPortReservationWriteInput): Record<string, unknown> {
  const value = record(input, 'AWG port reservation write')
  if (value.action === 'reserve') {
    exactKeys(value, ['action', 'expectedVersion', 'grantVersion', 'deviceRevision', 'deliveryRevision', 'routeAttemptId', 'routeRevision', 'transport', 'firstPort', 'lastPort', 'peerFirst'], 'AWG port reservation reserve')
    if (value.expectedVersion !== 0) fail('expectedVersion must be zero when reserving an AWG port range')
    const grantVersion = positiveVersion(value.grantVersion, 'grantVersion')
    const deviceRevision = positiveVersion(value.deviceRevision, 'deviceRevision')
    const deliveryRevision = positiveVersion(value.deliveryRevision, 'deliveryRevision')
    const routeAttemptId = uuid(value.routeAttemptId, 'routeAttemptId')
    const routeRevision = positiveVersion(value.routeRevision, 'routeRevision')
    if (typeof value.transport !== 'string' || !(TRANSPORTS as readonly string[]).includes(value.transport)) fail('transport must be tcp or udp')
    const firstPort = port(value.firstPort, 'firstPort')
    const lastPort = port(value.lastPort, 'lastPort')
    const peerFirst = port(value.peerFirst, 'peerFirst')
    if (firstPort > lastPort) fail('firstPort must not exceed lastPort')
    if (peerFirst + lastPort - firstPort > 65535) fail('peer port range exceeds 65535')
    return { action: 'reserve', expectedVersion: 0, grantVersion, deviceRevision, deliveryRevision, routeAttemptId, routeRevision, transport: value.transport, firstPort, lastPort, peerFirst }
  }
  if (value.action === 'revoke') {
    exactKeys(value, ['action', 'expectedVersion'], 'AWG port reservation revoke')
    if (value.expectedVersion !== 1 && value.expectedVersion !== 2 && value.expectedVersion !== 3) fail('expectedVersion must be one, two or three when revoking an AWG port reservation')
    return { action: 'revoke', expectedVersion: value.expectedVersion }
  }
  fail('AWG port reservation action is invalid')
}

/** Read-only reservation state. Unknown reservations are surfaced as the server's 404. */
export async function getAwgPortReservation(deviceId: string, reservationId: string): Promise<AwgPortReservationSnapshot> {
  return parsedSnapshot(await requestLoose(reservationPath(deviceId, reservationId)))
}

/** Explicit reserve/revoke only; 400/404/409 responses are never retried. */
export async function updateAwgPortReservation(deviceId: string, reservationId: string, input: AwgPortReservationWriteInput): Promise<AwgPortReservationSnapshot> {
  const body = validateWrite(input)
  const snapshot = parsedSnapshot(await requestLoose(reservationPath(deviceId, reservationId), { method: 'PUT', body }))
  const expected = input.action === 'reserve'
    ? { version: 1, status: 'reserved' as const }
    : input.expectedVersion === 1
      ? { version: 3, status: 'released' as const }
      : { version: input.expectedVersion + 1, status: 'withdrawing' as const }
  if (snapshot.version !== expected.version || snapshot.status !== expected.status) {
    throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: `AWG port ${input.action} response must be ${expected.version}/${expected.status}`, body: snapshot })
  }
  return snapshot
}

export function isAwgPortReservationConflict(error: unknown): boolean {
  return isApiError(error) && error.status === 409
}

export function awgPortReservationBadResponse(error: unknown): boolean {
  return isApiError(error) && error.code === 'BAD_RESPONSE'
}

export { ApiError }
