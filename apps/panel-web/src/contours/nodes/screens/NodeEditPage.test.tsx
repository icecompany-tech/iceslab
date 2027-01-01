// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import { QueryClient } from '@tanstack/react-query'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import NodeEditPage from '@/contours/nodes/screens/NodeEditPage'
import { coreVersionChoices } from '@/lib/old/coreVersions'
import { renderApp, stubServer } from '@/test/app'

const node = (over: object = {}) => ({
  id: 'n1',
  name: 'de-01',
  address: '91.1.1.1:1337',
  protocol: 'xray',
  countryCode: 'DE',
  status: 'online',
  lastStatusChange: null,
  lastStatusMessage: null,
  certNotAfter: '2027-01-01T00:00:00Z',
  agentCanRotate: true,
  consumptionMultiplier: 1,
  regionId: null,
  domain: null,
  maxUsers: null,
  policyId: null,
  warpEnabled: false,
  engines: ['xray'],
  intendedEngines: ['xray'],
  cascadeNeedsEngines: [],
  lastInboundSyncError: null,
  cores: { observedAt: '2026-11-06T00:00:00Z', cores: [{ name: 'xray', engine: 'xray', version: '26.3.27', installed: true, neededBy: 1 }] },
  ...over,
})

const server = (n: object, over: Record<string, object> = {}) =>
  stubServer({
    'GET /api/nodes/n1': { body: n },
    'GET /api/nodes': { body: { nodes: [n], total: 1 } },
    'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
    'GET /api/nodes/n1/sync-status': { body: { lastInboundSyncAt: null, configChangedAt: '2026-11-06T00:00:00Z', applied: true, online: true } },
    'GET /api/dashboard/overview': { status: 500, body: {} },
    'GET /api/regions': { body: { regions: [] } },
    'GET /api/cascades': { body: { cascades: [] } },
    'GET /api/hosts': { body: { hosts: [] } },
    'GET /api/node-policies': { body: { policies: [] } },
    'GET /api/squads': { body: { squads: [] } },
    'GET /api/nodes/n1/address-inventory': { body: { nodeId: 'n1', status: 'ready', addresses: [] } },
    ...over,
  })

const page = (client?: QueryClient, route = '/nodes/n1') =>
  renderApp(
    <Routes>
      <Route path="/nodes/:id" element={<NodeEditPage />} />
      <Route path="/nodes" element={<div>list</div>} />
    </Routes>,
    { route, client },
  )

afterEach(() => {
  vi.useRealTimers()
  vi.unstubAllGlobals()
})
vi.setConfig({ testTimeout: 20_000 })

describe('NodeEditPage', () => {
  it('T09c previews dedicated-node counts only after an explicit admin click', async () => {
    const previewNodeId = '11111111-1111-4111-8111-111111111111'
    const s = server(node({ id: previewNodeId }), {
      [`GET /api/nodes/${previewNodeId}/address-inventory`]: { body: { nodeId: previewNodeId, status: 'stale', addresses: [] } },
      [`GET /api/product-access/dedicated-nodes/${previewNodeId}/preview`]: { body: { inventoryStatus: 'stale', confirmedIPs: 0, sharedAddresses: 2, otherLeases: 1, dedicatedLeases: 1, cascades: 3, nativeLinks: 4, ordinaryBindings: 5 } },
    })
    page(undefined, `/nodes/${previewNodeId}`)
    await screen.findByText('Адреса и NAT')
    await screen.findByRole('button', { name: 'Предпросмотр выделения' })
    expect(screen.getByRole('heading', { name: 'Снимок выделения' })).toBeTruthy()
    expect(s.sent.some((request) => request.path === `/api/product-access/dedicated-nodes/${previewNodeId}/preview`)).toBe(false)
    await userEvent.click(await screen.findByRole('button', { name: 'Предпросмотр выделения' }))
    await screen.findByText('Снимок выделения')
    await waitFor(() => expect(screen.getByLabelText('Общие адреса: 2')).toBeTruthy())
    expect(screen.getByText('Выделенные аренды')).toBeTruthy()
    expect(screen.getByText('Обычные входы')).toBeTruthy()
    expect(screen.getByLabelText('Обычные входы: 5')).toBeTruthy()
    expect(screen.getByText('Каскады')).toBeTruthy()
    expect(screen.getByText('Связи Native GRE')).toBeTruthy()
    expect(screen.getByText(/совпадающие подтверждённые IP/i)).toBeTruthy()
    expect(s.sent.filter((request) => request.path === `/api/product-access/dedicated-nodes/${previewNodeId}/preview`)).toHaveLength(1)
  })

  it('limits a successful Hysteria check to TCP and filters out other nodes', async () => {
    const result = { bindingId: 'b1', hostId: null, kind: 'endpoint', hostRemark: 'Direct', port: 443, probe: 'tcp', protocol: 'hysteria', ok: true, latencyMs: 6 }
    server(node(), {
      'GET /api/bindings': { body: { bindings: [{ id: 'b1', nodeId: 'n1', profileId: 'p1' }] } },
      'POST /api/profiles/p1/test-connect': { body: { results: [
        { ...result, nodeName: 'de-01', endpoint: 'local.test' },
        { ...result, nodeName: 'de-02', endpoint: 'other.test' },
      ] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Обслуживание' }))
    const section = await screen.findByText('Подключение снаружи')
    const check = within(section.parentElement!).getByRole('button', { name: 'Проверить' })
    await waitFor(() => expect(check.hasAttribute('disabled')).toBe(false))
    await userEvent.click(check)
    const row = await screen.findByText(/local\.test:443/)
    expect(row.textContent).toContain('проверен только TCP-порт')
    expect(screen.queryByText(/other\.test/)).toBeNull()
  })

  it('labels endpoint refusals and probe failures separately', async () => {
    const row = { bindingId: 'b1', hostId: null, kind: 'endpoint', hostRemark: 'Direct', port: 443, probe: 'tcp', protocol: 'xray', nodeName: 'de-01', endpoint: 'public.test', ok: false }
    server(node(), {
      'GET /api/bindings': { body: { bindings: [{ id: 'b1', nodeId: 'n1', profileId: 'p1' }] } },
      'POST /api/profiles/p1/test-connect': { body: { results: [
        { ...row, error: 'endpoint not approved' },
        { ...row, bindingId: 'b2', error: 'probe failed: timeout' },
      ] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Обслуживание' }))
    const section = await screen.findByText('Подключение снаружи')
    const check = within(section.parentElement!).getByRole('button', { name: 'Проверить' })
    await waitFor(() => expect(check.hasAttribute('disabled')).toBe(false))
    await userEvent.click(check)
    await screen.findByText(/конечная точка не разрешена/)
    await screen.findByText(/проверка из панели не удалась/)
  })

  it('shows an empty external check without implying success', async () => {
    server(node(), {
      'GET /api/bindings': { body: { bindings: [{ id: 'b1', nodeId: 'n1', profileId: 'p1' }] } },
      'POST /api/profiles/p1/test-connect': { body: { results: [] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Обслуживание' }))
    const section = await screen.findByText('Подключение снаружи')
    const check = within(section.parentElement!).getByRole('button', { name: 'Проверить' })
    await waitFor(() => expect(check.hasAttribute('disabled')).toBe(false))
    await userEvent.click(check)
    await screen.findByText('Сервер не вернул строк по этой ноде.')
  })

  it('загрузка', () => {
    server(node())
    page()
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('keeps a stored region visible while the region source is unavailable', async () => {
    const stored = node({ regionId: 'region-old' })
    server(stored, { 'GET /api/regions': { status: 500, body: {} } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Домен и распределение/ }))
    await screen.findByText(/Список регионов не загрузился/)
    expect((screen.getByRole('combobox', { name: 'Регион' }) as HTMLSelectElement).value).toBe('region-old')
  })

  it('сбой: says it did not load', async () => {
    server(node(), { 'GET /api/nodes/n1': { status: 500, body: {} }, 'GET /api/nodes': { status: 500, body: {} } })
    page()
    await screen.findByText('Список нод не загрузился', {}, { timeout: 8000 })
  })

  it('пусто: a deleted node says so and goes to the list', async () => {
    server(node(), { 'GET /api/nodes/n1': { status: 404, body: {} }, 'GET /api/nodes': { body: { nodes: [], total: 0 } } })
    page()
    await screen.findByText('Уже удалена')
  })

  it('не проверено: an unreported node shows intent, not fact', async () => {
    server(node({ status: 'unknown', cores: null, engines: undefined }))
    page()
    await screen.findByText('Не проверено')
    await userEvent.click(screen.getByRole('button', { name: /Ядра/ }))
    expect(screen.getByText(/xray, не подтверждено/)).toBeTruthy()
  })

  it('renders IP-01 inventory states as diagnostics, not sale permission', async () => {
    server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: {
        nodeId: 'n1', status: 'ready', observedAt: '2026-12-26T10:00:00Z', addresses: [
          { id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '203.0.113.7', expectedIp: '203.0.113.7', state: 'confirmed', reason: '' },
          { id: 'a2', interface: 'eth0', localIp: '10.0.0.3', prefixLength: 24, up: false, kind: 'tunnel', publicIp: '', expectedIp: '203.0.113.8', state: 'conflict', reason: 'expected_ip_mismatch' },
        ],
      } },
    })
    page()
    const section = await screen.findByRole('heading', { name: 'Адреса и NAT' })
    expect(section).toBeTruthy()
    await screen.findByText('подтверждён')
    await screen.findByText('расхождение')
    await screen.findByText(/внешний адрес не совпал с ожидаемым/)
    const addressRows = screen.getAllByRole('row')
    expect(addressRows[1]?.textContent).toContain('хост')
    expect(addressRows[1]?.textContent).toContain('ID: a1')
    expect(addressRows[2]?.textContent).toContain('туннель')
    expect(addressRows[2]?.textContent).toContain('ID: a2')
    expect(screen.getByText(/Только диагностика/)).toBeTruthy()
    expect(screen.getAllByText(/неизвестно/).length).toBeGreaterThan(0)
  })

  it('shows unsupported inventory without implying readiness', async () => {
    server(node(), { 'GET /api/nodes/n1/address-inventory': { body: { nodeId: 'n1', status: 'unsupported', addresses: [] } } })
    page()
    await screen.findByText('агент не поддерживает')
    await screen.findByText('Снимок не содержит адресов.')
  })

  it('does not offer expectation editing when the snapshot has no version headers', async () => {
    server(node(), { 'GET /api/nodes/n1/address-inventory': { body: { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'unverified', reason: '' }] } } })
    page()
    await screen.findByRole('heading', { name: 'Адреса и NAT' })
    expect(screen.queryByRole('textbox', { name: 'Ожидаемый внешний IP' })).toBeNull()
  })

  it('does not retain address rows or expose editing after a forbidden/offline inventory read', async () => {
    server(node(), { 'GET /api/nodes/n1/address-inventory': { status: 403, body: { error: 'FORBIDDEN' } } })
    page()
    await screen.findByRole('heading', { name: 'Адреса и NAT' })
    expect(screen.queryByText('10.0.0.2')).toBeNull()
    expect(screen.queryByRole('textbox', { name: 'Ожидаемый внешний IP' })).toBeNull()
  })

  it('keeps expectation editing read-only without version headers and sends a frozen version when enabled', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': '00000000-0000-0000-0000-000000000001', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const snapshot = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '203.0.113.7', expectedIp: '', state: 'unverified', reason: 'incomplete_observations' }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: snapshot, headers },
      'PUT /api/nodes/n1/address-inventory/a1/expectation': { body: snapshot, headers },
    })
    page()
    const input = (await screen.findAllByRole('textbox', { name: 'Ожидаемый внешний IP' }))[0]!
    fireEvent.change(input, { target: { value: '198.51.100.9' } })
    const row = input.closest('[role="row"]') as HTMLElement | null
    expect(row).toBeTruthy()
    await userEvent.click(within(row!).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes()).toContainEqual({ method: 'PUT', path: '/api/nodes/n1/address-inventory/a1/expectation', body: {
      generation: headers['X-Iceslab-Inventory-Generation'], revision: '7', expectationVersion: '2', expectedIp: '198.51.100.9',
    } }))
  })

  it('offers an explicit clear action and never edits for a non-admin session', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': '00000000-0000-0000-0000-000000000001', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const route = { body: { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '203.0.113.7', expectedIp: '203.0.113.7', state: 'confirmed', reason: '' }] }, headers }
    server(node(), { 'GET /api/auth/me': { body: { id: 'operator', username: 'operator', role: 'viewer' } }, 'GET /api/nodes/n1/address-inventory': route })
    const readonly = page()
    await screen.findByRole('heading', { name: 'Адреса и NAT' })
    expect(screen.queryByRole('textbox', { name: 'Ожидаемый внешний IP' })).toBeNull()
    readonly.unmount()

    const s = server(node(), { 'GET /api/nodes/n1/address-inventory': route, 'PUT /api/nodes/n1/address-inventory/a1/expectation': { body: route.body, headers } })
    page()
    const input = (await screen.findAllByRole('textbox', { name: 'Ожидаемый внешний IP' }))[0]!
    fireEvent.change(input, { target: { value: '' } })
    expect(within(input.closest('[role="row"]') as HTMLElement).getByRole('button', { name: 'Сохранить' })).toHaveProperty('disabled', true)
    fireEvent.change(input, { target: { value: '203.0.113.7' } })
    await userEvent.click(screen.getByRole('button', { name: 'Очистить' }))
    expect(input).toHaveProperty('value', '')
    await userEvent.click(within(input.closest('[role="row"]') as HTMLElement).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes()).toContainEqual({ method: 'PUT', path: '/api/nodes/n1/address-inventory/a1/expectation', body: expect.objectContaining({ expectedIp: '' }) }))
  })

  it('keeps the draft and refuses a second old-version write after 409 until explicit refresh', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': '00000000-0000-0000-0000-000000000001', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const nextHeaders = { ...headers, 'X-Iceslab-Inventory-Revision': '8', 'X-Iceslab-Expectation-Version': '3' }
    const first = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '203.0.113.7', expectedIp: '203.0.113.7', state: 'confirmed', reason: '' }] }
    const refreshed = { ...first, addresses: [{ ...first.addresses[0], expectedIp: '198.51.100.10' }] }
    let reads = 0
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': () => ({ body: reads++ === 0 ? first : refreshed, headers: reads === 1 ? headers : nextHeaders }),
      'PUT /api/nodes/n1/address-inventory/a1/expectation': { status: 409, body: { error: 'ADDRESS_INVENTORY_CHANGED', message: 'Refresh the address inventory before retrying' } },
    })
    page()
    const input = await screen.findByRole('textbox', { name: 'Ожидаемый внешний IP' })
    fireEvent.change(input, { target: { value: '198.51.100.9' } })
    await userEvent.click(within(input.closest('[role="row"]') as HTMLElement).getByRole('button', { name: 'Сохранить' }))
    await screen.findByText(/Снимок изменился/)
    expect(input).toHaveProperty('value', '198.51.100.9')
    expect(s.writes()).toHaveLength(1)
    expect(within(input.closest('[role="row"]') as HTMLElement).getByRole('button', { name: 'Сохранить' })).toHaveProperty('disabled', true)
    await userEvent.click(within(input.closest('[role="row"]') as HTMLElement).getByRole('button', { name: 'Сохранить' }))
    expect(s.writes()).toHaveLength(1)
    await userEvent.click(screen.getByRole('button', { name: 'Обновить снимок' }))
    await waitFor(() => expect(input).toHaveProperty('value', '198.51.100.10'))
    expect(s.writes()).toHaveLength(1)
  })

  it('offers cancel when a drafted address disappears during a background refetch', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const headers = { 'X-Iceslab-Inventory-Generation': '00000000-0000-0000-0000-000000000001', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const first = { nodeId: 'n1', status: 'ready', addresses: [
      { id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'unverified', reason: '' },
      { id: 'a2', interface: 'eth1', localIp: '10.0.0.3', prefixLength: 24, up: true, kind: 'internal', publicIp: '', expectedIp: '', state: 'unverified', reason: '' },
    ] }
    const second = { ...first, addresses: [first.addresses[1]] }
    let reads = 0
    server(node(), { 'GET /api/nodes/n1/address-inventory': () => ({ body: reads++ === 0 ? first : second, headers }) })
    page(client)
    const input = (await screen.findAllByRole('textbox', { name: 'Ожидаемый внешний IP' }))[0]!
    fireEvent.change(input, { target: { value: '198.51.100.9' } })
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-inventory', 'n1'] }) })
    await screen.findByText(/Текущий снимок больше не позволяет/)
    await userEvent.click(screen.getByRole('button', { name: 'Отменить' }))
    expect(screen.queryByText(/Текущий снимок больше не позволяет/)).toBeNull()
    expect(screen.getAllByRole('textbox', { name: 'Ожидаемый внешний IP' })).toHaveLength(1)
  })

  it('offers cancel when a drafted address becomes excluded during a background refetch', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const headers = { 'X-Iceslab-Inventory-Generation': '00000000-0000-0000-0000-000000000001', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const first = { nodeId: 'n1', status: 'ready', addresses: [
      { id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'unverified', reason: '' },
      { id: 'a2', interface: 'eth1', localIp: '10.0.0.3', prefixLength: 24, up: true, kind: 'internal', publicIp: '', expectedIp: '', state: 'unverified', reason: '' },
    ] }
    const second = { ...first, addresses: [{ ...first.addresses[0], state: 'excluded' as const }, first.addresses[1]] }
    let reads = 0
    server(node(), { 'GET /api/nodes/n1/address-inventory': () => ({ body: reads++ === 0 ? first : second, headers }) })
    page(client)
    const input = (await screen.findAllByRole('textbox', { name: 'Ожидаемый внешний IP' }))[0]!
    fireEvent.change(input, { target: { value: '198.51.100.9' } })
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-inventory', 'n1'] }) })
    await screen.findByText(/Текущий снимок больше не позволяет/)
    await userEvent.click(screen.getByRole('button', { name: 'Отменить' }))
    expect(screen.queryByText(/Текущий снимок больше не позволяет/)).toBeNull()
    expect(screen.getAllByRole('textbox', { name: 'Ожидаемый внешний IP' })).toHaveLength(1)
  })

  it('keeps cancellation available across ready to stale to ready without a PUT', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const headers = { 'X-Iceslab-Inventory-Generation': '00000000-0000-0000-0000-000000000001', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const ready = { nodeId: 'n1', status: 'ready', addresses: [
      { id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'unverified', reason: '' },
      { id: 'a2', interface: 'eth1', localIp: '10.0.0.3', prefixLength: 24, up: true, kind: 'internal', publicIp: '', expectedIp: '', state: 'unverified', reason: '' },
    ] }
    const stale = { ...ready, status: 'stale' as const }
    let reads = 0
    const s = server(node(), { 'GET /api/nodes/n1/address-inventory': () => {
      const answer = reads++ === 0 ? { body: ready, headers } : reads === 2 ? { body: stale, headers: {} } : { body: ready, headers }
      return answer
    } })
    page(client)
    const input = (await screen.findAllByRole('textbox', { name: 'Ожидаемый внешний IP' }))[0]!
    fireEvent.change(input, { target: { value: '198.51.100.9' } })
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-inventory', 'n1'] }) })
    await screen.findByText(/Текущий снимок больше не позволяет/)
    await userEvent.click(screen.getByRole('button', { name: 'Отменить' }))
    expect(screen.queryByText(/Текущий снимок больше не позволяет/)).toBeNull()
    expect(s.writes()).toHaveLength(0)
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-inventory', 'n1'] }) })
    const inputs = await screen.findAllByRole('textbox', { name: 'Ожидаемый внешний IP' })
    expect(inputs).toHaveLength(2)
    fireEvent.change(inputs[1]!, { target: { value: '198.51.100.10' } })
    expect(s.writes()).toHaveLength(0)
  })

  it('keeps cancel visible after a forbidden refetch without revealing the old address', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const headers = { 'X-Iceslab-Inventory-Generation': '00000000-0000-0000-0000-000000000001', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const snapshot = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'unverified', reason: '' }] }
    let reads = 0
    const s = server(node(), { 'GET /api/nodes/n1/address-inventory': () => reads++ === 0 ? { body: snapshot, headers } : { status: 403, body: { error: 'FORBIDDEN' } } })
    page(client)
    const input = await screen.findByRole('textbox', { name: 'Ожидаемый внешний IP' })
    fireEvent.change(input, { target: { value: '198.51.100.9' } })
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-inventory', 'n1'] }) })
    await screen.findByRole('button', { name: 'Отменить' })
    expect(screen.queryByText('10.0.0.2')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Отменить' }))
    expect(screen.queryByRole('textbox', { name: 'Ожидаемый внешний IP' })).toBeNull()
    expect(s.writes()).toHaveLength(0)
  })

  it('an untouched form sends nothing, a change sends only itself', async () => {
    const s = server(node(), { 'PUT /api/nodes/n1': { body: node({ name: 'de-02' }) } })
    page()
    const save = (await screen.findByRole('button', { name: 'Сохранить' })) as HTMLButtonElement
    expect(save.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'de-02' } })
    await waitFor(() => expect(save.disabled).toBe(false))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/nodes/n1', body: { name: 'de-02' } }]))
  })

  it('explains a policy mismatch refusal and reopens the policy step', async () => {
    const s = server(node(), {
      'GET /api/node-policies': { body: { policies: [{ id: 'p1', name: 'Only Xray', description: null, rules: [], createdAt: '', updatedAt: '' }] } },
      'PUT /api/nodes/n1': { status: 409, body: { error: 'POLICY_DOES_NOT_FIT_NODE', message: 'Only Xray does not fit de-01' } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Политика ноды/ }))
    await userEvent.selectOptions(screen.getByRole('combobox', { name: 'Политика ноды' }), 'p1')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await screen.findByText('Only Xray does not fit de-01')
    expect(s.writes()[0]?.body).toEqual({ policyId: 'p1' })
  })

  it('keeps certificate renewal as a direct action', async () => {
    const s = server(node(), { 'POST /api/nodes/n1/cert/rotate': { body: { fingerprint: 'f', notAfter: '2028-01-01T00:00:00Z' } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Обслуживание' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Обновить' }))
    await waitFor(() => expect(s.writes()).toContainEqual({ method: 'POST', path: '/api/nodes/n1/cert/rotate', body: undefined }))
  })

  it('core versions: a pin sends only that component, a refusal stands in the cores step in the server words', async () => {
    const pin = coreVersionChoices('xray').find((c) => c.kind === 'pin' && c.blocked === null) ?? coreVersionChoices('xray').find((c) => c.kind === 'pinCurrent')
    const s = server(node({ coreVersions: {} }), { 'GET /api/core-releases/xray/choices': { status: 404 },
      'PUT /api/nodes/n1': { status: 400, body: { error: 'CORE_VERSION_NOT_LISTED', problems: ['xray 0.0.1 is not in the manifest'] } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Ядра/ }))
    const picker = await screen.findByRole('radio', { name: new RegExp('Закрепить ' + pin?.value) })
    await userEvent.click(picker)
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes()[0]?.body).toEqual({ coreVersions: { xray: pin?.value } }))
    await screen.findByText('xray 0.0.1 is not in the manifest')
    expect(screen.getByText(/Сервер не принял версии ядер/)).toBeTruthy()
  })

  it('core versions: a server without the field shows no picker', async () => {
    server(node())
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Ядра/ }))
    await screen.findByText(/ядра ставятся и снимаются командами/)
    expect(screen.queryByText('Версии ядер')).toBeNull()
  })

  it('keeps an existing hidden Xray pin without offering it as a new choice', async () => {
    server(node({ coreVersions: { xray: '26.2.6' } }), { 'GET /api/core-releases/xray/choices': {
      body: { recommended: '26.3.27', releases: [{ label: '26.3.27', version: '26.3.27', arches: ['amd64'] }] },
    } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Ядра/ }))
    const hidden = await screen.findByRole('radio', { name: /26\.2\.6.*Текущий выбор/ }) as HTMLInputElement
    expect(hidden.checked).toBe(true)
    expect(hidden.disabled).toBe(true)
    expect((screen.getByRole('radio', { name: /Рекомендуемая.*26\.3\.27/ }) as HTMLInputElement).checked).toBe(false)
  })

  it('directs catalogue-only Xray pins to the node installation data', async () => {
    const s = server(node({ coreVersions: { xray: '10000000-1000-4000-8000-000000000001@26.3.27-lab.1' } }), {
      'GET /api/core-releases/xray/choices': { body: { recommended: '26.3.27', releases: [] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Ядра/ }))
    await userEvent.click(await screen.findByRole('button', { name: /Как обновить/ }))
    await screen.findByText(/выпустите новые данные установки этой ноды/)
    expect(s.writes()).toEqual([])
  })

  it('F-20: a change of host warns before the save and promises no reissue of the node certificate', async () => {
    server(node())
    page()
    fireEvent.change(await screen.findByLabelText('Адрес сервера'), { target: { value: '92.2.2.2' } })
    await screen.findByText('Смена адреса')
    expect(screen.getByText(/сервер его сам не перевыпускает/)).toBeTruthy()
  })

  it('F-V6: a lost link is not called a core refusal, a real refusal shows the core words', async () => {
    server(node({ status: 'unreachable', lastStatusMessage: 'fetch failed', lastInboundSyncError: { at: '2026-11-06T00:00:00Z', message: 'fetch failed' } }))
    const first = page()
    await screen.findByText(/это обрыв связи, а не отказ ядра/)
    expect(screen.queryByText('Отказ ядра')).toBeNull()
    first.unmount()
    server(node({ lastInboundSyncError: { at: '2026-11-06T00:00:00Z', message: 'core said no' } }))
    page()
    await screen.findByText('Отказ ядра')
    expect(screen.getByText('core said no')).toBeTruthy()
  })

  it('F-K6: deleting asks with the clean-up command before it sends', async () => {
    const s = server(node())
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Удалить ноду' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toMatch(/--uninstall/)
    expect(s.writes()).toEqual([])
  })

  it('U2: node deletion names affected squads from the server refusal', async () => {
    const s = server(node(), {
      'DELETE /api/nodes/n1': { status: 409, body: { error: 'HOST_SELECTION_REQUIRED', message: 'Update the affected squads first.', squadIds: ['s1', 's2'] } },
      'GET /api/squads': { body: { squads: [{ id: 's1', name: 'premium', hostIds: [], profileIds: ['p'], memberCount: 1, description: null, hwidDeviceLimit: null }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Удалить ноду' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Удалить ноду' }))
    await screen.findByText(/premium.*s2/)
    expect(s.writes()).toHaveLength(1)
  })

  it('a node in a cascade cannot be deleted and names it', async () => {
    server(node({ cascadeNeedsEngines: [{ engine: 'xray', cascades: [{ id: 'c', name: 'a4-test', enabled: true }] }] }))
    page()
    await screen.findByText(/стоит в каскаде \(a4-test\)/)
    expect(screen.queryByRole('button', { name: 'Удалить ноду' })).toBeNull()
  })

  it('a node holding the last host of a squad cannot be deleted and names the squad', async () => {
    server(node(), {
      'GET /api/hosts': { body: { hosts: [{ id: 'h1', bindingId: 'b', remark: 'Direct', hiddenByCascade: null }] } },
      'GET /api/squads': { body: { squads: [{ id: 's', name: 'premium', description: null, hostIds: ['h1'], profileIds: ['p'], memberCount: 1, hwidDeviceLimit: null }] } },
    })
    page()
    await screen.findByText(/последние хосты сквада \(premium\)/)
    expect(screen.queryByRole('button', { name: 'Удалить ноду' })).toBeNull()
  })

  it('F-32: squads still loading close the delete with the reason', async () => {
    server(node(), { 'GET /api/squads': { hold: true } })
    page()
    await screen.findByText(/Не могу проверить сквады/)
    expect(screen.queryByRole('button', { name: 'Удалить ноду' })).toBeNull()
  })

  it('F-32: hosts or squads that failed close the delete, not "nobody loses"', async () => {
    const s = server(node(), { 'GET /api/hosts': { status: 500, body: {} } })
    page()
    await screen.findByText(/Не могу проверить сквады/, {}, { timeout: 8000 })
    expect(screen.queryByRole('button', { name: 'Удалить ноду' })).toBeNull()
    expect(s.writes()).toEqual([])
  })

  it('F-16, Bk-159: a legacy reissue promises no revoked token and offers no new payload', async () => {
    const s = server(node(), { 'POST /api/nodes/n1/bootstrap': { body: { token: 't', expiresAt: '2026-11-06T13:00:00Z', command: 'bash install --payload-file x', payloadOnly: true } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Обслуживание' }))
    await userEvent.click(screen.getByRole('button', { name: 'Новая команда' }))
    const ask = await screen.findByRole('dialog')
    expect(ask.textContent).toMatch(/не подтверждает, что прежние токены отозваны/)
    await userEvent.click(within(ask).getByRole('button', { name: 'Новая команда' }))
    await screen.findByText(/сохранённый при создании файл, если адрес ноды прежний/)
    expect(screen.queryByRole('button', { name: /Скачать/ })).toBeNull()
    expect(s.writes()).toHaveLength(1)
  })

  it('opens IP checks lazily for a confirmed address, copies history and saves a new observe version', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '203.0.113.7', expectedIp: '203.0.113.7', state: 'confirmed', reason: '' }] }
    const history = { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 2, timeoutMs: 3000, ttlSeconds: 600, lastRun: { status: 'pass', observedAt: '2026-11-06T10:00:00Z', expiresAt: '2026-11-07T10:00:00Z', durationMs: 37 } }, { version: 1, timeoutMs: 2000, ttlSeconds: 300 }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: history },
      'PUT /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: { ...history, versions: [{ version: 3, timeoutMs: 3000, ttlSeconds: 600 }, ...history.versions] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await screen.findByText('v2 · 3000 ms · 600 s')
    await screen.findByText(/последнее наблюдение: успешно, 2026-11-06T10:00:00Z/)
    await userEvent.click(screen.getByRole('button', { name: 'Скопировать предыдущие параметры' }))
    expect((screen.getByLabelText('Тайм-аут, мс') as HTMLInputElement).value).toBe('3000')
    expect((screen.getByLabelText('Срок хранения, сек') as HTMLInputElement).value).toBe('600')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить версию' }))
    await waitFor(() => expect(s.writes()).toContainEqual({ method: 'PUT', path: '/api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1', body: { expectedVersion: 2, generation: 'g1', revision: '7', expectationVersion: '2', timeoutMs: 3000, ttlSeconds: 600 } }))
    await screen.findByText('v3 · 3000 ms · 600 s')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить версию' }))
    await waitFor(() => expect(s.writes().filter((request) => request.path === '/api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1')).toHaveLength(2))
    expect(s.writes()[1]?.body).toEqual({ expectedVersion: 3, generation: 'g1', revision: '7', expectationVersion: '2', timeoutMs: 3000, ttlSeconds: 600 })
  })

  it('blocks a stale IP check version until the operator refreshes the snapshot', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 1, timeoutMs: 3000, ttlSeconds: 600 }] } },
      'PUT /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { status: 409, body: { error: 'IP_CHECK_CHANGED' } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await screen.findByText('v1 · 3000 ms · 600 s')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить версию' }))
    await screen.findByText(/Версия или адрес изменились/)
    expect((screen.getByRole('button', { name: 'Сохранить версию' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toHaveLength(1)
  })

  it('freezes inventory and history versions when a check is opened and blocks a background change', async () => {
    const headers1 = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const headers2 = { 'X-Iceslab-Inventory-Generation': 'g2', 'X-Iceslab-Inventory-Revision': '8', 'X-Iceslab-Expectation-Version': '3' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const history = { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 4, timeoutMs: 3000, ttlSeconds: 600 }] }
    let reads = 0
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': () => { reads += 1; return { body: inventory, headers: reads === 1 ? headers1 : headers2 } },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: history },
      'PUT /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: history },
    })
    page(client)
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await screen.findByText('v4 · 3000 ms · 600 s')
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-inventory', 'n1'] }) })
    await waitFor(() => expect(screen.getByRole('button', { name: 'Сохранить версию' })).toHaveProperty('disabled', true))
    expect(s.writes()).toEqual([])
  })

  it('does not save version zero when the history GET fails', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { status: 500, body: {} },
      'PUT /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 1, timeoutMs: 3000, ttlSeconds: 600 }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Сохранить версию' }) as HTMLButtonElement).disabled).toBe(true))
    expect(s.writes()).toEqual([])
  })

  it('keeps IP-check editing and copy blocked until history GET completes', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { hold: true },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    expect((screen.getByLabelText('Тайм-аут, мс') as HTMLInputElement).disabled).toBe(true)
    expect(screen.queryByRole('button', { name: 'Скопировать предыдущие параметры' })).toBeNull()
    expect((screen.getByRole('button', { name: 'Сохранить версию' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it('does not copy cached history after a failed refetch or transfer it after a new head arrives', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const first = { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 2, timeoutMs: 3000, ttlSeconds: 600 }] }
    const next = { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 3, timeoutMs: 4000, ttlSeconds: 600 }] }
    let reads = 0
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': () => reads++ === 0 ? { body: first } : reads === 2 ? { status: 500, body: {} } : { body: next },
    })
    page(client)
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await screen.findByText('v2 · 3000 ms · 600 s')
    await userEvent.click(screen.getByRole('button', { name: 'Скопировать предыдущие параметры' }))
    await userEvent.clear(screen.getByLabelText('Тайм-аут, мс'))
    await userEvent.type(screen.getByLabelText('Тайм-аут, мс'), '7000')
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-checks', 'n1', 'a1', 'e4.nat_ip.v1'] }) })
    await waitFor(() => expect((screen.getByRole('button', { name: 'Скопировать предыдущие параметры' }) as HTMLButtonElement).disabled).toBe(true))
    expect((screen.getByLabelText('Тайм-аут, мс') as HTMLInputElement).value).toBe('7000')
    await userEvent.click(screen.getByRole('button', { name: 'Скопировать предыдущие параметры' }))
    expect((screen.getByLabelText('Тайм-аут, мс') as HTMLInputElement).value).toBe('7000')
    await act(async () => { await client.invalidateQueries({ queryKey: ['node-address-checks', 'n1', 'a1', 'e4.nat_ip.v1'] }) })
    await screen.findByText('v3 · 4000 ms · 600 s')
    expect((screen.getByLabelText('Тайм-аут, мс') as HTMLInputElement).value).toBe('7000')
    expect(s.writes()).toEqual([])
  })

  it('renders an expired passing observation as stale without claiming availability', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 1, timeoutMs: 3000, ttlSeconds: 600, lastRun: { status: 'pass', observedAt: '2020-01-01T00:00:00Z', expiresAt: '2020-01-02T00:00:00Z', durationMs: 37 } }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await screen.findByText(/последнее наблюдение: устарело, 2020-01-01T00:00:00Z/)
    expect(s.writes()).toEqual([])
  })

  it('rejects malformed lastRun geometry instead of displaying a result', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 1, timeoutMs: 3000, ttlSeconds: 600, lastRun: { status: 'pass', observedAt: '2026-12-27T10:00:00Z', expiresAt: '2026-12-28T10:00:00Z', durationMs: -1 } }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Сохранить версию' }) as HTMLButtonElement).disabled).toBe(true))
    expect(screen.queryByText(/последнее наблюдение/)).toBeNull()
    expect(s.writes()).toEqual([])
  })

  it('rejects a lastRun status array instead of coercing it to text', async () => {
    const headers = { 'X-Iceslab-Inventory-Generation': 'g1', 'X-Iceslab-Inventory-Revision': '7', 'X-Iceslab-Expectation-Version': '2' }
    const inventory = { nodeId: 'n1', status: 'ready', addresses: [{ id: 'a1', interface: 'eth0', localIp: '10.0.0.2', prefixLength: 24, up: true, kind: 'host', publicIp: '', expectedIp: '', state: 'confirmed', reason: '' }] }
    const s = server(node(), {
      'GET /api/nodes/n1/address-inventory': { body: inventory, headers },
      'GET /api/nodes/n1/addresses/a1/checks/e4.nat_ip.v1': { body: { check: 'e4.nat_ip.v1', mode: 'observe', versions: [{ version: 1, timeoutMs: 3000, ttlSeconds: 600, lastRun: { status: ['pass'], observedAt: '2026-12-27T10:00:00Z', expiresAt: '2026-12-28T10:00:00Z', durationMs: 37 } }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'IP-проверки' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Сохранить версию' }) as HTMLButtonElement).disabled).toBe(true))
    expect(screen.queryByText(/последнее наблюдение/)).toBeNull()
    expect(s.writes()).toEqual([])
  })
})
