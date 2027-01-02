// @vitest-environment jsdom
import userEvent from '@testing-library/user-event'
import { screen, waitFor } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { QueryClient } from '@tanstack/react-query'
import SharedPoolPanel from './SharedPoolPanel'
import { renderApp, stubServer } from '@/test/app'
import type { ProductAccessAssignment } from '@/lib/old/productAccess'

const productId = '11111111-1111-4111-8111-111111111111'
const nodeId = 'node-1'
const addressId = '22222222-2222-4222-8222-222222222222'
const userId = '33333333-3333-4333-8333-333333333333'
const squadId = '44444444-4444-4444-8444-444444444444'
const grantId = '55555555-5555-4555-8555-555555555555'

describe('SharedPoolPanel', () => {
  it.each([403, 409])('keeps the assignment and shows a failed release (%i) after closing confirm', async status => {
    const userId = '33333333-3333-4333-8333-333333333333'
    const squadId = '44444444-4444-4444-8444-444444444444'
    const route = `/api/product-access/products/${productId}/shared-pool`
    const availabilityRoute = `${route}/availability`
    const server = stubServer({
      [`GET ${availabilityRoute}`]: { body: {
        productId, nodeId, revision: 7,
        candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 1 }],
        assignments: [{ userId, squadId, addressId }],
      } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, state: 'confirmed' }] } },
      [`PUT ${route}`]: { status, body: { error: status === 409 ? 'SHARED_POOL_CHANGED' : 'FORBIDDEN' } },
    })
    renderApp(<SharedPoolPanel productId={productId} onClose={() => undefined} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Отозвать' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    expect((await screen.findByRole('alert')).textContent).toBeTruthy()
    expect(screen.getByText(`user ${userId}`)).toBeTruthy()
    expect(screen.queryByText(/Операция принята/)).toBeNull()
    expect((screen.getByRole('button', { name: 'Отозвать' }) as HTMLButtonElement).disabled).toBe(status === 409)
    expect(server.writes()).toHaveLength(1)
    expect(server.writes()[0]?.body).toEqual({ action: 'revoke', expectedRevision: 7, userId })
    if (status === 409) {
      await userEvent.click(screen.getByRole('button', { name: 'Обновить' }))
      await waitFor(() => expect((screen.getByRole('button', { name: 'Отозвать' }) as HTMLButtonElement).disabled).toBe(false))
      expect(server.writes()).toHaveLength(1)
    } else {
      expect(screen.getByRole('alert').textContent).toContain('Место не освобождено')
    }
  })

  it('keeps explicit clear available when inventory is stale and sends an empty configure', async () => {
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 2, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }], assignments: [] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'stale', addresses: [] } },
      [`PUT /api/product-access/products/${productId}/shared-pool`]: { body: { productId, nodeId, revision: 3, candidates: [], assignments: [] } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} onClose={() => undefined} />)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Очистить каталог' })).toBeTruthy())
    expect((screen.getByRole('button', { name: 'Очистить каталог' }) as HTMLButtonElement).disabled).toBe(false)
    await userEvent.click(screen.getByRole('button', { name: 'Очистить каталог' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]?.body).toEqual({ action: 'configure', expectedRevision: 2, softLimit: 50, hardLimit: 100, candidates: [] })
  })

  it('lets a newly discovered candidate inherit common defaults without retyping values', async () => {
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 0, candidates: [], assignments: [] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] } },
      [`PUT /api/product-access/products/${productId}/shared-pool`]: { body: { productId, nodeId, revision: 1, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }], assignments: [] } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} onClose={() => undefined} />)
    await waitFor(() => expect(screen.getByRole('checkbox')).toBeTruthy())
    await userEvent.click(screen.getByRole('checkbox'))
    expect((screen.getByRole('button', { name: 'Сохранить резерв' }) as HTMLButtonElement).disabled).toBe(false)
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить резерв' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Подтвердить' })).toBeTruthy())
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]?.body).toEqual({ action: 'configure', expectedRevision: 0, softLimit: 50, hardLimit: 100, candidates: [{ addressId, weight: 1 }] })
  })

  it('applies a saved address only to the single ordinary user grant and queues the action', async () => {
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 1 }], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, state: 'confirmed' }] } },
      [`PUT /api/product-access/assignments/${grantId}/personal-source`]: { body: { version: 8, status: 'queued' } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 4, productId, userId, denied: false, revoked: false }]} onClose={() => undefined} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Применить к user grant' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]?.path).toBe(`/api/product-access/assignments/${grantId}/personal-source`)
    expect(server.writes()[0]?.body).toEqual({ action: 'attachShared', expectedVersion: 4, expectedRevision: 7, addressId })
    expect((await screen.findByRole('status')).textContent).toContain('очередь')
  })

  it('revokes only a marked shared ticket and explains that deletion must finish first', async () => {
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 1 }], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, state: 'confirmed' }] } },
      [`PUT /api/product-access/assignments/${grantId}/personal-source`]: { body: { version: 9, status: 'queued' } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 8, productId, userId, sharedSource: true, leaseVerified: false, denied: false, revoked: false }]} onClose={() => undefined} />)
    expect(await screen.findByText('Ожидается ACK агента')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Отозвать доступ' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]?.body).toEqual({ action: 'revoke', expectedVersion: 8 })
    expect(await screen.findByText(/удаления shared-ticket/)).toBeTruthy()
  })

  it('does not offer shared-ticket revoke for a private or ordinary grant', async () => {
    stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 1 }], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, state: 'confirmed' }] } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 8, productId, userId, leaseVerified: true, denied: false, revoked: false }]} onClose={() => undefined} />)
    await screen.findByText('Нет подходящего shared-ticket для отзыва.')
    expect(screen.queryByRole('button', { name: 'Отозвать доступ' })).toBeNull()
  })

  it('revalidates the grant type and version before confirming a source change', async () => {
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 1 }], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, state: 'confirmed' }] } },
      [`PUT /api/product-access/assignments/${grantId}/personal-source`]: { body: { version: 9, status: 'queued' } },
    })
    const assignments: ProductAccessAssignment[] = [{ id: grantId, version: 8, productId, userId, denied: false, revoked: false }]
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={assignments} onClose={() => undefined} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Применить к user grant' }))
    assignments[0] = { ...assignments[0]!, version: 9 }
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('изменился'))
    expect(server.writes()).toHaveLength(0)
  })

  it('previews and commits one recovery batch only from a failed address to a healthy candidate', async () => {
    const failedAddressId = addressId
    const targetAddressId = '66666666-6666-4666-8666-666666666666'
    const recoveryPath = `/api/product-access/products/${productId}/shared-pool/recovery`
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [
        { addressId: failedAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1 },
        { addressId: targetAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 },
      ], assignments: [{ userId, squadId, addressId: failedAddressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: failedAddressId, up: false, state: 'excluded' }, { id: targetAddressId, up: true, state: 'confirmed' }] } },
      [`POST ${recoveryPath}`]: request => ({ body: { revision: (request.body as { action: string }).action === 'commit' ? 8 : 7, digest: 'digest-7', moves: [{ userId, fromAddressId: failedAddressId, toAddressId: targetAddressId }] } }),
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 8, productId, userId, denied: false, revoked: false }]} onClose={() => undefined} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Предпросмотр восстановления' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]?.body).toEqual({ action: 'preview', expectedRevision: 7, failedAddressId })
    await userEvent.click(await screen.findByRole('button', { name: 'Подтвердить партию' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(2))
    expect(server.writes()[1]?.body).toEqual({ action: 'commit', expectedRevision: 7, failedAddressId, digest: 'digest-7', batchSize: 1 })
    expect(await screen.findByText(/Партия восстановления поставлена в очередь/)).toBeTruthy()
  })

  it('blocks a recovery commit after a single 409 until explicit refresh', async () => {
    const targetAddressId = '66666666-6666-4666-8666-666666666666'
    const recoveryPath = `/api/product-access/products/${productId}/shared-pool/recovery`
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [
        { addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1 },
        { addressId: targetAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 },
      ], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, up: false, state: 'excluded' }, { id: targetAddressId, up: true, state: 'confirmed' }] } },
      [`POST ${recoveryPath}`]: request => ({ status: (request.body as { action: string }).action === 'commit' ? 409 : 200, body: (request.body as { action: string }).action === 'commit' ? { error: 'SHARED_POOL_CHANGED' } : { revision: 7, digest: 'digest-409', moves: [{ userId, fromAddressId: addressId, toAddressId: targetAddressId }] } }),
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 8, productId, userId, denied: false, revoked: false }]} onClose={() => undefined} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Предпросмотр восстановления' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Подтвердить партию' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(2))
    expect(await screen.findByText(/Все записи заблокированы до явного обновления/)).toBeTruthy()
    expect(screen.queryByRole('button', { name: 'Подтвердить партию' })).toBeNull()
  })

  it('shows only the first 25 moves from a larger preview and commits exactly that batch', async () => {
    const failedAddressId = addressId
    const targetAddressId = '66666666-6666-4666-8666-666666666666'
    const users = Array.from({ length: 26 }, (_, index) => `70000000-0000-4000-8000-${String(index + 1).padStart(12, '0')}`)
    const grants: ProductAccessAssignment[] = users.map((item, index) => ({ id: `80000000-0000-4000-8000-${String(index + 1).padStart(12, '0')}`, version: 1, productId, userId: item, denied: false, revoked: false }))
    const recoveryPath = `/api/product-access/products/${productId}/shared-pool/recovery`
    const moves = users.map((item) => ({ userId: item, fromAddressId: failedAddressId, toAddressId: targetAddressId }))
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [
        { addressId: failedAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 26 },
        { addressId: targetAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 },
      ], assignments: users.map((item) => ({ userId: item, squadId, addressId: failedAddressId })) } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: failedAddressId, up: false, state: 'excluded' }, { id: targetAddressId, up: true, state: 'confirmed' }] } },
      [`POST ${recoveryPath}`]: request => ({ body: { revision: (request.body as { action: string }).action === 'commit' ? 8 : 7, digest: 'digest-26', moves } }),
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={grants} onClose={() => undefined} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Предпросмотр восстановления' }))
    await waitFor(() => expect(screen.getByText(/показана партия 25/)).toBeTruthy())
    expect(screen.getAllByText(`${failedAddressId} → ${targetAddressId}`)).toHaveLength(25)
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить партию' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(2))
    expect(server.writes()[1]?.body).toEqual({ action: 'commit', expectedRevision: 7, failedAddressId, digest: 'digest-26', batchSize: 25 })
  })

  it('does not offer recovery for a live up address even when candidate health is false', async () => {
    stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1 }], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, up: true, state: 'conflict' }] } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 1, productId, userId, denied: false, revoked: false }]} onClose={() => undefined} />)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Предпросмотр восстановления' })).toBeNull())
  })

  it('offers recovery for an assigned up address only when dedicatedConflict is explicit and inventory confirms it', async () => {
    const targetAddressId = '66666666-6666-4666-8666-666666666666'
    const recoveryPath = `/api/product-access/products/${productId}/shared-pool/recovery`
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [
        { addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1, dedicatedConflict: true },
        { addressId: targetAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 },
      ], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, kind: 'host', up: true, state: 'confirmed' }, { id: targetAddressId, kind: 'host', up: true, state: 'confirmed' }] } },
      [`POST ${recoveryPath}`]: { body: { revision: 8, digest: 'digest-conflict', moves: [{ userId, fromAddressId: addressId, toAddressId: targetAddressId }] } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 1, productId, userId, denied: false, revoked: false }]} onClose={() => undefined} />)
    expect(await screen.findByText(/Конфликт с арендой VPS/)).toBeTruthy()
    await userEvent.click(await screen.findByRole('button', { name: 'Предпросмотр восстановления' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]?.body).toEqual({ action: 'preview', expectedRevision: 7, failedAddressId: addressId })
    expect(await screen.findByText(/показана партия 1/)).toBeTruthy()
  })

  it('retains an occupied dedicated-conflict candidate while adding a healthy confirmed address', async () => {
    const targetAddressId = '66666666-6666-4666-8666-666666666666'
    const route = `/api/product-access/products/${productId}/shared-pool`
    const availabilityRoute = `${route}/availability`
    const server = stubServer({
      [`GET ${availabilityRoute}`]: { body: { productId, nodeId, revision: 7, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1, dedicatedConflict: true }], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, up: true, state: 'confirmed' }, { id: targetAddressId, up: true, state: 'confirmed' }] } },
      [`PUT ${route}`]: { body: { productId, nodeId, revision: 8, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1, dedicatedConflict: true }, { addressId: targetAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }], assignments: [{ userId, squadId, addressId }] } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} onClose={() => undefined} />)
    await waitFor(() => expect(screen.getAllByRole('checkbox')).toHaveLength(2))
    expect((screen.getAllByRole('checkbox')[0] as HTMLInputElement).disabled).toBe(true)
    await userEvent.click(screen.getAllByRole('checkbox')[1]!)
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить резерв' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]?.body).toMatchObject({ action: 'configure', expectedRevision: 7, candidates: [{ addressId }, { addressId: targetAddressId }] })
  })

  it('rejects a tunnel source and a dedicated-conflict target even when target health is contradictory', async () => {
    const targetAddressId = '66666666-6666-4666-8666-666666666666'
    const recoveryPath = `/api/product-access/products/${productId}/shared-pool/recovery`
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [
        { addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1, dedicatedConflict: true },
        { addressId: targetAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0, dedicatedConflict: true },
      ], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: { nodeId, status: 'ready', addresses: [{ id: addressId, kind: 'tunnel', up: true, state: 'confirmed' }, { id: targetAddressId, kind: 'host', up: true, state: 'confirmed' }] } },
      [`POST ${recoveryPath}`]: { body: { revision: 8, digest: 'should-not-send', moves: [{ userId, fromAddressId: addressId, toAddressId: targetAddressId }] } },
    })
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 1, productId, userId, denied: false, revoked: false }]} onClose={() => undefined} />)
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Предпросмотр восстановления' })).toBeNull())
    expect(server.writes()).toHaveLength(0)
  })

  it('drops a recovery plan when a source or target public IP changes before confirm', async () => {
    const targetAddressId = '66666666-6666-4666-8666-666666666666'
    const recoveryPath = `/api/product-access/products/${productId}/shared-pool/recovery`
    const inventoryResponse = { nodeId, status: 'ready', addresses: [{ id: addressId, kind: 'host', up: true, publicIp: '203.0.113.10', state: 'confirmed' }, { id: targetAddressId, kind: 'host', up: true, publicIp: '203.0.113.11', state: 'confirmed' }] }
    const server = stubServer({
      [`GET /api/product-access/products/${productId}/shared-pool/availability`]: { body: { productId, nodeId, revision: 7, candidates: [{ addressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1, dedicatedConflict: true }, { addressId: targetAddressId, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }], assignments: [{ userId, squadId, addressId }] } },
      [`GET /api/nodes/${nodeId}/address-inventory`]: { body: inventoryResponse },
      [`POST ${recoveryPath}`]: { body: { revision: 8, digest: 'digest-ip', moves: [{ userId, fromAddressId: addressId, toAddressId: targetAddressId }] } },
    })
    const client = new QueryClient()
    renderApp(<SharedPoolPanel productId={productId} nodeId={nodeId} productAssignments={[{ id: grantId, version: 1, productId, userId, denied: false, revoked: false }]} onClose={() => undefined} />, { client })
    await userEvent.click(await screen.findByRole('button', { name: 'Предпросмотр восстановления' }))
    await screen.findByText(/показана партия 1/)
    client.setQueryData(['node-address-inventory', nodeId], {
      ...inventoryResponse,
      addresses: inventoryResponse.addresses.map((address, index) => index === 0 ? { ...address, publicIp: '203.0.113.99' } : address),
    })
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить партию' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Подтвердить партию' })).toBeNull())
    expect(screen.getByRole('alert').textContent).toContain('заблокированы')
    expect(server.writes()).toHaveLength(1)
  })
})
