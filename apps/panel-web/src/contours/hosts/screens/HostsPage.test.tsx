// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import HostsPage from '@/contours/hosts/screens/HostsPage'
import { renderApp, stubServer } from '@/test/app'

const host = (over: object = {}) => ({ id: 'h1', bindingId: 'b1', remark: 'Direct', enabled: true, addressOverride: null, isHidden: false, hiddenByCascade: null, reach: { squads: 2, users: 1000 }, disableForFormats: [], alpn: [], securityLayer: 'default', allowInsecure: false, ...over })

const server = (over: Record<string, object> = {}) =>
  stubServer({
    'GET /api/hosts': { body: { hosts: [host(), host({ id: 'h2', remark: 'Second', bindingId: 'b2' }), host({ id: 'h3', remark: 'Off', enabled: false })] } },
    'GET /api/bindings': { body: { bindings: [{ id: 'b1', profileId: 'p1', nodeId: 'n1', port: 443 }, { id: 'b2', profileId: 'p1', nodeId: 'n2', port: 443 }] } },
    'GET /api/nodes': { body: { nodes: [{ id: 'n1', name: 'de-01', address: '91.1.1.1:1337', status: 'online', countryCode: 'DE' }, { id: 'n2', name: 'se-01', address: '92.1.1.1:1337', status: 'unreachable', countryCode: 'SE' }], total: 2 } },
    'GET /api/profiles': { body: { profiles: [{ id: 'p1', name: 'vless-1', protocol: 'xray' }] } },
    'GET /api/squads': { body: { squads: [] } },
    ...over,
  })

afterEach(() => vi.unstubAllGlobals())

describe('HostsPage', () => {
  it('загрузка', () => {
    server()
    renderApp(<HostsPage />, { route: '/hosts' })
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('сбой: not "no hosts"', async () => {
    server({ 'GET /api/hosts': { status: 500, body: {} } })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Хосты не загрузились', {}, { timeout: 8000 })
    expect(screen.queryByText('Хостов пока нет')).toBeNull()
  })

  it('пусто: one empty, with the button', async () => {
    server({ 'GET /api/hosts': { body: { hosts: [] } } })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Хостов пока нет')
    expect(screen.getByRole('button', { name: 'Создать хост' })).toBeTruthy()
  })

  it('не проверено: a freshness that did not come is unknown, not a dash', async () => {
    server({ 'GET /api/hosts/h1/freshness': { status: 500, body: {} }, 'GET /api/hosts/h2/freshness': { body: { configChangedAt: '2026-11-01T00:00:00Z', current: 1, stale: 37, total: 38, neverFetched: 2, retentionDays: 30 } }, 'GET /api/hosts/h3/freshness': { body: { configChangedAt: '2026-11-01T00:00:00Z', current: 1, stale: 0, total: 1, neverFetched: 0, retentionDays: 30 } } })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    await userEvent.click(screen.getByRole('button', { name: 'Фильтры' }))
    await userEvent.click(screen.getByRole('switch', { name: /На старой ссылке/ }))
    await screen.findByText('неизвестно')
    await userEvent.click(await screen.findByRole('button', { name: '37 из 38' }))
    expect((await screen.findByRole('dialog')).textContent).toMatch(/Считаем людей/)
  })

  it('asks freshness only while the column is on', async () => {
    const s = server()
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    expect(s.sent.some((r) => r.path.includes('freshness'))).toBe(false)
  })

  it('reads the state, the word is "не отвечает"', async () => {
    server()
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Second')
    expect(screen.getByRole('button', { name: /Не отвечает/ })).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: /Выключены/ }))
    await waitFor(() => expect(screen.queryByText('Direct')).toBeNull())
    expect(screen.getByText('Off')).toBeTruthy()
  })

  it('moving to the first place sends the whole order', async () => {
    const s = server({ 'PUT /api/hosts/reorder': { body: { hosts: [] } } })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Second')
    await userEvent.click(screen.getAllByRole('button', { name: 'На первое место' })[1] as HTMLElement)
    await waitFor(() => expect(s.writes()[0]?.body).toEqual({ hostIds: ['h2', 'h1', 'h3'] }))
  })

  it('reorders host columns and keeps headers and cells in the same order', async () => {
    const storage = new Map<string, string>([['iceslab:user-columns:v3', JSON.stringify({ order: ['users', 'status'], hidden: [], pins: {}, widths: {} })]])
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key),
    })
    const s = server()
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    const headers = () => screen.getAllByRole('columnheader').map((cell) => cell.textContent?.trim()).filter(Boolean)
    const cells = () => within(screen.getAllByRole('row')[1]!).getAllByRole('cell').map((cell) => cell.textContent?.trim())
    expect(headers()).toEqual(['Хост', 'Адрес', 'Профиль', 'Протокол', 'Нода', 'Сквады', 'Юзеры', 'Состояние'])
    expect(cells()[2]).toBe('vless-1')
    await userEvent.click(screen.getByRole('button', { name: 'Колонки' }))
    const handles = () => screen.getAllByRole('button', { name: /Переместить колонку/ })
    const source = handles()[2]!
    const drop = handles().at(-1)!
    fireEvent.dragStart(source, { dataTransfer: { setData: vi.fn(), effectAllowed: 'move' } })
    fireEvent.drop(drop)
    fireEvent.dragEnd(source)
    await waitFor(() => expect(headers()).toEqual(['Хост', 'Адрес', 'Протокол', 'Нода', 'Сквады', 'Юзеры', 'Профиль', 'Состояние']))
    expect(cells()[6]).toBe('vless-1')
    expect(s.writes()).toEqual([])
  })

  it('saves and resets only the host column layout; moving a row still calls host reorder', async () => {
    const s = server({ 'PUT /api/hosts/reorder': { body: { hosts: [] } } })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    await userEvent.click(screen.getByRole('button', { name: 'Колонки' }))
    const handles = () => screen.getAllByRole('button', { name: /Переместить колонку/ })
    const source = handles()[1]!
    const drop = handles().at(-1)!
    fireEvent.dragStart(source, { dataTransfer: { setData: vi.fn(), effectAllowed: 'move' } })
    fireEvent.drop(drop)
    fireEvent.dragEnd(source)
    await userEvent.keyboard('{Escape}')
    await userEvent.click(screen.getByRole('button', { name: 'Колонки' }))
    expect(handles()[6]?.getAttribute('aria-label')).toBe(source.getAttribute('aria-label'))
    await userEvent.click(screen.getByRole('button', { name: 'Сброс порядка' }))
    expect(handles()[1]?.getAttribute('aria-label')).toBe(source.getAttribute('aria-label'))
    expect(s.writes()).toEqual([])
    const rows = screen.getAllByRole('row').slice(1)
    fireEvent.dragStart(rows[1]!, { dataTransfer: { setData: vi.fn(), effectAllowed: 'move' } })
    fireEvent.drop(rows[0]!)
    fireEvent.dragEnd(rows[1]!)
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/hosts/reorder', body: { hostIds: ['h2', 'h1', 'h3'] } }]))
  })

  it('uses height auto by default and header drag reorders columns without a row PUT for long lists', async () => {
    const many = Array.from({ length: 118 }, (_, index) => host({ id: `h${index}`, remark: `Host ${index}`, bindingId: 'b1' }))
    const s = server({ 'GET /api/hosts': { body: { hosts: many } } })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Host 0')
    expect((screen.getByRole('combobox', { name: 'Размер страницы' }) as HTMLSelectElement).value).toBe('auto')
    expect(screen.getByText(/Сервер принимает до/)).toBeTruthy()

    const headers = () => screen.getAllByRole('columnheader').map((cell) => cell.textContent?.trim()).filter(Boolean)
    const source = screen.getByRole('columnheader', { name: 'Профиль' })
    const target = screen.getByRole('columnheader', { name: 'Состояние' })
    fireEvent.dragStart(source, { dataTransfer: { setData: vi.fn(), effectAllowed: 'move' } })
    fireEvent.drop(target)
    fireEvent.dragEnd(source)
    await waitFor(() => expect(headers()).toEqual(['Хост', 'Адрес', 'Протокол', 'Нода', 'Сквады', 'Юзеры', 'Профиль', 'Состояние']))
    expect(s.writes()).toEqual([])
  })

  it('keeps visibility and density in the host-only v1 preference', async () => {
    const storage = new Map<string, string>()
    vi.stubGlobal('localStorage', {
      getItem: (key: string) => storage.get(key) ?? null,
      setItem: (key: string, value: string) => storage.set(key, value),
      removeItem: (key: string) => storage.delete(key),
    })
    server()
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    await userEvent.click(screen.getByRole('button', { name: 'Колонки' }))
    await userEvent.click(screen.getByRole('switch', { name: 'Адрес' }))
    expect(screen.queryByRole('columnheader', { name: 'Адрес' })).toBeNull()
    expect(JSON.parse(storage.get('iceslab:host-columns:v1') ?? '{}')).toMatchObject({ hidden: ['address'], density: 'normal' })
    await userEvent.click(screen.getByRole('button', { name: 'Плотность строк' }))
    expect(JSON.parse(storage.get('iceslab:host-columns:v1') ?? '{}')).toMatchObject({ hidden: ['address'], density: 'compact' })
  })

  it('previews bulk hosts, shows assigned ports, and applies the exact plan once', async () => {
    const s = server({
      'POST /api/hosts/bulk/preview': { body: { planHash: 'plan-1', items: [{ index: 0, profileId: 'p1', nodeId: 'n1', bindingId: null, port: 10000, transport: 'tcp', willCreateBinding: true, willCreateHost: true }], conflicts: [] } },
      'POST /api/hosts/bulk': { body: { items: [{ index: 0, hostId: 'h-new', bindingId: 'b-new', port: 10000 }] } },
    })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    await userEvent.click(screen.getByRole('button', { name: 'Массовое создание' }))
    const dialog = await screen.findByRole('dialog')
    const selects = within(dialog).getAllByRole('combobox')
    await userEvent.selectOptions(selects[0]!, 'p1')
    await userEvent.selectOptions(selects[1]!, 'n1')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Проверить доступность' }))
    await within(dialog).findByText(/Назначено портов: 1/)
    expect(s.writes()[0]?.body).toMatchObject({ items: [{ profileId: 'p1', nodeId: 'n1' }], portRange: { start: 10000, end: 59999 } })
    await userEvent.click(within(dialog).getByRole('button', { name: 'Создать хосты' }))
    await within(dialog).findByText('Создано хостов: 1')
    expect(s.writes()[1]?.body).toMatchObject({ planHash: 'plan-1', items: [{ profileId: 'p1', nodeId: 'n1' }] })
    expect(s.writes()).toHaveLength(2)
  })

  it('does not retry apply after a changed plan', async () => {
    const s = server({
      'POST /api/hosts/bulk/preview': { body: { planHash: 'stale-plan', items: [{ index: 0, profileId: 'p1', nodeId: 'n1', bindingId: null, port: 10000, transport: 'tcp', willCreateBinding: true, willCreateHost: true }], conflicts: [] } },
      'POST /api/hosts/bulk': { status: 409, body: { code: 'BULK_PLAN_CHANGED', error: 'BULK_PLAN_CHANGED', message: 'Bulk plan is no longer current' } },
    })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    await userEvent.click(screen.getByRole('button', { name: 'Массовое создание' }))
    const dialog = await screen.findByRole('dialog')
    const selects = within(dialog).getAllByRole('combobox')
    await userEvent.selectOptions(selects[0]!, 'p1')
    await userEvent.selectOptions(selects[1]!, 'n1')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Проверить доступность' }))
    await within(dialog).findByText(/Назначено портов: 1/)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Создать хосты' }))
    await within(dialog).findByText('Данные изменились. Запустите проверку ещё раз.')
    expect(s.writes()).toHaveLength(2)
  })

  it('disables bulk creation when there are no profile or node choices', async () => {
    server({ 'GET /api/profiles': { body: { profiles: [] } } })
    renderApp(<HostsPage />, { route: '/hosts' })
    await screen.findByText('Direct')
    expect((screen.getByRole('button', { name: 'Массовое создание' }) as HTMLButtonElement).disabled).toBe(true)
  })
})
