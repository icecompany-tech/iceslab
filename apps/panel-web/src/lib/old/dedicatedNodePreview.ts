import { ApiError } from '@/lib/net/errors'
import { requestLoose } from '@/lib/net/client'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i
const ZERO_UUID = /^0{8}-0{4}-0{4}-0{4}-0{12}$/i
const STATUSES = ['ready', 'unknown', 'stale', 'unsupported'] as const

export type DedicatedNodePreviewStatus = typeof STATUSES[number]

export interface DedicatedNodePreview {
  inventoryStatus: DedicatedNodePreviewStatus
  confirmedIPs: number
  ordinaryBindings: number
  sharedAddresses: number
  otherLeases: number
  dedicatedLeases: number
  cascades: number
  nativeLinks: number
}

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

function nodeUuid(value: string): string {
  if (typeof value !== 'string' || !UUID.test(value) || ZERO_UUID.test(value)) fail('nodeId must be a non-zero UUID')
  return value.toLowerCase()
}

function count(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0) fail(`${name} must be a non-negative safe integer`)
  return value
}

function parsePreview(value: unknown): DedicatedNodePreview {
  try {
    const root = record(value, 'dedicated node preview response')
    exactKeys(root, ['inventoryStatus', 'confirmedIPs', 'ordinaryBindings', 'sharedAddresses', 'otherLeases', 'dedicatedLeases', 'cascades', 'nativeLinks'], 'dedicated node preview response')
    if (typeof root.inventoryStatus !== 'string' || !(STATUSES as readonly string[]).includes(root.inventoryStatus)) fail('inventoryStatus is invalid')
    const preview = {
      inventoryStatus: root.inventoryStatus as DedicatedNodePreviewStatus,
      confirmedIPs: count(root.confirmedIPs, 'confirmedIPs'),
      ordinaryBindings: count(root.ordinaryBindings, 'ordinaryBindings'),
      sharedAddresses: count(root.sharedAddresses, 'sharedAddresses'),
      otherLeases: count(root.otherLeases, 'otherLeases'),
      dedicatedLeases: count(root.dedicatedLeases, 'dedicatedLeases'),
      cascades: count(root.cascades, 'cascades'),
      nativeLinks: count(root.nativeLinks, 'nativeLinks'),
    }
    if (preview.inventoryStatus !== 'ready' && preview.confirmedIPs !== 0) fail('confirmedIPs must be zero unless inventoryStatus is ready')
    return preview
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

export async function getDedicatedNodePreview(nodeId: string): Promise<DedicatedNodePreview> {
  const id = nodeUuid(nodeId)
  return parsePreview(await requestLoose(`/api/product-access/dedicated-nodes/${encodeURIComponent(id)}/preview`))
}
