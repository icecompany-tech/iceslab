import { describe, expect, it } from 'vitest'
import { stubServer } from '@/test/app'
import { getDedicatedNodePreview } from './dedicatedNodePreview'

const nodeId = '11111111-1111-4111-8111-111111111111'

describe('dedicated node preview typed client', () => {
  it('reads the exact read-only preview and normalizes the node UUID', async () => {
    const s = stubServer({
      [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: {
        body: { inventoryStatus: 'ready', confirmedIPs: 2, sharedAddresses: 3, otherLeases: 4, dedicatedLeases: 1, cascades: 5, nativeLinks: 6, ordinaryBindings: 7 },
      },
    })
    await expect(getDedicatedNodePreview(nodeId.toUpperCase())).resolves.toEqual({ inventoryStatus: 'ready', confirmedIPs: 2, sharedAddresses: 3, otherLeases: 4, dedicatedLeases: 1, cascades: 5, nativeLinks: 6, ordinaryBindings: 7 })
    expect(s.sent).toEqual([{ method: 'GET', path: `/api/product-access/dedicated-nodes/${nodeId}/preview`, body: undefined }])
  })

  it('rejects an invalid UUID, extra fields and non-zero confirmed IPs when inventory is stale', async () => {
    const s = stubServer({})
    await expect(getDedicatedNodePreview('not-a-uuid')).rejects.toThrow(/nodeId/)
    stubServer({ [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: { body: { inventoryStatus: 'ready', confirmedIPs: 1, sharedAddresses: 0, otherLeases: 0, dedicatedLeases: 0, cascades: 0, nativeLinks: 0, ordinaryBindings: 0, secret: 'no' } } })
    await expect(getDedicatedNodePreview(nodeId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    stubServer({ [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: { body: { inventoryStatus: 'stale', confirmedIPs: 1, sharedAddresses: 0, otherLeases: 0, dedicatedLeases: 0, cascades: 0, nativeLinks: 0, ordinaryBindings: 0 } } })
    await expect(getDedicatedNodePreview(nodeId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    stubServer({ [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: { body: { inventoryStatus: 'ready', confirmedIPs: 0, sharedAddresses: 0, otherLeases: 0, dedicatedLeases: 0, cascades: 0, nativeLinks: 0, ordinaryBindings: -1 } } })
    await expect(getDedicatedNodePreview(nodeId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    expect(s.sent).toHaveLength(0)
  })
})
