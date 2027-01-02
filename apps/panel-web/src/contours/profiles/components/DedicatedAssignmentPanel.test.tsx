// @vitest-environment jsdom
import userEvent from '@testing-library/user-event'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import { useState } from 'react'
import { describe, expect, it, vi } from 'vitest'
import DedicatedAssignmentPanel from '@/contours/profiles/components/DedicatedAssignmentPanel'
import { renderApp, stubServer } from '@/test/app'

const assignmentId = '33333333-3333-4333-8333-333333333333'
const userId = '44444444-4444-4444-8444-444444444444'
const nodeId = '55555555-5555-4555-8555-555555555555'
const assignment = { id: assignmentId, version: 4, productId: '11111111-1111-4111-8111-111111111111', userId, denied: false, revoked: false }
const dedicated = { ...assignment, version: 7, leaseVerified: false, dedicatedSource: true }

const node = {
  id: nodeId,
  name: 'node-1',
  address: 'node.example',
  protocol: 'xray',
  countryCode: 'RU',
  status: 'online',
  lastStatusChange: null,
  lastStatusMessage: null,
  coreRestarts: null,
  coreVersion: null,
  consumptionMultiplier: 1,
  regionId: null,
  maxUsers: null,
  domain: null,
  hardening: null,
}

describe('DedicatedAssignmentPanel', () => {
  it('does not read reservation state or preview until explicit check and blocks a conflicting preview', async () => {
    const server = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/nodes': { body: { nodes: [node], total: 1, page: 1, limit: 100 } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 4, status: 'unassigned', leaseVersion: 0 } },
      [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: { body: { inventoryStatus: 'ready', confirmedIPs: 1, ordinaryBindings: 1, sharedAddresses: 0, otherLeases: 0, dedicatedLeases: 0, cascades: 0, nativeLinks: 0 } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={assignment} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    expect(server.sent.filter((request) => request.path.includes('/dedicated-node') || request.path.includes('/dedicated-nodes/'))).toHaveLength(0)
    await waitFor(() => expect(screen.getByRole('option', { name: /node-1/ })).toBeTruthy())
    await userEvent.selectOptions(screen.getByLabelText('Нода'), nodeId)
    await userEvent.click(screen.getByRole('button', { name: 'Проверить условия' }))
    await screen.findByText(/обычных входов|ordinary bindings/i)
    expect((screen.getByRole('button', { name: 'Забронировать' }) as HTMLButtonElement).disabled).toBe(true)
    expect(server.sent.filter((request) => request.path.includes('/dedicated-node') || request.path.includes('/dedicated-nodes/'))).toHaveLength(2)
  })

  it('reserves only after explicit check and confirmation with exact durations', async () => {
    const server = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/nodes': { body: { nodes: [node], total: 1, page: 1, limit: 100 } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 4, status: 'unassigned', leaseVersion: 0 } },
      [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: { body: { inventoryStatus: 'ready', confirmedIPs: 1, ordinaryBindings: 0, sharedAddresses: 0, otherLeases: 0, dedicatedLeases: 0, cascades: 0, nativeLinks: 0 } },
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 5, status: 'reserved' } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={assignment} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    await waitFor(() => expect(screen.getByRole('option', { name: /node-1/ })).toBeTruthy())
    await userEvent.selectOptions(screen.getByLabelText('Нода'), nodeId)
    await userEvent.clear(screen.getByLabelText('Срок резерва, секунд'))
    await userEvent.type(screen.getByLabelText('Срок резерва, секунд'), '3600')
    await userEvent.clear(screen.getByLabelText('Карантин после отзыва, секунд'))
    await userEvent.type(screen.getByLabelText('Карантин после отзыва, секунд'), '600')
    await userEvent.click(screen.getByRole('button', { name: 'Проверить условия' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Забронировать' }) as HTMLButtonElement).disabled).toBe(false))
    await userEvent.click(screen.getByRole('button', { name: 'Забронировать' }))
    expect(screen.getAllByText(/обычный доступ будет закрыт|ordinary access will close/i).length).toBeGreaterThan(1)
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]!.body).toEqual({ action: 'reserve', expectedVersion: 4, expectedProductVersion: 1, nodeId, ttlSeconds: 3600, quarantineSeconds: 600 })
  })

  it('revokes a reserved state with the fresh lease version and requires a new check after the write', async () => {
    const server = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 7, status: 'reserved', leaseVersion: 11 } },
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 8, status: 'withdrawing' } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={dedicated} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    await userEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Отозвать бронь' }) as HTMLButtonElement).disabled).toBe(false))
    await userEvent.click(screen.getByRole('button', { name: 'Отозвать бронь' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]!.body).toEqual({ action: 'revoke', expectedVersion: 7, expectedLeaseVersion: 11 })
    await waitFor(() => expect((screen.getByRole('button', { name: 'Отозвать бронь' }) as HTMLButtonElement).disabled).toBe(true))
    expect(server.sent.filter((request) => request.method === 'GET' && request.path.includes('/dedicated-node'))).toHaveLength(1)
  })

  it('shows an existing dedicated assignment as state-only and revokes with both fresh versions', async () => {
    const server = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 7, status: 'active', leaseVersion: 12 } },
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 8, status: 'withdrawing' } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={dedicated} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    expect(screen.queryByLabelText('Нода')).toBeNull()
    expect(screen.queryByLabelText('Срок резерва, секунд')).toBeNull()
    expect(server.sent.some((request) => request.path.includes('/dedicated-nodes/'))).toBe(false)
    await userEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    await screen.findByText(/версия аренды 12/)
    await userEvent.click(screen.getByRole('button', { name: 'Отозвать бронь' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(1))
    expect(server.writes()[0]!.body).toEqual({ action: 'revoke', expectedVersion: 7, expectedLeaseVersion: 12 })
  })

  it('discards a late GET snapshot when the selected assignment changes before it resolves', async () => {
    const other = { ...dedicated, id: '66666666-6666-4666-8666-666666666666', version: 8, userId: '77777777-7777-4777-8777-777777777777' }
    const server = stubServer({})
    let resolveResponse: (response: Response) => void = () => undefined
    const response = new Promise<Response>((resolve) => { resolveResponse = resolve })
    vi.stubGlobal('fetch', vi.fn(() => response))
    let selectAssignment: (next: typeof dedicated) => void = () => undefined
    function Harness() {
      const [current, setCurrent] = useState(dedicated)
      selectAssignment = setCurrent
      return <DedicatedAssignmentPanel assignment={current} productVersion={1} onClose={() => undefined} />
    }
    renderApp(<Harness />)
    await screen.findByText('Выделенный VPS')
    fireEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    act(() => selectAssignment(other))
    resolveResponse(new Response(JSON.stringify({ version: 7, status: 'active', leaseVersion: 12 }), { status: 200 }))
    await screen.findByText(/Выбор назначения изменился|selection changed/)
    expect(server.writes()).toHaveLength(0)
  })

  it('requires an explicit parent refresh after a 409 and never retries the PUT', async () => {
    const server = stubServer({
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 7, status: 'active', leaseVersion: 12 } },
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { status: 409, body: { error: 'DEDICATED_ASSIGNMENT_CHANGED' } },
    })
    const refresh = vi.fn().mockResolvedValueOnce(false).mockResolvedValueOnce(true)
    renderApp(<DedicatedAssignmentPanel assignment={dedicated} productVersion={1} onConflictRefresh={refresh} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    await userEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    await screen.findByText(/версия аренды 12/)
    await userEvent.click(screen.getByRole('button', { name: 'Отозвать бронь' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByText(/Обновите доступ продуктов|Refresh product access/)
    expect(server.writes()).toHaveLength(1)
    expect((screen.getByRole('button', { name: 'Проверить состояние' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: 'Отозвать бронь' }) as HTMLButtonElement).disabled).toBe(true)
    expect(refresh).not.toHaveBeenCalled()
    await userEvent.click(screen.getByRole('button', { name: 'Обновить доступ продуктов' }))
    expect(refresh).toHaveBeenCalledTimes(1)
    expect((screen.getByRole('button', { name: 'Проверить состояние' }) as HTMLButtonElement).disabled).toBe(true)
    await userEvent.click(screen.getByRole('button', { name: 'Обновить доступ продуктов' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Проверить состояние' }) as HTMLButtonElement).disabled).toBe(false))
    expect(refresh).toHaveBeenCalledTimes(2)
  })

  it('blocks reserve when the state GET version no longer matches the frozen ordinary assignment', async () => {
    const server = stubServer({
      'GET /api/nodes': { body: { nodes: [node], total: 1, page: 1, limit: 100 } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 5, status: 'unassigned', leaseVersion: 0 } },
      [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: { body: { inventoryStatus: 'ready', confirmedIPs: 1, ordinaryBindings: 0, sharedAddresses: 0, otherLeases: 0, dedicatedLeases: 0, cascades: 0, nativeLinks: 0 } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={assignment} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    await waitFor(() => expect(screen.getByRole('option', { name: /node-1/ })).toBeTruthy())
    await userEvent.selectOptions(screen.getByLabelText('Нода'), nodeId)
    await userEvent.click(screen.getByRole('button', { name: 'Проверить условия' }))
    await screen.findByText(/Обновите доступ продуктов|Refresh product access/)
    expect((screen.getByRole('button', { name: 'Забронировать' }) as HTMLButtonElement).disabled).toBe(true)
    expect(server.writes()).toHaveLength(0)
  })

  it('blocks revoke when the dedicated state version no longer matches the frozen assignment', async () => {
    const server = stubServer({
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 8, status: 'active', leaseVersion: 12 } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={dedicated} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    await userEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    await screen.findByText(/Обновите доступ продуктов|Refresh product access/)
    expect((screen.getByRole('button', { name: 'Отозвать бронь' }) as HTMLButtonElement).disabled).toBe(true)
    expect(server.writes()).toHaveLength(0)
  })

  it('keeps the parent refresh lock when only editable durations change after a 409', async () => {
    const server = stubServer({
      'GET /api/nodes': { body: { nodes: [node], total: 1, page: 1, limit: 100 } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 4, status: 'unassigned', leaseVersion: 0 } },
      [`GET /api/product-access/dedicated-nodes/${nodeId}/preview`]: { body: { inventoryStatus: 'ready', confirmedIPs: 1, ordinaryBindings: 0, sharedAddresses: 0, otherLeases: 0, dedicatedLeases: 0, cascades: 0, nativeLinks: 0 } },
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { status: 409, body: { error: 'DEDICATED_ASSIGNMENT_CHANGED' } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={assignment} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    await waitFor(() => expect(screen.getByRole('option', { name: /node-1/ })).toBeTruthy())
    await userEvent.selectOptions(screen.getByLabelText('Нода'), nodeId)
    await userEvent.click(screen.getByRole('button', { name: 'Проверить условия' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Забронировать' }) as HTMLButtonElement).disabled).toBe(false))
    await userEvent.click(screen.getByRole('button', { name: 'Забронировать' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByText(/Состояние изменилось|state changed/i)
    await userEvent.clear(screen.getByLabelText('Срок резерва, секунд'))
    await userEvent.type(screen.getByLabelText('Срок резерва, секунд'), '7200')
    expect((screen.getByRole('button', { name: 'Проверить условия' }) as HTMLButtonElement).disabled).toBe(true)
    expect((screen.getByRole('button', { name: 'Забронировать' }) as HTMLButtonElement).disabled).toBe(true)
    expect(server.writes()).toHaveLength(1)
  })

  it('shows the exact assignment, user, and product in the revoke confirmation', async () => {
    const server = stubServer({
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 7, status: 'active', leaseVersion: 12 } },
    })
    renderApp(<DedicatedAssignmentPanel assignment={dedicated} productVersion={1} onClose={() => undefined} />)
    await screen.findByText('Выделенный VPS')
    await userEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    await screen.findByText(/версия аренды 12/)
    await userEvent.click(screen.getByRole('button', { name: 'Отозвать бронь' }))
    const confirmation = screen.getByRole('dialog')
    expect(confirmation.textContent).toContain(assignmentId)
    expect(confirmation.textContent).toContain(userId)
    expect(confirmation.textContent).toContain(dedicated.productId)
    expect(server.writes()).toHaveLength(0)
  })
})
