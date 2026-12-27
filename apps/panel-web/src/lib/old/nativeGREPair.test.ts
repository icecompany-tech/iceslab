import { describe, expect, it } from 'vitest'
import { stubServer } from '@/test/app'
import { getNativeGrePair, isNativeGrePairConflict, nativeGrePairBadResponse, updateNativeGrePair } from './nativeGREPair'
import { isApiError } from '@/lib/net/errors'

const pair = '11111111-1111-4111-8111-111111111111'
const entryNode = '22222222-2222-4222-8222-222222222222'
const exitNode = '33333333-3333-4333-8333-333333333333'
const genericNode = 'aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa'
const entryOuter = '192.0.2.1'
const exitOuter = '192.0.2.2'

describe('native GRE pair typed client', () => {
  it('reads exact absent and existing pair snapshots', async () => {
    const s = stubServer({ [`GET /api/product-access/native-gre-pairs/${pair}`]: () => ({ body: { version: 0, status: 'unassigned' } }) })
    await expect(getNativeGrePair(pair)).resolves.toEqual({ version: 0, status: 'unassigned' })
    expect(s.sent).toHaveLength(1)
    stubServer({ [`GET /api/product-access/native-gre-pairs/${pair}`]: { body: { version: 4, status: 'approved' } } })
    await expect(getNativeGrePair(pair)).resolves.toEqual({ version: 4, status: 'approved' })
    stubServer({ [`GET /api/product-access/native-gre-pairs/${pair}`]: { body: { version: 5, status: 'revoked' } } })
    await expect(getNativeGrePair(pair)).resolves.toEqual({ version: 5, status: 'revoked' })
    stubServer({ [`GET /api/product-access/native-gre-pairs/${pair}`]: { body: { version: Number.MAX_SAFE_INTEGER, status: 'approved' } } })
    await expect(getNativeGrePair(pair)).resolves.toEqual({ version: Number.MAX_SAFE_INTEGER, status: 'approved' })
  })

  it('sends primary and post-revoke approve bodies, normalizing UUIDs and preserving TEST-NET IPv4', async () => {
    const s = stubServer({ [`PUT /api/product-access/native-gre-pairs/${pair}`]: ({ body }) => {
      const request = body as { action: string; expectedVersion: number }
      return { body: { version: request.expectedVersion + 1, status: request.action === 'approve' ? 'approved' : 'revoked' } }
    } })
    await updateNativeGrePair(pair.toUpperCase(), { action: 'approve', expectedVersion: 0, entryNodeId: entryNode.toUpperCase(), entryOuter, exitNodeId: exitNode.toUpperCase(), exitOuter })
    await updateNativeGrePair(pair, { action: 'approve', expectedVersion: 7, entryNodeId: genericNode, entryOuter: '10.0.0.1', exitNodeId: exitNode, exitOuter: '100.64.0.1' })
    await updateNativeGrePair(pair, { action: 'rotate', expectedVersion: 8, entryNodeId: entryNode, entryOuter: '198.51.100.1', exitNodeId: exitNode, exitOuter: '203.0.113.2' })
    await updateNativeGrePair(pair, { action: 'revoke', expectedVersion: 9 })
    expect(s.sent.map(({ method, path, body }) => ({ method, path, body }))).toEqual([
      { method: 'PUT', path: `/api/product-access/native-gre-pairs/${pair}`, body: { action: 'approve', expectedVersion: 0, entryNodeId: entryNode, entryOuter, exitNodeId: exitNode, exitOuter } },
      { method: 'PUT', path: `/api/product-access/native-gre-pairs/${pair}`, body: { action: 'approve', expectedVersion: 7, entryNodeId: genericNode, entryOuter: '10.0.0.1', exitNodeId: exitNode, exitOuter: '100.64.0.1' } },
      { method: 'PUT', path: `/api/product-access/native-gre-pairs/${pair}`, body: { action: 'rotate', expectedVersion: 8, entryNodeId: entryNode, entryOuter: '198.51.100.1', exitNodeId: exitNode, exitOuter: '203.0.113.2' } },
      { method: 'PUT', path: `/api/product-access/native-gre-pairs/${pair}`, body: { action: 'revoke', expectedVersion: 9 } },
    ])
  })

  it('rejects same endpoints, prohibited IPv4, malformed fields and extra fields before fetch', async () => {
    const s = stubServer({})
    await expect(updateNativeGrePair(pair, { action: 'approve', expectedVersion: 0, entryNodeId: entryNode, entryOuter, exitNodeId: entryNode, exitOuter })).rejects.toThrow(/entryNodeId and exitNodeId/)
    await expect(updateNativeGrePair(pair, { action: 'approve', expectedVersion: 0, entryNodeId: entryNode, entryOuter: '0.0.0.0', exitNodeId: exitNode, exitOuter })).rejects.toThrow(/global-unicast/)
    await expect(updateNativeGrePair(pair, { action: 'approve', expectedVersion: 0, entryNodeId: entryNode, entryOuter: '192.0.2.01', exitNodeId: exitNode, exitOuter })).rejects.toThrow(/canonical IPv4/)
    await expect(updateNativeGrePair(pair, { action: 'approve', expectedVersion: 0, entryNodeId: entryNode, entryOuter, exitNodeId: exitNode, exitOuter, extra: true } as never)).rejects.toThrow(/unexpected fields/)
    await expect(updateNativeGrePair(pair, { action: 'revoke', expectedVersion: 0 })).rejects.toThrow(/positive/)
    await expect(updateNativeGrePair(pair, { action: 'rotate', expectedVersion: 0, entryNodeId: entryNode, entryOuter, exitNodeId: exitNode, exitOuter })).rejects.toThrow(/positive/)
    await expect(updateNativeGrePair('00000000-0000-0000-0000-000000000000', { action: 'revoke', expectedVersion: 1 })).rejects.toThrow(/non-zero UUID/)
    expect(s.sent).toHaveLength(0)
  })

  it('rejects extended responses and surfaces one 409 without retry', async () => {
    stubServer({ [`GET /api/product-access/native-gre-pairs/${pair}`]: { body: { version: 1, status: 'approved', entryOuter } } })
    let malformed: unknown
    try { await getNativeGrePair(pair) } catch (caught) { malformed = caught }
    expect(nativeGrePairBadResponse(malformed) && isApiError(malformed)).toBe(true)
    const s = stubServer({ [`PUT /api/product-access/native-gre-pairs/${pair}`]: { status: 409, body: { error: 'NATIVE_GRE_PAIR_CHANGED' } } })
    let conflict: unknown
    try { await updateNativeGrePair(pair, { action: 'revoke', expectedVersion: 2 }) } catch (caught) { conflict = caught }
    expect(isNativeGrePairConflict(conflict)).toBe(true)
    expect(s.sent).toHaveLength(1)
    const invalid = stubServer({ [`PUT /api/product-access/native-gre-pairs/${pair}`]: { status: 400, body: { error: 'INVALID_NATIVE_GRE_PAIR' } } })
    await expect(updateNativeGrePair(pair, { action: 'revoke', expectedVersion: 2 })).rejects.toMatchObject({ status: 400, code: 'INVALID_NATIVE_GRE_PAIR' })
    expect(invalid.sent).toHaveLength(1)
  })

  it('requires each write response to advance exactly once with its action status', async () => {
    const s = stubServer({ [`PUT /api/product-access/native-gre-pairs/${pair}`]: { body: { version: 9, status: 'approved' } } })
    await expect(updateNativeGrePair(pair, { action: 'revoke', expectedVersion: 8 })).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    expect(s.sent).toHaveLength(1)
  })
})
