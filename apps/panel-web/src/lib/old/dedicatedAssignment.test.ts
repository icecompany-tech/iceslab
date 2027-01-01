import { describe, expect, it } from 'vitest'
import { stubServer } from '@/test/app'
import { dedicatedAssignmentBadResponse, getDedicatedAssignment, isDedicatedAssignmentConflict, updateDedicatedAssignment } from './dedicatedAssignment'

const assignmentId = '11111111-1111-4111-8111-111111111111'
const nodeId = '22222222-2222-4222-8222-222222222222'

describe('dedicated assignment typed client', () => {
  it('normalizes the assignment UUID for a strict GET', async () => {
    const s = stubServer({
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 2, status: 'active', leaseVersion: 9 } },
    })
    await expect(getDedicatedAssignment(assignmentId.toUpperCase())).resolves.toEqual({ version: 2, status: 'active', leaseVersion: 9 })
    expect(s.sent).toEqual([{ method: 'GET', path: `/api/product-access/assignments/${assignmentId}/dedicated-node`, body: undefined }])
  })

  it('accepts every server status but rejects zero, extra fields and unknown status', async () => {
    const path = `/api/product-access/assignments/${assignmentId}/dedicated-node`
    for (const status of ['unassigned', 'reserved', 'applying', 'paused', 'withdrawing', 'quarantine', 'released'] as const) {
      stubServer({ [`GET ${path}`]: { body: { version: 1, status, leaseVersion: status === 'unassigned' ? 0 : 2 } } })
      await expect(getDedicatedAssignment(assignmentId)).resolves.toEqual({ version: 1, status, leaseVersion: status === 'unassigned' ? 0 : 2 })
    }
    stubServer({ [`GET ${path}`]: { body: { version: 0, status: 'active', leaseVersion: 2 } } })
    await expect(getDedicatedAssignment(assignmentId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    stubServer({ [`GET ${path}`]: { body: { version: 1, status: 'unassigned', leaseVersion: 1 } } })
    await expect(getDedicatedAssignment(assignmentId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    stubServer({ [`GET ${path}`]: { body: { version: 1, status: 'active', leaseVersion: 0 } } })
    await expect(getDedicatedAssignment(assignmentId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    stubServer({ [`GET ${path}`]: { body: { version: 1, status: 'nope', leaseVersion: 2 } } })
    await expect(getDedicatedAssignment(assignmentId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
    stubServer({ [`GET ${path}`]: { body: { version: 1, status: 'active', leaseVersion: 2, nodeId } } })
    await expect(getDedicatedAssignment(assignmentId)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
  })

  it('sends an exact normalized reserve body and requires the next reserved version', async () => {
    const s = stubServer({
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 2, status: 'reserved' } },
    })
    await expect(updateDedicatedAssignment(assignmentId.toUpperCase(), {
      action: 'reserve', expectedVersion: 1, expectedProductVersion: 7, nodeId: nodeId.toUpperCase(), ttlSeconds: 3600, quarantineSeconds: 7200,
    })).resolves.toEqual({ version: 2, status: 'reserved' })
    expect(s.writes()).toEqual([{
      method: 'PUT',
      path: `/api/product-access/assignments/${assignmentId}/dedicated-node`,
      body: { action: 'reserve', expectedVersion: 1, expectedProductVersion: 7, nodeId, ttlSeconds: 3600, quarantineSeconds: 7200 },
    }])
  })

  it('sends revoke and requires withdrawing at expectedVersion plus one', async () => {
    const s = stubServer({
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 4, status: 'withdrawing' } },
    })
    await expect(updateDedicatedAssignment(assignmentId, { action: 'revoke', expectedVersion: 3, expectedLeaseVersion: 8 })).resolves.toEqual({ version: 4, status: 'withdrawing' })
    expect(s.writes()[0]?.body).toEqual({ action: 'revoke', expectedVersion: 3, expectedLeaseVersion: 8 })
  })

  it('rejects invalid UUIDs, versions, durations and extra write fields before fetch', async () => {
    const s = stubServer({})
    await expect(getDedicatedAssignment('00000000-0000-0000-0000-000000000000')).rejects.toThrow(/non-zero UUID/)
    await expect(updateDedicatedAssignment(assignmentId, { action: 'reserve', expectedVersion: 0, expectedProductVersion: 1, nodeId, ttlSeconds: 1, quarantineSeconds: 1 })).rejects.toThrow(/expectedVersion/)
    await expect(updateDedicatedAssignment(assignmentId, { action: 'reserve', expectedVersion: Number.MAX_SAFE_INTEGER, expectedProductVersion: 1, nodeId, ttlSeconds: 1, quarantineSeconds: 1 })).rejects.toThrow(/expectedVersion/)
    await expect(updateDedicatedAssignment(assignmentId, { action: 'reserve', expectedVersion: 1, expectedProductVersion: 0, nodeId, ttlSeconds: 1, quarantineSeconds: 1 })).rejects.toThrow(/expectedProductVersion/)
    await expect(updateDedicatedAssignment(assignmentId, { action: 'reserve', expectedVersion: 1, expectedProductVersion: 1, nodeId, ttlSeconds: 9_223_372_037, quarantineSeconds: 1 })).rejects.toThrow(/ttlSeconds/)
    await expect(updateDedicatedAssignment(assignmentId, { action: 'reserve', expectedVersion: 1, expectedProductVersion: 1, nodeId, ttlSeconds: 1.5, quarantineSeconds: 1 })).rejects.toThrow(/ttlSeconds/)
    await expect(updateDedicatedAssignment(assignmentId, { action: 'revoke', expectedVersion: 1, expectedLeaseVersion: 2, nodeId } as never)).rejects.toThrow(/unexpected fields/)
    expect(s.writes()).toHaveLength(0)
  })

  it('rejects an unexpected PUT response and surfaces a 409 without retry', async () => {
    const mismatch = stubServer({
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 3, status: 'reserved' } },
    })
    await expect(updateDedicatedAssignment(assignmentId, { action: 'reserve', expectedVersion: 1, expectedProductVersion: 1, nodeId, ttlSeconds: 1, quarantineSeconds: 1 })).rejects.toSatisfy(dedicatedAssignmentBadResponse)
    expect(mismatch.writes()).toHaveLength(1)

    const conflict = stubServer({
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { status: 409, body: { error: 'DEDICATED_ASSIGNMENT_CHANGED' } },
    })
    let error: unknown
    try { await updateDedicatedAssignment(assignmentId, { action: 'revoke', expectedVersion: 1, expectedLeaseVersion: 2 }) } catch (caught) { error = caught }
    expect(isDedicatedAssignmentConflict(error)).toBe(true)
    expect(conflict.writes()).toHaveLength(1)
  })
})
