import { describe, expect, it, vi } from 'vitest'
import { changeRegionalPool } from '@/lib/old/regionalPool'

const cascadeId = '11111111-1111-4111-8111-111111111111'
const directionId = '22222222-2222-4222-8222-222222222222'
const regionId = '33333333-3333-4333-8333-333333333333'
const nodeId = '44444444-4444-4444-8444-444444444444'
const digest = 'a'.repeat(64)
const response = { status: 'preview', tag: 7, before: [nodeId], after: [nodeId], syncNodes: [nodeId], digest }

describe('regional pool client', () => {
  it('normalizes UUIDs and sends an exact preview body', async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify(response), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(changeRegionalPool(cascadeId.toUpperCase(), { mode: 'preview', action: 'add', directionId: directionId.toUpperCase(), regionId: regionId.toUpperCase(), nodeId: nodeId.toUpperCase() })).resolves.toEqual(response)
    const previewCall = fetchMock.mock.calls[0] as unknown as [RequestInfo, RequestInit]
    expect(JSON.parse(previewCall[1].body as string)).toEqual({ mode: 'preview', action: 'add', directionId, regionId, nodeId })
  })

  it('requires the digest only for apply and accepts only queued', async () => {
    const fetchMock = vi.fn(async () => new Response(JSON.stringify({ status: 'queued' }), { status: 200 }))
    vi.stubGlobal('fetch', fetchMock)
    await expect(changeRegionalPool(cascadeId, { mode: 'apply', action: 'remove', directionId, regionId, nodeId, expectedDigest: digest })).resolves.toEqual({ status: 'queued' })
    const applyCall = fetchMock.mock.calls[0] as unknown as [RequestInfo, RequestInit]
    expect(JSON.parse(applyCall[1].body as string)).toEqual({ mode: 'apply', action: 'remove', directionId, regionId, nodeId, expectedDigest: digest })
    await expect(changeRegionalPool(cascadeId, { mode: 'apply', action: 'remove', directionId, regionId, nodeId } as never)).rejects.toThrow()
  })

  it('rejects duplicate IDs and non-canonical digest responses', async () => {
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ ...response, after: [nodeId, nodeId] }), { status: 200 })))
    await expect(changeRegionalPool(cascadeId, { mode: 'preview', action: 'add', directionId, regionId, nodeId })).rejects.toThrow()
    vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ ...response, digest: 'A'.repeat(64) }), { status: 200 })))
    await expect(changeRegionalPool(cascadeId, { mode: 'preview', action: 'add', directionId, regionId, nodeId })).rejects.toThrow()
  })
})
