// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { NodeCoreInstallation } from '@/contours/nodes/components/NodeCoreInstallation'
import { clearPendingInstallIntentsForTests } from '@/contours/nodes/components/nodeCoreInstallationState'
import type { Node } from '@/lib/old/nodes'
import { renderApp, stubServer } from '@/test/app'

const node = (id: string, name: string): Node => ({
  id, name, address: `${id}.test:1337`, protocol: 'xray', countryCode: 'DE', status: 'online',
  lastStatusChange: null, lastStatusMessage: null, coreRestarts: null, coreVersion: null,
  createdAt: '2027-01-01T00:00:00Z', updatedAt: '2027-01-01T00:00:00Z',
  consumptionMultiplier: 1, regionId: null, maxUsers: null, domain: null, policyId: null,
  warpEnabled: false, singboxEngine: false, intendedEngines: ['xray'], engines: ['xray'],
  cores: { observedAt: '2027-01-01T00:00:00Z', arch: 'amd64', coreInstallations: { version: 1 }, cores: [] },
} as Node)

const operation = (over: Record<string, unknown> = {}) => ({
  id: 'op-1', engine: 'xray', status: 'running', release: '1.2.3', recipe: null,
  version: null, toolsVersion: null, code: null, confirmedByAgent: true, agentReachable: false,
  createdAt: '2027-01-01T00:00:00Z', updatedAt: '2027-01-01T00:01:00Z', ...over,
})

const server = (op: object, over: Record<string, object> = {}) => stubServer({
  'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
  'GET /api/nodes/n1/core-installations': { body: { operations: [op] } },
  ...over,
})

afterEach(() => {
  clearPendingInstallIntentsForTests()
  vi.unstubAllGlobals()
})
vi.setConfig({ testTimeout: 20_000 })

describe('NodeCoreInstallation', () => {
  it('does not repeat a lost POST automatically and an explicit retry keeps the requestId', async () => {
    let posts = 0
    const first = operation()
    const s = server(first, {
      'GET /api/nodes/n1/core-installations/op-1': { body: first },
      'POST /api/nodes/n1/core-installations': () => {
        posts += 1
        if (posts === 1) throw new Error('simulated timeout')
        return { body: { operation: operation({ id: 'op-2', status: 'queued', agentReachable: null, confirmedByAgent: false }) } }
      },
    })
    renderApp(<NodeCoreInstallation node={node('n1', 'de-01')} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Повторить отправку' }))
    await userEvent.click(screen.getByRole('button', { name: 'Установить на ноду' }))
    await screen.findByText(/Ответ на запрос потерян/)
    expect(posts).toBe(1)
    const firstRequestId = (s.writes()[0]?.body as { requestId: string }).requestId
    expect(firstRequestId).toBe('op-1')

    await userEvent.click(screen.getByRole('button', { name: 'Установить на ноду' }))
    await waitFor(() => expect(posts).toBe(2))
    const secondRequestId = (s.writes()[1]?.body as { requestId: string }).requestId
    expect(secondRequestId).toBe(firstRequestId)
  })

  it('ignores a double click while the same installation POST is pending', async () => {
    let posts = 0
    const first = operation()
    const s = server(first, {
      'GET /api/nodes/n1/core-installations/op-1': { body: first },
      'POST /api/nodes/n1/core-installations': () => {
        posts += 1
        throw new Error('simulated timeout')
      },
    })
    renderApp(<NodeCoreInstallation node={node('n1', 'de-01')} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Повторить отправку' }))
    const confirm = screen.getByRole('button', { name: 'Установить на ноду' })
    fireEvent.click(confirm)
    fireEvent.click(confirm)
    await screen.findByText(/Ответ на запрос потерян/)
    expect(posts).toBe(1)
    expect((s.writes()[0]?.body as { requestId: string }).requestId).toBe(first.id)
  })

  it('keeps a lost intent after closing and checks the same id before another POST', async () => {
    let detailReads = 0
    let listReads = 0
    let posts = 0
    const first = operation()
    const resolved = operation({ status: 'succeeded', agentReachable: true, code: null })
    const otherTerminal = operation({ id: 'op-old', status: 'failed', agentReachable: true, code: 'INSTALL_FAILED' })
    const s = server(first, {
      'GET /api/nodes/n1/core-installations': () => ({ body: { operations: listReads++ === 0 ? [first] : [otherTerminal] } }),
      'GET /api/nodes/n1/core-installations/op-1': () => ({ body: detailReads++ === 0 ? first : resolved }),
      'POST /api/nodes/n1/core-installations': () => {
        posts += 1
        throw new Error('simulated timeout')
      },
    })
    renderApp(<NodeCoreInstallation node={node('n1', 'de-01')} />)
    await userEvent.click(await screen.findByRole('button', { name: 'Повторить отправку' }))
    await userEvent.click(screen.getByRole('button', { name: 'Установить на ноду' }))
    await screen.findByText(/Ответ на запрос потерян/)
    await userEvent.click(screen.getByRole('button', { name: 'Отмена' }))
    expect(screen.queryByRole('dialog')).toBeNull()

    await userEvent.click(screen.getByRole('button', { name: 'Проверить сохранённый запрос' }))
    const checks = screen.getAllByRole('button', { name: 'Проверить сохранённый запрос' })
    await userEvent.click(checks[checks.length - 1]!)
    await waitFor(() => expect(detailReads).toBe(2))
    expect(posts).toBe(1)
    expect(s.writes().every(row => (row.body as { requestId?: string }).requestId === 'op-1')).toBe(true)
  })

  it.each([
    ['interrupted', 'INSTALL_INTERRUPTED', 'Прервана', 'Установка прервана.'],
    ['failed', 'VERSION_NOT_CONFIRMED', 'Ошибка установки', 'Версия после установки не подтверждена.'],
  ] as const)('keeps terminal %s/%s out of success and offers a new request', async (status, code, label, message) => {
    const terminal = operation({ status, code, agentReachable: true, confirmedByAgent: true })
    const s = server(terminal, { 'POST /api/nodes/n1/core-installations': { body: { operation: operation({ id: 'new-op', status: 'queued', code: null }) } } })
    renderApp(<NodeCoreInstallation node={node('n1', 'de-01')} />)
    await screen.findByText(new RegExp(`Xray · ${label}`))
    await screen.findByText(message)
    await userEvent.click(screen.getByRole('button', { name: 'Повторить установку' }))
    await userEvent.click(screen.getByRole('button', { name: 'Установить на ноду' }))
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect((s.writes()[0]?.body as { requestId: string }).requestId).not.toBe(terminal.id)
  })

  it('keeps installation dialogs and POST paths independent for two nodes', async () => {
    const first = operation({ id: 'op-n1', status: 'failed', code: 'INSTALL_INTERRUPTED', agentReachable: true })
    const second = operation({ id: 'op-n2', status: 'failed', code: 'INSTALL_FAILED', agentReachable: true })
    const s = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/nodes/n1/core-installations': { body: { operations: [first] } },
      'GET /api/nodes/n2/core-installations': { body: { operations: [second] } },
      'POST /api/nodes/n1/core-installations': { body: { operation: operation({ id: 'new-n1', status: 'queued' }) } },
      'POST /api/nodes/n2/core-installations': { body: { operation: operation({ id: 'new-n2', status: 'queued' }) } },
    })
    renderApp(<><NodeCoreInstallation node={node('n1', 'de-01')} /><NodeCoreInstallation node={node('n2', 'nl-02')} /></>)
    const retry = await screen.findAllByRole('button', { name: 'Повторить установку' })
    await userEvent.click(retry[0]!)
    expect(screen.getByRole('dialog').textContent).toContain('de-01')
    await userEvent.click(screen.getByRole('button', { name: 'Установить на ноду' }))
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect(s.writes()[0]?.path).toBe('/api/nodes/n1/core-installations')
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})
