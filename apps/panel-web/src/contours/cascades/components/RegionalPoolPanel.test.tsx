// @vitest-environment jsdom
import userEvent from '@testing-library/user-event'
import { screen, waitFor } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import RegionalPoolPanel from '@/contours/cascades/components/RegionalPoolPanel'
import type { Node } from '@/lib/old/nodes'
import { renderApp, stubServer } from '@/test/app'

const cascadeId = '11111111-1111-4111-8111-111111111111'
const directionId = '22222222-2222-4222-8222-222222222222'
const regionId = '33333333-3333-4333-8333-333333333333'
const n1 = '44444444-4444-4444-8444-444444444444'
const n2 = '55555555-5555-4555-8555-555555555555'
const n3 = '66666666-6666-4666-8666-666666666666'
const baseCascade = {
  id: cascadeId, name: 'regional', enabled: true, mode: 'chain' as const, hideHopsFromSub: true, autoProfile: false,
  hops: [], positions: [], directions: [{ id: directionId, tag: 4, countryCode: 'SE', nodeIds: [n1, n2], outboundId: null, linkProtocol: null, linkParams: null, linkPort: 24001 }],
  nextDirectionTag: 5, entryPolicy: null, createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z',
}
const nodes = [
  { id: n1, name: 'se-01', address: 'se-01:1337', protocol: 'xray' as const, countryCode: 'SE', status: 'online', regionId, lastStatusChange: null, lastStatusMessage: null, coreRestarts: null, coreVersion: null, consumptionMultiplier: 1, maxUsers: null, domain: null, policyId: null, warpEnabled: false, singboxEngine: false },
  { id: n2, name: 'se-02', address: 'se-02:1337', protocol: 'xray' as const, countryCode: 'SE', status: 'offline', regionId, lastStatusChange: null, lastStatusMessage: null, coreRestarts: null, coreVersion: null, consumptionMultiplier: 1, maxUsers: null, domain: null, policyId: null, warpEnabled: false, singboxEngine: false },
  { id: n3, name: 'se-03', address: 'se-03:1337', protocol: 'xray' as const, countryCode: 'SE', status: 'online', regionId, lastStatusChange: null, lastStatusMessage: null, coreRestarts: null, coreVersion: null, consumptionMultiplier: 1, maxUsers: null, domain: null, policyId: null, warpEnabled: false, singboxEngine: false },
] as unknown as Node[]
const preview = { status: 'preview', tag: 4, before: [n1, n2], after: [n3, n1, n2], syncNodes: [n1, n2, n3], digest: 'a'.repeat(64) }

describe('RegionalPoolPanel', () => {
  it('previews names and applies only after explicit confirmation', async () => {
    const server = stubServer({
      [`POST /api/cascades/${cascadeId}/regional-pool`]: (request) => (request.body as { mode: string }).mode === 'preview' ? { body: preview } : { body: { status: 'queued' } },
    })
    renderApp(<RegionalPoolPanel cascade={baseCascade} nodes={nodes} editable />)
    await userEvent.selectOptions(screen.getByLabelText('Нода регионального пула'), n3)
    await userEvent.click(screen.getByRole('button', { name: 'Проверить изменения' }))
    await screen.findByText(/До: se-01, se-02/)
    expect(server.writes()).toHaveLength(1)
    expect((server.writes()[0]!.body as { mode: string }).mode).toBe('preview')
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить изменение' }))
    await screen.findByRole('dialog')
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await waitFor(() => expect(server.writes()).toHaveLength(2))
    expect(server.writes()[1]!.body).toMatchObject({ mode: 'apply', action: 'add', directionId, regionId, nodeId: n3, expectedDigest: 'a'.repeat(64) })
    await screen.findByText(/поставлено в очередь/)
  })

  it('allows removing an offline member but disables removal of the last member', async () => {
    renderApp(<RegionalPoolPanel cascade={baseCascade} nodes={nodes} editable />)
    await userEvent.selectOptions(screen.getByLabelText('Действие регионального пула'), 'remove')
    expect(screen.getByRole('option', { name: /se-02.*offline/ })).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Проверить изменения' }) as HTMLButtonElement).disabled).toBe(false)
    const one = { ...baseCascade, directions: [{ ...baseCascade.directions[0]!, nodeIds: [n1] }] }
    renderApp(<RegionalPoolPanel cascade={one} nodes={nodes} editable />)
    await userEvent.selectOptions(screen.getAllByLabelText('Действие регионального пула').at(-1)!, 'remove')
    expect(screen.getAllByText('Последнюю ноду снять нельзя.').length).toBeGreaterThan(0)
    expect((screen.getAllByRole('button', { name: 'Проверить изменения' }).at(-1) as HTMLButtonElement).disabled).toBe(true)
  })

  it('does not offer entry/transit or foreign-country nodes and blocks mixed regions', async () => {
    const transitCascade = { ...baseCascade, positions: [{ position: 1, nodeIds: [n3], entryProtocol: null, linkProtocol: null, linkParams: null }] }
    renderApp(<RegionalPoolPanel cascade={transitCascade} nodes={nodes} editable />)
    expect(screen.queryByRole('option', { name: /se-03/ })).toBeNull()
    expect((screen.getByRole('button', { name: 'Проверить изменения' }) as HTMLButtonElement).disabled).toBe(true)
    const foreign = nodes.map((node) => node.id === n3 ? { ...node, countryCode: 'FI' } : node)
    renderApp(<RegionalPoolPanel cascade={baseCascade} nodes={foreign} editable />)
    expect(screen.queryByRole('option', { name: /se-03/ })).toBeNull()
    const mixed = nodes.map((node) => node.id === n2 ? { ...node, regionId: '77777777-7777-4777-8777-777777777777' } : node)
    renderApp(<RegionalPoolPanel cascade={baseCascade} nodes={mixed} editable />)
    expect(screen.getByText(/Нужен существующий физический пул/)).toBeTruthy()
    expect((screen.getAllByRole('button', { name: 'Проверить изменения' }).at(-1) as HTMLButtonElement).disabled).toBe(true)
  })

  it('locks after 409 and unlocks only after a successful explicit refresh', async () => {
    let refreshes = 0
    const server = stubServer({
      [`POST /api/cascades/${cascadeId}/regional-pool`]: (request) => (request.body as { mode: string }).mode === 'preview' ? { body: preview } : { status: 409, body: { error: 'REGIONAL_DIRECTION_CONFLICT' } },
      'GET /api/cascades': () => { refreshes++; return { body: { cascades: [], fields: [] } } },
      'GET /api/nodes': { body: { nodes: [] } },
    })
    renderApp(<RegionalPoolPanel cascade={baseCascade} nodes={nodes} editable />)
    await userEvent.selectOptions(screen.getByLabelText('Нода регионального пула'), n3)
    await userEvent.click(screen.getByRole('button', { name: 'Проверить изменения' }))
    await screen.findByText(/До: se-01/)
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить изменение' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByText(/Региональный пул изменился/)
    expect((screen.getByRole('button', { name: 'Проверить изменения' }) as HTMLButtonElement).disabled).toBe(true)
    await userEvent.click(screen.getByRole('button', { name: 'Обновить данные каскадов' }))
    await waitFor(() => expect(refreshes).toBe(1))
    expect((screen.getByRole('button', { name: 'Проверить изменения' }) as HTMLButtonElement).disabled).toBe(false)
    expect(server.writes()).toHaveLength(2)
  })
})
