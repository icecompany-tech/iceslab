import { afterEach, describe, expect, it, vi } from 'vitest'
import { api } from '@/lib/old/api'
import { createApiToken } from '@/lib/old/settings'

describe('createApiToken', () => {
  afterEach(() => vi.restoreAllMocks())

  it('rejects an empty or whitespace-only scope list before network', async () => {
    const post = vi.spyOn(api, 'post')
    await expect(createApiToken({ name: 'empty', scopes: [] })).rejects.toThrow(/explicit scope/)
    await expect(createApiToken({ name: 'blank', scopes: ['  '] })).rejects.toThrow(/explicit scope/)
    expect(post).not.toHaveBeenCalled()
  })

  it('sends the explicitly selected scopes unchanged', async () => {
    const post = vi.spyOn(api, 'post').mockResolvedValue({ data: { id: 't', name: 'limited', scopes: ['nodes:read'], lastUsedAt: null, createdAt: '2026-12-29T00:00:00Z', token: 'once' } })
    await createApiToken({ name: 'limited', scopes: ['nodes:read'] })
    expect(post).toHaveBeenCalledWith('/api/api-tokens', { name: 'limited', scopes: ['nodes:read'] })
  })
})
