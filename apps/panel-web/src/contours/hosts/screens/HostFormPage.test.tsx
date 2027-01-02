// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import HostFormPage from '@/contours/hosts/screens/HostFormPage'
import { ALL_SQUAD_ID } from '@/lib/domain/squads'
import type { operations } from '@/lib/net/operator'
import { renderApp, stubServer, type SentRequest } from '@/test/app'

const host = { id: 'h1', bindingId: 'b1', remark: 'Direct', enabled: true, addressOverride: null, portOverride: null, sniOverride: null, hostHeaderOverride: null, pathOverride: null, fingerprintOverride: null, alpn: [], allowInsecure: false, securityLayer: 'default', disableForFormats: [], serverDescription: null, isHidden: false, hiddenByCascade: null, reach: { squads: 1, users: 10 } }
const squad = (id: string, name: string, hostIds: string[], profileIds: string[]) => ({ id, name, description: null, hostIds, profileIds, exitAcl: [], policyIds: [], memberCount: 3, hwidDeviceLimit: null })

const server = (over: Record<string, object> = {}) =>
  stubServer({
    'GET /api/hosts': { body: { hosts: [host] } },
    'GET /api/bindings': { body: { bindings: [{ id: 'b1', profileId: 'p1', nodeId: 'n1', port: 443 }] } },
    'GET /api/nodes': { body: { nodes: [{ id: 'n1', name: 'de-01', address: '91.1.1.1:1337', status: 'online', countryCode: 'DE', engines: ['xray'] }], total: 1 } },
    'GET /api/profiles': { body: { profiles: [{ id: 'p1', name: 'vless-1', protocol: 'xray', effectiveEngine: 'xray', config: { network: 'raw' } }] } },
    'GET /api/squads': { body: { squads: [squad(ALL_SQUAD_ID, 'All', [], ['p1']), squad('s1', 'premium', ['other'], ['p9'])] } },
    'GET /api/profiles/p1/host-fields': { body: { fields: { sniOverride: { supported: true } } } },
    'GET /api/profiles/p1/formats': { body: { door: 'x', formats: [{ format: 'xray', carried: true, why: 'carried' }] } },
    'POST /api/nodes/n1/port-check': {
      body: { ok: true, certainty: 'full', conflicts: [], otherTransport: null, note: null } satisfies operations['checkNodePort']['responses'][200]['content']['application/json'],
    },
    ...over,
  })

const page = (route = '/hosts/h1') =>
  renderApp(
    <Routes>
      <Route path="/hosts/new" element={<HostFormPage />} />
      <Route path="/hosts/:id" element={<HostFormPage />} />
      <Route path="/hosts" element={<div>list</div>} />
    </Routes>,
    { route },
  )

afterEach(() => vi.unstubAllGlobals())
vi.setConfig({ testTimeout: 20_000 })

describe('HostFormPage', () => {
  it('загрузка', () => {
    server()
    page()
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('сбой', async () => {
    server({ 'GET /api/hosts': { status: 500, body: {} } })
    page()
    await screen.findByText('Хосты не загрузились', {}, { timeout: 8000 })
  })

  it('пусто: a deleted host says so', async () => {
    server({ 'GET /api/hosts': { body: { hosts: [] } } })
    page()
    await screen.findByText('Уже удалён')
  })

  it('marks create name, profile, node and port as required by their roles', async () => {
    server()
    page('/hosts/new')
    const name = await screen.findByRole('textbox', { name: 'Имя' })
    const profile = screen.getByRole('combobox', { name: 'Профиль' })
    expect(name.getAttribute('aria-required')).toBe('true')
    expect(profile.getAttribute('aria-required')).toBe('true')
    expect(profile.closest('[data-missing]')?.getAttribute('data-missing')).toBe('true')

    await userEvent.click(screen.getByRole('button', { name: /Нода и порт/ }))
    const port = screen.getByRole('textbox', { name: 'Порт на ноде' })
    const nodes = screen.getByRole('radiogroup', { name: 'Нода и порт' })
    expect(port.getAttribute('aria-required')).toBe('true')
    expect(port.closest('[data-missing]')?.getAttribute('data-missing')).toBe('true')
    expect(nodes.getAttribute('aria-required')).toBe('true')
    expect(nodes.getAttribute('aria-describedby')).toBe(screen.getByText('Выберите ноду для этого хоста.').id)
    expect(nodes.getAttribute('data-missing')).toBe('true')
  })

  it('не проверено: fields that did not come say so', async () => {
    server({ 'GET /api/profiles/p1/host-fields': { status: 500, body: {} } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Как видит клиент/ }))
    await screen.findByText('Поля профиля не загрузились', {}, { timeout: 8000 })
  })

  it('shows unknown compatibility without blocking a node which has not reported its core', async () => {
    server()
    page('/hosts/new?profileId=p1&nodeId=n1')
    await userEvent.click(await screen.findByRole('button', { name: /Нода и порт/ }))
    expect((await screen.findAllByText(/Совместимость неизвестна: нода de-01 ещё не сообщила о ядре xray/)).length).toBeGreaterThan(0)
    expect((screen.getByRole('button', { name: 'Создать' }) as HTMLButtonElement).disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'New' } })
    fireEvent.change(screen.getByLabelText('Порт на ноде'), { target: { value: '8443' } })
    await screen.findByText('Порт свободен')
    expect((screen.getByRole('button', { name: 'Создать' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('blocks a node whose reported profile core is not installed', async () => {
    server({
      'GET /api/nodes': { body: { nodes: [{ id: 'n1', name: 'de-01', address: '91.1.1.1:1337', status: 'online', countryCode: 'DE', cores: { observedAt: '2026-12-15T00:00:00Z', cores: [{ name: 'xray', engine: 'xray', installed: false }] } }], total: 1 } },
    })
    page('/hosts/new?profileId=p1&nodeId=n1')
    await userEvent.click(await screen.findByRole('button', { name: /Нода и порт/ }))
    expect((await screen.findAllByText(/Нода de-01: ядро xray не установлено/)).length).toBeGreaterThan(0)
    expect((screen.getByRole('button', { name: 'Создать' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('shows the server refusal when compatibility changed after the form was opened', async () => {
    server({
      'POST /api/hosts': { status: 409, body: { error: 'PROFILE_DOES_NOT_RUN_ON_NODE', nodeName: 'de-01', neededEngine: 'xray', reportedEngines: [], canWait: false } },
    })
    page('/hosts/new?profileId=p1&nodeId=n1')
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'New' } })
    await userEvent.click(screen.getByRole('button', { name: /Нода и порт/ }))
    fireEvent.change(screen.getByLabelText('Порт на ноде'), { target: { value: '8443' } })
    await screen.findByText('Порт свободен')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText(/Нода de-01: нет ядра xray, профиль на ней не заработает/)
  })

  it('an untouched form sends nothing, a change only itself', async () => {
    const s = server({ 'PUT /api/hosts/h1': { body: host } })
    page()
    const save = (await screen.findByRole('button', { name: 'Сохранить' })) as HTMLButtonElement
    expect(save.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'New' } })
    await waitFor(() => expect(save.disabled).toBe(false))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/hosts/h1', body: { remark: 'New' } }]))
  })

  it('F-15: the own address refuses at the field and closes the save', async () => {
    server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: /^Адрес/ }))
    fireEvent.change(screen.getByLabelText('Своё имя или адрес'), { target: { value: 'a.example:443' } })
    await screen.findByText('Без порта: порт задаётся отдельно')
    expect((screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('F-15, AUDT: a path, query, fragment or user part in the own address refuses at the field', async () => {
    const s = server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: /^Адрес/ }))
    fireEvent.change(screen.getByLabelText('Своё имя или адрес'), { target: { value: 'cdn.example.net/x?y#z' } })
    await screen.findByText('Без «/», «?», «#» и «@»: только имя или адрес')
    expect((screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it.each([
    ['full', null, 'Порт свободен'],
    ['partial', 'reserved-ports-unknown', 'Конфликтов не найдено. Нода не сообщила служебные порты.'],
    ['partial', null, 'Не удалось проверить порт. Повторим проверку при сохранении.'],
  ])('reports port certainty %s and note %s', async (certainty, note, hint) => {
    const s = server({ 'POST /api/nodes/n1/port-check': { body: { ok: true, certainty, conflicts: [], otherTransport: null, note } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Нода и порт/ }))
    fireEvent.change(screen.getByLabelText('Порт на ноде'), { target: { value: '8443' } })
    await screen.findByText(hint)
    if (certainty !== 'full') expect(screen.queryByText('Порт свободен')).toBeNull()
    expect(s.writes().find(w => w.path.endsWith('/port-check'))?.body).toEqual({ port: 8443, transport: 'tcp', exceptBindingId: 'b1' })
    expect((screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('shows a service conflict even with incomplete inventory and blocks the conflicting save', async () => {
    server({ 'POST /api/nodes/n1/port-check': { body: {
      ok: false, certainty: 'partial', conflicts: [{ kind: 'core-service', port: 8443, transport: 'tcp', ownerKey: 'fixture' }],
      otherTransport: null, note: 'reserved-ports-unknown',
    } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Нода и порт/ }))
    fireEvent.change(screen.getByLabelText('Порт на ноде'), { target: { value: '8443' } })
    await screen.findByText(/8443: занят службой ядра/)
    expect(screen.queryByText('Порт свободен')).toBeNull()
    expect((screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('honours a late write refusal without owner details and clears it on a new port', async () => {
    server({ 'PUT /api/hosts/h1': { status: 409, body: { error: 'PORT_TAKEN_PROFILE' } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Нода и порт/ }))
    const field = screen.getByLabelText('Порт на ноде')
    fireEvent.change(field, { target: { value: '8443' } })
    await screen.findByText('Порт свободен')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await screen.findByText('Порт занят. Выберите другой порт.')
    expect(screen.queryByText('Порт свободен')).toBeNull()
    fireEvent.change(field, { target: { value: '9443' } })
    await screen.findByText('Порт свободен')
    expect(screen.queryByText('Порт занят. Выберите другой порт.')).toBeNull()
  })

  it('excludes the destination for a single host but keeps it occupied for a whole inbound move', async () => {
    const s = server({
      'GET /api/bindings': { body: { bindings: [
        { id: 'b1', profileId: 'p1', nodeId: 'n1', port: 443 },
        { id: 'b2', profileId: 'p1', nodeId: 'n1', port: 8443 },
      ] } },
      'GET /api/hosts': { body: { hosts: [host, { ...host, id: 'h2', bindingId: 'b2', remark: 'Second' }] } },
      'POST /api/nodes/n1/port-check': ({ body }: SentRequest) => {
        const join = (body as { exceptBindingId?: string }).exceptBindingId === 'b2'
        return { body: { ok: join, certainty: 'full', otherTransport: null, note: null,
          conflicts: join ? [] : [{ kind: 'profile', port: 8443, transport: 'tcp', name: 'vless-1' }] } }
      },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Нода и порт/ }))
    fireEvent.change(screen.getByLabelText('Порт на ноде'), { target: { value: '8443' } })
    await waitFor(() => expect(s.writes().at(-1)?.body).toEqual({ port: 8443, transport: 'tcp', exceptBindingId: 'b2' }))
    await screen.findByText(/Second/)
    const save = screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement
    expect(save.disabled).toBe(false)
    expect(screen.queryByText('Порт свободен')).toBeNull()
    await userEvent.click(screen.getByText('Весь инбаунд'))
    await screen.findByText(/занят профилем vless-1/)
    expect(s.writes().at(-1)?.body).toEqual({ port: 8443, transport: 'tcp', exceptBindingId: 'b1' })
    expect(save.disabled).toBe(true)
    expect(screen.queryByText(/Second/)).toBeNull()
  })

  it('keeps an invalid client port visible and blocks a write', async () => {
    const s = server({ 'GET /api/hosts': { body: { hosts: [{ ...host, portOverride: 8443 }] } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /^Адрес/ }))
    const field = screen.getByLabelText('Порт у клиента') as HTMLInputElement
    expect(field.value).toBe('8443')
    fireEvent.change(field, { target: { value: 'xx' } })
    expect(field.value).toBe('xx')
    await screen.findByText('Введите порт от 1 до 65535.')
    expect((screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it('a wrong SNI stands at the field with the names the node serves', async () => {
    server({ 'PUT /api/hosts/h1': { status: 400, body: { error: 'SNI_MISMATCH', expected: ['a.example'] } } })
    page()
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'New' } })
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await screen.findByText(/Нода обслуживает только: a\.example/)
  })

  it('the last host of a squad cannot be deleted, the reason names the squad', async () => {
    const s = server({ 'GET /api/squads': { body: { squads: [squad('s1', 'premium', ['h1'], ['p1'])] } } })
    page()
    await screen.findByText(/последний хост сквада \(premium\)/)
    expect((screen.getByRole('button', { name: 'Удалить хост' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it('F-32: squads still loading close the delete with the reason', async () => {
    server({ 'GET /api/squads': { hold: true } })
    page()
    await screen.findByText(/Не могу проверить сквады/)
    expect((screen.getByRole('button', { name: 'Удалить хост' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('F-32: squads that failed close the delete, not "nobody loses"', async () => {
    const s = server({ 'GET /api/squads': { status: 500, body: {} } })
    page()
    await screen.findByText(/Не могу проверить сквады/, {}, { timeout: 8000 })
    expect((screen.getByRole('button', { name: 'Удалить хост' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it('F-32: with squads in and none losing, the delete opens', async () => {
    server()
    page()
    await waitFor(() => expect((screen.getByRole('button', { name: 'Удалить хост' }) as HTMLButtonElement).disabled).toBe(false))
    expect(screen.queryByText(/Не могу проверить сквады/)).toBeNull()
  })

  it('U2: a server deletion refusal names every affected squad', async () => {
    const s = server({
      'DELETE /api/hosts/h1': { status: 409, body: { error: 'HOST_SELECTION_REQUIRED', message: 'Update the affected squads first.', squadIds: ['s1', 's2'] } },
    })
    page()
    await waitFor(() => expect((screen.getByRole('button', { name: 'Удалить хост' }) as HTMLButtonElement).disabled).toBe(false))
    await userEvent.click(screen.getByRole('button', { name: 'Удалить хост' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Удалить хост' }))
    await screen.findByText(/premium.*s2/)
    expect(s.writes()).toHaveLength(1)
  })

  it('a new host goes in a second request to the squads, read fresh; All is closed', async () => {
    const s = server({ 'POST /api/hosts': { status: 201, body: { ...host, id: 'h9' } }, 'PUT /api/squads/s1': { body: {} }, 'GET /api/hosts/h9': { body: { ...host, id: 'h9' } } })
    page('/hosts/new?profileId=p1&nodeId=n1')
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'New' } })
    await userEvent.click(screen.getByRole('button', { name: /Нода и порт/ }))
    fireEvent.change(screen.getByLabelText('Порт на ноде'), { target: { value: '8443' } })
    await userEvent.click(screen.getByRole('button', { name: /Выдать в сквады/ }))
    expect((screen.getByRole('checkbox', { name: 'All' }) as HTMLInputElement).disabled).toBe(true)
    await userEvent.click(await screen.findByRole('checkbox', { name: 'premium' }))
    await waitFor(() => expect((screen.getByRole('button', { name: 'Создать' }) as HTMLButtonElement).disabled).toBe(false))
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes().find((w) => w.path === '/api/squads/s1')?.body).toEqual({ hostIds: ['other', 'h9'], profileIds: ['p9', 'p1'] }))
  })

  it('a refused hand-over names the squad and stays on the host', async () => {
    server({ 'PUT /api/squads/s1': { status: 400, body: { error: 'X', message: 'squad says no' } }, 'PUT /api/hosts/h1': { body: host } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Выдать в сквады/ }))
    await userEvent.click(await screen.findByRole('checkbox', { name: 'premium' }))
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await screen.findByText(/не выдан в сквады: premium: squad says no/)
  })
})
