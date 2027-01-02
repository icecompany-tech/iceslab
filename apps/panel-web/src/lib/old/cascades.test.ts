import { describe, expect, it } from 'vitest'
import { CASCADE_GRE_ACCEPT, listCascades } from '@/lib/old/cascades'
import { stubServer } from '@/test/app'

describe('cascade GRE response negotiation', () => {
  it('opts into GRE response fields and keeps application/json as fallback', async () => {
    const server = stubServer({ 'GET /api/cascades': { body: { cascades: [] } } })
    await listCascades()
    expect(server.sent[0]?.accept).toBe('application/vnd.iceslab.cascade-gre+json, application/json;q=0.8')
    expect(server.sent[0]?.accept).toBe(CASCADE_GRE_ACCEPT)
  })
})
