// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import NodeCreatePage from '@/contours/nodes/screens/NodeCreatePage'
import { guardedLeave } from '@/lib/leaveGuard'
import { coreVersionChoices } from '@/lib/old/coreVersions'
import { renderApp, stubServer } from '@/test/app'

const created = (bootstrap: object) => ({ id: 'n9', name: 'de-09', address: '9.9.9.9:1337', status: 'unknown', cores: null, payload: 'SECRET', bootstrap })

const server = (over: Record<string, object> = {}) =>
  stubServer({
    'GET /api/nodes': { body: { nodes: [{ id: 'n1', name: 'de-01', address: '91.1.1.1:1337', status: 'online' }], total: 1 } },
    'GET /api/regions': { body: { regions: [] } },
    'GET /api/nodes/n9': { body: { id: 'n9', name: 'de-09', address: '9.9.9.9:1337', status: 'unknown', cores: null } },
    ...over,
  })

const fill = (name: string, host: string) => {
  fireEvent.change(screen.getByLabelText('Имя'), { target: { value: name } })
  fireEvent.change(screen.getByLabelText('Адрес сервера'), { target: { value: host } })
}

afterEach(() => vi.unstubAllGlobals())

describe('NodeCreatePage', () => {
  it('sends only the selected installer options and excludes the unsupported site flag', async () => {
    const s = server({ 'POST /api/nodes': { status: 409, body: { error: 'NODE_EXISTS' } } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: /Защита сервера/ }))
    expect((screen.getByRole('checkbox', { name: /Сайт на порту/ }) as HTMLInputElement).disabled).toBe(true)
    await userEvent.click(screen.getByRole('checkbox', { name: /UFW/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: /fail2ban/ }))
    fireEvent.change(screen.getByLabelText('Адреса для входа по SSH'), { target: { value: '192.0.2.1, 192.0.2.2' } })
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect((s.writes()[0]?.body as { hardening: object }).hardening).toEqual({
      ufwLockdown: true, fail2ban: true, sshAllowlist: ['192.0.2.1', '192.0.2.2'],
    })
  })

  it('names who holds the name and the address before asking the server', async () => {
    const s = server()
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    await waitFor(() => expect(s.sent.length).toBeGreaterThan(0))
    fill('de-01', '91.1.1.1')
    await screen.findByText('Такое имя уже есть')
    await screen.findByText('Адрес уже занят нодой de-01')
    expect((screen.getByRole('button', { name: 'Создать' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('загрузка: the form is open while the list of nodes is on its way', () => {
    server()
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    expect(screen.getByLabelText('Имя')).toBeTruthy()
    expect(screen.queryByText('Такое имя уже есть')).toBeNull()
  })

  it('marks the actually required create fields by their roles', () => {
    server()
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    const name = screen.getByRole('textbox', { name: 'Имя' })
    const address = screen.getByRole('textbox', { name: 'Адрес сервера' })
    expect(name.getAttribute('aria-required')).toBe('true')
    expect(address.getAttribute('aria-required')).toBe('true')
    expect(name.closest('[data-missing]')?.getAttribute('data-missing')).toBe('true')
    expect(address.closest('[data-missing]')?.getAttribute('data-missing')).toBe('true')
  })

  it('shows when the region source is loading or unavailable', async () => {
    server({ 'GET /api/regions': { status: 500, body: {} } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    await userEvent.click(screen.getByRole('button', { name: /Домен и распределение/ }))
    await screen.findByText(/Список регионов не загрузился/)
    expect(screen.getByRole('button', { name: 'Повторить' })).toBeTruthy()
  })

  it('не проверено: a list that did not come claims nothing taken, the server decides', async () => {
    const s = server({ 'GET /api/nodes': { status: 500, body: {} }, 'POST /api/nodes': { status: 409, body: { error: 'NODE_EXISTS', message: 'Node with this name exists' } } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    fill('de-01', '91.1.1.1')
    expect(screen.queryByText('Такое имя уже есть')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText('Такое имя уже есть')
    expect(s.writes()).toHaveLength(1)
  })

  it('core versions: the picker comes with the server field, nothing chosen sends no key, a pin sends only itself', async () => {
    const pin = coreVersionChoices('xray').find((c) => c.kind !== 'recommended' && c.blocked === null)
    const s = server({ 'GET /api/nodes': { body: { nodes: [], total: 0, fields: ['coreVersions', 'intendedEngines'] } },
      'GET /api/core-releases/xray/choices': { status: 404 }, 'POST /api/nodes': { status: 400, body: { error: 'CORE_VERSION_NOT_LISTED', problems: ['xray: no such release'] } } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    await userEvent.click(screen.getByRole('button', { name: /Ядра/ }))
    await screen.findByText('Версии ядер')
    expect(screen.getByRole('checkbox', { name: 'xray', checked: false })).toBeTruthy()
    expect(await screen.findByRole('radio', { name: /Рекомендуемая/ })).toBeTruthy()
    await userEvent.click(screen.getByRole('checkbox', { name: 'xray' }))
    await userEvent.click(await screen.findByRole('radio', { name: new RegExp('Закрепить ' + pin?.value) }))
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect((s.writes()[0]?.body as { coreVersions: object }).coreVersions).toEqual({ xray: pin?.value })
    await screen.findByText('xray: no such release')
  })

  it('offers only server-visible Xray releases when the catalogue is available', async () => {
    server({ 'GET /api/nodes': { body: { nodes: [], total: 0, fields: ['coreVersions', 'intendedEngines'] } },
      'GET /api/core-releases/xray/choices': { body: { recommended: '26.3.27',
        releases: [{ label: '26.3.27', version: '26.3.27', arches: ['amd64', 'arm64'] }] } } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    await userEvent.click(screen.getByRole('button', { name: /Ядра/ }))
    await screen.findByRole('radio', { name: /Рекомендуемая.*26\.3\.27/ })
    expect(screen.getAllByRole('radio')).toHaveLength(2)
  })

  it('core versions: an older server gets no picker and no key', async () => {
    const s = server({ 'POST /api/nodes': { status: 400, body: { error: 'X', message: 'stop' } } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    await waitFor(() => expect(s.sent.length).toBeGreaterThan(0))
    expect(screen.queryByText('Версии ядер')).toBeNull()
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect('coreVersions' in (s.writes()[0]?.body as object)).toBe(false)
  })

  it('сбой: a refused create stays on the form in the server words', async () => {
    server({ 'POST /api/nodes': { status: 400, body: { error: 'INVALID_ENGINES', message: 'bad engines' } } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText(/bad engines/)
    expect(screen.getByLabelText('Имя')).toBeTruthy()
  })

  it('пусто: no cores are a choice, the closed step says only the agent', () => {
    server()
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    expect(screen.getByRole('button', { name: /Ядра/ }).getAttribute('aria-expanded')).toBe('false')
    expect(screen.getByRole('button', { name: /только агент/ })).toBeTruthy()
  })

  it('creates with no cores ticked: only the agent, and shows the command once', async () => {
    const s = server({ 'POST /api/nodes': { status: 201, body: created({ token: 't', expiresAt: '2026-11-06T12:15:00Z', command: 'bash install --bootstrap t' }) } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText('bash install --bootstrap t')
    const body = s.writes()[0]?.body as { intendedEngines: string[]; address: string }
    expect(body.intendedEngines).toEqual([])
    expect(body.address).toBe('9.9.9.9:1337')
  })

  it('F-29: without https the order is download, scp, run, and closing without the file asks', async () => {
    server({ 'POST /api/nodes': { status: 201, body: created({ token: 't', expiresAt: '2026-11-06T12:15:00Z', command: 'bash install --payload-file /root/node.payload', payloadOnly: true }) } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText('У панели нет https: нода ставится из файла')
    const steps = within(screen.getByRole('list', { name: 'Установка из файла' })).getAllByRole('listitem')
    expect(steps[0]?.textContent).toMatch(/Скачать файл/)
    expect(steps[1]?.textContent).toMatch(/scp/)
    expect(steps[2]?.textContent).toMatch(/--payload-file/)
    await userEvent.click(screen.getByRole('button', { name: 'Я сохранил' }))
    expect((await screen.findByRole('dialog')).textContent).toMatch(/больше не выдаётся/)
  })

  it('F-29: leaving by the menu or the sign-out asks the same, and goes where the menu was going', async () => {
    server({ 'POST /api/nodes': { status: 201, body: created({ token: 't', expiresAt: '2026-11-06T12:15:00Z', command: 'bash install --payload-file /root/node.payload', payloadOnly: true }) } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText('У панели нет https: нода ставится из файла')
    const menuLeave = vi.fn()
    act(() => guardedLeave(menuLeave))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toMatch(/больше не выдаётся/)
    expect(menuLeave).not.toHaveBeenCalled()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Закрыть без файла' }))
    expect(menuLeave).toHaveBeenCalledTimes(1)
  })

  it('F-29: once the file is saved the menu goes straight on', async () => {
    vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: () => 'blob:x', revokeObjectURL: () => undefined }))
    server({ 'POST /api/nodes': { status: 201, body: created({ token: 't', expiresAt: '2026-11-06T12:15:00Z', command: 'bash install --payload-file /root/node.payload', payloadOnly: true }) } })
    renderApp(<NodeCreatePage />, { route: '/nodes/new' })
    fill('de-09', '9.9.9.9')
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await userEvent.click(await screen.findByRole('button', { name: 'Скачать payload' }))
    const menuLeave = vi.fn()
    act(() => guardedLeave(menuLeave))
    expect(menuLeave).toHaveBeenCalledTimes(1)
    expect(screen.queryByRole('dialog')).toBeNull()
  })
})
