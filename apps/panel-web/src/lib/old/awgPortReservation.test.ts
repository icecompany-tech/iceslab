import { describe, expect, it } from 'vitest'
import { stubServer } from '@/test/app'
import { awgPortReservationBadResponse, getAwgPortReservation, isAwgPortReservationConflict, updateAwgPortReservation } from './awgPortReservation'
import { isApiError } from '@/lib/net/errors'

const device = '11111111-1111-4111-8111-111111111111'
const reservation = '22222222-2222-4222-8222-222222222222'
const attempt = '33333333-3333-4333-8333-333333333333'

describe('AWG port reservation typed client', () => {
  it('reads strict lifecycle snapshots and rejects extra response fields', async () => {
    const s = stubServer({ [`GET /api/product-access/awg-devices/${device}/ports/${reservation}`]: () => ({ body: { version: 1, status: 'reserved' } }) })
    await expect(getAwgPortReservation(device, reservation)).resolves.toEqual({ version: 1, status: 'reserved' })
    expect(s.sent).toHaveLength(1)
    stubServer({ [`GET /api/product-access/awg-devices/${device}/ports/${reservation}`]: { body: { version: 2, status: 'active' } } })
    await expect(getAwgPortReservation(device, reservation)).resolves.toEqual({ version: 2, status: 'active' })
    stubServer({ [`GET /api/product-access/awg-devices/${device}/ports/${reservation}`]: { body: { version: 3, status: 'released' } } })
    await expect(getAwgPortReservation(device, reservation)).resolves.toEqual({ version: 3, status: 'released' })
    stubServer({ [`GET /api/product-access/awg-devices/${device}/ports/${reservation}`]: { body: { version: 1, status: 'reserved', extra: true } } })
    await expect(getAwgPortReservation(device, reservation)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
  })

  it('sends exact reserve twice and then revoke, preserving the strict port range', async () => {
    const s = stubServer({ [`PUT /api/product-access/awg-devices/${device}/ports/${reservation}`]: ({ body }) => ({ body: (body as { action: string }).action === 'revoke' ? { version: 3, status: 'released' } : { version: 1, status: 'reserved' } }) })
    const reserve = { action: 'reserve' as const, expectedVersion: 0 as const, grantVersion: 4, deviceRevision: 5, deliveryRevision: 6, routeAttemptId: attempt.toUpperCase(), routeRevision: 7, transport: 'udp' as const, firstPort: 20000, lastPort: 20009, peerFirst: 30000 }
    await updateAwgPortReservation(device.toUpperCase(), reservation.toUpperCase(), reserve)
    await updateAwgPortReservation(device, reservation, reserve)
    await updateAwgPortReservation(device, reservation, { action: 'revoke', expectedVersion: 1 })
    expect(s.sent.map(({ method, path, body }) => ({ method, path, body }))).toEqual([
      { method: 'PUT', path: `/api/product-access/awg-devices/${device}/ports/${reservation}`, body: { ...reserve, routeAttemptId: attempt } },
      { method: 'PUT', path: `/api/product-access/awg-devices/${device}/ports/${reservation}`, body: { ...reserve, routeAttemptId: attempt } },
      { method: 'PUT', path: `/api/product-access/awg-devices/${device}/ports/${reservation}`, body: { action: 'revoke', expectedVersion: 1 } },
    ])
  })

  it('rejects unsafe UUIDs, versions, transports and port ranges before fetch', async () => {
    const s = stubServer({})
    const base = { action: 'reserve' as const, expectedVersion: 0 as const, grantVersion: 1, deviceRevision: 1, deliveryRevision: 1, routeAttemptId: attempt, routeRevision: 1, transport: 'tcp' as const, firstPort: 1000, lastPort: 1009, peerFirst: 2000 }
    await expect(updateAwgPortReservation(device, reservation, { ...base, grantVersion: 0 })).rejects.toThrow(/grantVersion/)
    await expect(updateAwgPortReservation(device, reservation, { ...base, routeAttemptId: 'not-a-uuid' })).rejects.toThrow(/routeAttemptId/)
    await expect(updateAwgPortReservation(device, reservation, { ...base, transport: 'icmp' as never })).rejects.toThrow(/transport/)
    await expect(updateAwgPortReservation(device, reservation, { ...base, firstPort: 0 })).rejects.toThrow(/firstPort/)
    await expect(updateAwgPortReservation(device, reservation, { ...base, firstPort: 1010, lastPort: 1009 })).rejects.toThrow(/firstPort/)
    await expect(updateAwgPortReservation(device, reservation, { ...base, firstPort: 65530, lastPort: 65535, peerFirst: 65535 })).rejects.toThrow(/peer port range/)
    await expect(updateAwgPortReservation(device, reservation, { ...base, extra: true } as never)).rejects.toThrow(/unexpected fields/)
    await expect(updateAwgPortReservation(device, reservation, { action: 'revoke', expectedVersion: 4 } as never)).rejects.toThrow(/one, two or three/)
    await expect(updateAwgPortReservation('00000000-0000-0000-0000-000000000000', reservation, { action: 'revoke', expectedVersion: 1 })).rejects.toThrow(/non-zero UUID/)
    expect(s.sent).toHaveLength(0)
  })

  it('surfaces 404 and one 409 without retry and checks revoke response shape', async () => {
    stubServer({ [`GET /api/product-access/awg-devices/${device}/ports/${reservation}`]: { status: 404, body: { error: 'NOT_FOUND' } } })
    await expect(getAwgPortReservation(device, reservation)).rejects.toMatchObject({ status: 404, code: 'NOT_FOUND' })
    const s = stubServer({ [`PUT /api/product-access/awg-devices/${device}/ports/${reservation}`]: { status: 409, body: { error: 'AWG_PORT_CHANGED' } } })
    let conflict: unknown
    try { await updateAwgPortReservation(device, reservation, { action: 'revoke', expectedVersion: 1 }) } catch (caught) { conflict = caught }
    expect(isAwgPortReservationConflict(conflict)).toBe(true)
    expect(s.sent).toHaveLength(1)
    stubServer({ [`GET /api/product-access/awg-devices/${device}/ports/${reservation}`]: { body: { version: 0, status: 'reserved' } } })
    let malformed: unknown
    try { await getAwgPortReservation(device, reservation) } catch (caught) { malformed = caught }
    expect(awgPortReservationBadResponse(malformed) && isApiError(malformed)).toBe(true)
  })

  it('revokes applying and active reservations with withdrawing and the next version', async () => {
    const s = stubServer({ [`PUT /api/product-access/awg-devices/${device}/ports/${reservation}`]: ({ body }) => {
      const expected = (body as { expectedVersion: number }).expectedVersion
      return { body: { version: expected + 1, status: 'withdrawing' } }
    } })
    await expect(updateAwgPortReservation(device, reservation, { action: 'revoke', expectedVersion: 2 })).resolves.toEqual({ version: 3, status: 'withdrawing' })
    await expect(updateAwgPortReservation(device, reservation, { action: 'revoke', expectedVersion: 3 })).resolves.toEqual({ version: 4, status: 'withdrawing' })
    expect(s.sent.map(({ body }) => body)).toEqual([{ action: 'revoke', expectedVersion: 2 }, { action: 'revoke', expectedVersion: 3 }])
  })
})
