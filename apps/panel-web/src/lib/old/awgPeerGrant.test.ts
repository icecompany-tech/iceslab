import { describe, expect, it } from 'vitest'
import { stubServer } from '@/test/app'
import { awgPeerGrantBadResponse, getAwgPeerGrant, isAwgPeerGrantConflict, updateAwgPeerGrant } from './awgPeerGrant'
import { isApiError } from '@/lib/net/errors'

const device = '11111111-1111-4111-8111-111111111111'
const binding = '22222222-2222-4222-8222-222222222222'
const lease = '33333333-3333-4333-8333-333333333333'
const genericUuid = 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa'

describe('AWG peer grant typed client', () => {
  it('reads the exact unassigned, assigned and revoked snapshots', async () => {
    const s = stubServer({ [`GET /api/product-access/awg-devices/${device}/exit`]: () => ({ body: { version: 0, status: 'unassigned' } }) })
    await expect(getAwgPeerGrant(device)).resolves.toEqual({ version: 0, status: 'unassigned' })
    expect(s.sent).toHaveLength(1)
    stubServer({ [`GET /api/product-access/awg-devices/${device}/exit`]: { body: { version: 4, status: 'assigned' } } })
    await expect(getAwgPeerGrant(device)).resolves.toEqual({ version: 4, status: 'assigned' })
    stubServer({ [`GET /api/product-access/awg-devices/${device}/exit`]: { body: { version: 5, status: 'revoked' } } })
    await expect(getAwgPeerGrant(device)).resolves.toEqual({ version: 5, status: 'revoked' })
  })

  it('normalizes UUIDs and sends only the explicit assign or revoke body', async () => {
    const s = stubServer({ [`PUT /api/product-access/awg-devices/${device}/exit`]: { body: { version: 1, status: 'assigned' } } })
    await updateAwgPeerGrant(device.toUpperCase(), {
      action: 'assign', expectedVersion: 0, deviceRevision: 7, deliveryRevision: 8, bindingId: binding.toUpperCase(), leaseId: lease.toUpperCase(), leaseVersion: 9,
    })
    await updateAwgPeerGrant(device, {
      action: 'assign', expectedVersion: 12, deviceRevision: 10, deliveryRevision: 11, bindingId: genericUuid, leaseId: genericUuid, leaseVersion: 12,
    })
    await updateAwgPeerGrant(device, { action: 'revoke', expectedVersion: 1 })
    expect(s.sent.map(({ method, path, body }) => ({ method, path, body }))).toEqual([
      { method: 'PUT', path: `/api/product-access/awg-devices/${device}/exit`, body: { action: 'assign', expectedVersion: 0, deviceRevision: 7, deliveryRevision: 8, bindingId: binding, leaseId: lease, leaseVersion: 9 } },
      { method: 'PUT', path: `/api/product-access/awg-devices/${device}/exit`, body: { action: 'assign', expectedVersion: 12, deviceRevision: 10, deliveryRevision: 11, bindingId: genericUuid, leaseId: genericUuid, leaseVersion: 12 } },
      { method: 'PUT', path: `/api/product-access/awg-devices/${device}/exit`, body: { action: 'revoke', expectedVersion: 1 } },
    ])
  })

  it('rejects unsafe versions, UUIDs, actions and extra fields before fetch', async () => {
    const s = stubServer({})
    await expect(updateAwgPeerGrant(device, { action: 'assign', expectedVersion: Number.MAX_SAFE_INTEGER, deviceRevision: 1, deliveryRevision: 1, bindingId: binding, leaseId: lease, leaseVersion: 1 })).rejects.toThrow(/MAX_SAFE_INTEGER/)
    await expect(updateAwgPeerGrant(device, { action: 'assign', expectedVersion: 0, deviceRevision: 0, deliveryRevision: 1, bindingId: binding, leaseId: lease, leaseVersion: 1 })).rejects.toThrow(/deviceRevision/)
    await expect(updateAwgPeerGrant(device, { action: 'assign', expectedVersion: 0, deviceRevision: 1, deliveryRevision: 1, bindingId: 'not-a-uuid', leaseId: lease, leaseVersion: 1 })).rejects.toThrow(/bindingId/)
    await expect(updateAwgPeerGrant(device, { action: 'revoke', expectedVersion: 0 })).rejects.toThrow(/positive/)
    await expect(updateAwgPeerGrant(device, { action: 'revoke', expectedVersion: 1, extra: true } as never)).rejects.toThrow(/unexpected fields/)
    await expect(updateAwgPeerGrant('not-a-uuid', { action: 'revoke', expectedVersion: 1 })).rejects.toThrow(/deviceId/)
    await expect(updateAwgPeerGrant('00000000-0000-0000-0000-000000000000', { action: 'revoke', expectedVersion: 1 })).rejects.toThrow(/non-zero UUID/)
    expect(s.sent).toHaveLength(0)
  })

  it('rejects malformed or extended responses and surfaces one 409 without retry', async () => {
    stubServer({ [`GET /api/product-access/awg-devices/${device}/exit`]: { body: { version: 0, status: 'assigned' } } })
    let malformed: unknown
    try { await getAwgPeerGrant(device) } catch (caught) { malformed = caught }
    expect(awgPeerGrantBadResponse(malformed) && isApiError(malformed)).toBe(true)
    stubServer({ [`GET /api/product-access/awg-devices/${device}/exit`]: { body: { version: 2, status: 'revoked', leaseId: lease } } })
    await expect(getAwgPeerGrant(device)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    const s = stubServer({ [`PUT /api/product-access/awg-devices/${device}/exit`]: { status: 409, body: { error: 'AWG_PEER_GRANT_CHANGED' } } })
    let conflict: unknown
    try { await updateAwgPeerGrant(device, { action: 'revoke', expectedVersion: 2 }) } catch (caught) { conflict = caught }
    expect(isAwgPeerGrantConflict(conflict)).toBe(true)
    expect(s.sent).toHaveLength(1)
  })
})
