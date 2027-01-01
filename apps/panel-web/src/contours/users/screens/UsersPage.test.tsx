// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import UsersPage from '@/contours/users/screens/UsersPage'
import * as cards from '@/contours/users/lib/subscriptionCard'
import { qrSvg } from '@/lib/qr'
import { ALL_SQUAD_ID } from '@/lib/domain/squads'
import { renderApp, stubServer, NOW } from '@/test/app'

const GiB = 1024 ** 3
const iso = (fromNowDays: number) => new Date(NOW + fromNowDays * 86_400_000).toISOString()

const user = (over: object = {}) => ({
  id: 'u1',
  shortId: 'a7f3c1xx',
  username: 'kate_m',
  status: 'active',
  expireAt: iso(6),
  trafficLimitBytes: 50 * GiB,
  trafficUsedBytes: 39 * GiB,
  lifetimeTrafficBytes: 100 * GiB,
  trafficLimitStrategy: 'month',
  lastTrafficResetAt: null,
  lastOnlineAt: new Date(NOW - 60_000).toISOString(),
  firstConnectedAt: iso(-30),
  lastConnectedNodeId: 'n1',
  lastConnectedNodeName: 'nl-02',
  subscriptionToken: 'tok',
  subRevokedAt: null,
  hwidDeviceLimit: null,
  routingPreset: null,
  customRoutingPresetId: null,
  description: null,
  tag: null,
  telegramId: null,
  email: null,
  groupIds: [ALL_SQUAD_ID],
  createdAt: iso(-60),
  updatedAt: iso(-1),
  ...over,
})

const OVERVIEW = {
  users: { total: 1358, byStatus: { active: 1204, expired: 96, limited: 21, disabled: 37 }, onlineNow: 1, onlineToday: 2 },
  traffic: { todayBytes: 0, yesterdayBytes: 0, last7dBytes: 0, prev7dBytes: 0, last30dBytes: 0, prev30dBytes: 0, calendarMonthBytes: 0, currentYearBytes: 0, last24hHourly: [] },
  system: { onlineNodeCount: 1, totalNodeCount: 1 },
  inventory: { profileCount: 1, squadCount: 1, hostCount: 1 },
  host: null,
  nodes: [],
}

const squad = (id: string, name: string, hostIds: string[], profileIds: string[]) => ({ id, name, description: null, hostIds, profileIds, memberCount: 1, hwidDeviceLimit: null, routingPreset: null, customRoutingPresetId: null })

const server = (over: Record<string, object | ((r: { path: string; body: unknown }) => object)> = {}) =>
  stubServer({
    'GET /api/users': { body: { users: [user()], total: 1 } },
    'GET /api/dashboard/overview': { body: OVERVIEW },
    'GET /api/squads': { body: { squads: [squad(ALL_SQUAD_ID, 'All', [], ['p'])] } },
    'GET /api/nodes': { body: { nodes: [], total: 0 } },
    'GET /api/users/tags': { body: { tags: [] } },
    'GET /api/auth/status': { body: { panel: { publicUrl: 'https://panel.test', subscriptionPathPrefix: '/sub' } } },
    'GET /api/users/u1/endpoints': { body: { endpoints: [] } },
    'GET /api/users/u1/delivery': { body: { routing: { effectivePreset: { id: 'x', name: 'proxy-all', builtIn: true }, userPreset: null, squadPreset: null, squadConflict: false } } },
    'GET /api/users/u1/hwid-devices': { body: { devices: [] } },
    ...over,
  })

const page = () => renderApp(<UsersPage />, { route: '/users' })
const openMenu = async () => {
  await userEvent.click(await screen.findByRole('button', { name: 'Действия с kate_m' }))
}

vi.setConfig({ testTimeout: 30_000 })

beforeEach(() => {
  vi.stubGlobal('localStorage', { getItem: () => null, setItem: () => undefined })
})
afterEach(() => vi.unstubAllGlobals())

describe('UsersPage', () => {
  it('загрузка: says it is loading', () => {
    server()
    page()
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('сбой: a failure is not an empty list, the chips and the button live on', async () => {
    const s = server({ 'GET /api/users': { status: 500, body: {} } })
    page()
    await screen.findByText('Список юзеров не загрузился')
    expect(screen.queryByText('Юзеров пока нет')).toBeNull()
    expect(screen.getByRole('button', { name: 'Создать' })).toBeTruthy()
    const before = s.sent.length
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }))
    expect(s.sent.length).toBeGreaterThan(before)
  })

  it('пусто: no users and nobody found are different words', async () => {
    server({ 'GET /api/users': { body: { users: [], total: 0 } } })
    page()
    await screen.findByText('Юзеров пока нет')
    await userEvent.click(screen.getByRole('button', { name: /Отключены/ }))
    await screen.findByText('Никого не нашли')
  })

  it('не проверено: status counts that did not arrive are not zero', async () => {
    server({ 'GET /api/dashboard/overview': { status: 500, body: {} } })
    page()
    await screen.findByText('kate_m')
    expect(within(screen.getByRole('button', { name: 'Действуют' })).queryByText('0')).toBeNull()
  })

  it('a status the answer leaves out is a 0, as the owner decided 10.11', async () => {
    server({ 'GET /api/dashboard/overview': { body: { ...OVERVIEW, users: { ...OVERVIEW.users, byStatus: { active: 1204 } } } } })
    page()
    await screen.findByText('kate_m')
    await within(screen.getByRole('button', { name: /Отключены/ })).findByText('0')
    expect(within(screen.getByRole('button', { name: /Действуют/ })).getByText(/^1\s204$/)).toBeTruthy()
  })

  it('shows the row as the frame does and sends what the server can narrow by', async () => {
    const s = server()
    page()
    await screen.findByText('kate_m')
    expect(screen.getByText('через 6 дн')).toBeTruthy()
    expect(screen.queryByText('78%')).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Колонки' }))
    await userEvent.click(screen.getByRole('switch', { name: '%' }))
    await userEvent.keyboard('{Escape}')
    expect(screen.getByText('78%')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: /Истекли/ }))
    await waitFor(() => expect(s.sent.some((r) => r.path.includes('status=expired'))).toBe(true))
    await userEvent.click(screen.getByRole('button', { name: 'Трафик' }))
    await waitFor(() => expect(s.sent.some((r) => r.path.includes('sort=traffic'))).toBe(true))
  })

  it('nothing stands by the name while there is no Telegram nick: the numeric id is not shown (owner 10.11)', async () => {
    server({ 'GET /api/users': { body: { users: [user({ telegramId: '734550012' })], total: 1 } } })
    page()
    await screen.findByText('kate_m')
    expect(screen.queryByText('734550012')).toBeNull()
  })

  it('the page size is words opening a popover, 25 by default, and the first page has no way back', async () => {
    const s = server()
    page()
    await screen.findByText('kate_m')
    await waitFor(() => expect(s.sent.some((r) => r.path.startsWith('/api/users?') && r.path.includes('limit=25'))).toBe(true))
    expect((screen.getByRole('button', { name: 'Предыдущая страница' }) as HTMLButtonElement).disabled).toBe(true)
    await userEvent.click(screen.getByRole('button', { name: 'На странице' }))
    await userEvent.click(screen.getByRole('menuitemradio', { name: /^50 на странице/ }))
    await waitFor(() => expect(s.sent.some((r) => r.path.includes('limit=50'))).toBe(true))
    expect(screen.getByRole('button', { name: 'На странице' }).textContent).toMatch(/50 на странице/)
  })

  it('the term filter: «Есть срок» from its own popover, the dates in day fields, and the box stays while you pick', async () => {
    const s = server()
    page()
    await screen.findByText('kate_m')
    await userEvent.click(screen.getByRole('button', { name: 'Фильтр: Срок' }))
    expect(screen.queryAllByRole('combobox')).toEqual([])
    await userEvent.click(screen.getByRole('button', { name: 'Есть срок' }))
    await userEvent.click(screen.getByRole('menuitemradio', { name: /Да/ }))
    await waitFor(() => expect(s.sent.some((r) => r.path.includes('hasExpiry=yes'))).toBe(true))
    expect(await screen.findByRole('group', { name: 'С даты' })).toBeTruthy()
    expect(screen.getByRole('group', { name: 'По дату' })).toBeTruthy()
    await userEvent.keyboard('{Escape}')
    expect(screen.queryByRole('group', { name: 'С даты' })).toBeNull()
  })

  it('reorders a column down one place and onto the last place, retaining it when reopened', async () => {
    server()
    page()
    await screen.findByText('kate_m')
    const open = screen.getByRole('button', { name: 'Колонки' })
    await userEvent.click(open)
    const handles = () => screen.getAllByRole('button', { name: /^Перетащить:/ })
    const source = handles()[2]!
    const drop = (target: HTMLElement) => {
      fireEvent.dragStart(source, { dataTransfer: { setData: vi.fn() } })
      fireEvent.drop(target)
      fireEvent.dragEnd(source)
    }
    drop(handles()[3]!)
    expect(handles()[3]).toBe(source)
    drop(handles().at(-1)!)
    expect(handles().at(-1)).toBe(source)
    const label = source.getAttribute('aria-label')
    await userEvent.keyboard('{Escape}')
    await userEvent.click(open)
    expect(handles().at(-1)?.getAttribute('aria-label')).toBe(label)
  })

  it('moves a visible column directly from its table header without a server write', async () => {
    const store = new Map<string, string>()
    const s = server()
    vi.stubGlobal('localStorage', { getItem: (key: string) => store.get(key) ?? null, setItem: (key: string, value: string) => store.set(key, value) })
    page()
    await screen.findByText('kate_m')
    const source = screen.getByRole('columnheader', { name: /Статус/ })
    const target = screen.getByRole('columnheader', { name: /Нода/ })
    fireEvent.dragStart(source, { dataTransfer: { effectAllowed: 'move', setData: vi.fn() } })
    fireEvent.drop(target, { dataTransfer: { effectAllowed: 'move' } })
    expect(s.sent.filter((request) => request.method === 'PUT')).toEqual([])
    const saved = JSON.parse(store.get('iceslab:user-columns:v3') ?? '{}') as { order?: string[] }
    expect(saved.order?.indexOf('status')).toBeLessThan(saved.order?.indexOf('lastNode') ?? -1)
  })

  it('saves the selected row density separately from column layout', async () => {
    const store = new Map<string, string>()
    vi.stubGlobal('localStorage', { getItem: (key: string) => store.get(key) ?? null, setItem: (key: string, value: string) => store.set(key, value) })
    server()
    page()
    await screen.findByText('kate_m')
    await userEvent.click(screen.getByRole('button', { name: 'Плотность строк' }))
    expect(JSON.parse(store.get('iceslab:user-density:v1') ?? 'null')).toBe('compact')
  })

  it('shows both active creation dates again when the filters reopen', async () => {
    server()
    page()
    await screen.findByText('kate_m')
    const filters = screen.getByRole('button', { name: 'Фильтры' })
    await userEvent.click(filters)
    const days = () => [
      screen.getByLabelText<HTMLInputElement>('Создан, с даты'),
      screen.getByLabelText<HTMLInputElement>('По дату'),
    ]
    fireEvent.change(days()[0]!, { target: { value: '2026-11-20' } })
    fireEvent.change(days()[1]!, { target: { value: '2026-11-28' } })
    await userEvent.keyboard('{Escape}')
    await userEvent.click(filters)
    expect(days().map(field => field.value)).toEqual(['2026-11-20', '2026-11-28'])
  })

  it('the columns window: «Юзер» is pinned left by default, its switch is locked with the reason, «Открепить» unpins', async () => {
    server()
    page()
    await screen.findByText('kate_m')
    await userEvent.click(screen.getByRole('button', { name: 'Колонки' }))
    const user = screen.getByRole('switch', { name: 'Юзер' }) as HTMLInputElement
    expect(user.disabled).toBe(true)
    expect(user.getAttribute('aria-description')).toBe('Колонку «Юзер» скрыть нельзя')
    const pin = screen.getAllByRole('button', { pressed: true }).find((b) => /Юзер/.test(b.getAttribute('aria-label') ?? ''))
    expect(pin).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Открепить' }))
    expect(screen.getAllByRole('button', { pressed: true }).filter((b) => /Юзер/.test(b.getAttribute('aria-label') ?? ''))).toEqual([])
  })

  it('the status and limit filters pick from a popover, not a native select', async () => {
    const s = server()
    page()
    await screen.findByText('kate_m')
    expect(within(screen.getAllByRole('rowgroup')[0] as HTMLElement).queryAllByRole('combobox')).toEqual([])
    await userEvent.click(screen.getByRole('button', { name: 'Фильтр по статусу' }))
    await userEvent.click(screen.getByRole('menuitemradio', { name: /Отключ/ }))
    await waitFor(() => expect(s.sent.some((r) => r.path.includes('status=disabled'))).toBe(true))
    expect(screen.queryByRole('menu', { name: 'Фильтр по статусу' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Фильтр: Лимит' }))
    expect(screen.getByRole('menuitemradio', { name: /Все/ }).getAttribute('aria-checked')).toBe('true')
  })

  it('disabling asks first, amber, then sends only the status', async () => {
    const s = server({ 'PUT /api/users/u1': { body: user({ status: 'disabled' }) } })
    page()
    await openMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Отключить' }))
    expect(s.writes()).toEqual([])
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toMatch(/Включить обратно можно/)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Отключить' }))
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/users/u1', body: { status: 'disabled' } }]))
  })

  it('every dangerous item asks before it sends', async () => {
    const s = server()
    page()
    for (const [item, title] of [
      ['Сбросить трафик', /Сбросить трафик kate_m/],
      ['Перевыпустить ссылку', /Перевыпустить ссылку kate_m/],
      ['Отозвать ссылку', /Отозвать ссылку kate_m/],
      ['Удалить', /Удалить юзера kate_m/],
    ] as const) {
      await openMenu()
      await userEvent.click(screen.getByRole('menuitem', { name: item }))
      const dialog = await screen.findByRole('dialog')
      expect(dialog.textContent).toMatch(title)
      await userEvent.click(within(dialog).getByRole('button', { name: 'Отмена' }))
    }
    expect(s.writes()).toEqual([])
  })

  it.each(['rotate-subscription', 'reissue-credentials'])('lost reply to %s requires a user read, even after close', async (operation) => {
    let reads = 0
    let changed = false
    const current = () => user({ subscriptionToken: changed ? 'second_12345' : 'initial_12345' })
    const s = server({
      'GET /api/users': () => ({ body: { users: [current()], total: 1 } }),
      'GET /api/users/u1': () => {
        reads++
        if (reads === 1) return { status: 503 }
        if (reads === 2) return { body: user({ id: 'u2' }) }
        return { body: current() }
      },
      [`POST /api/users/u1/${operation}`]: () => {
        changed = true
        throw new TypeError('lost reply')
      },
    })
    page()
    const rotate = operation === 'rotate-subscription'
    if (!rotate) await userEvent.click(await screen.findByText('kate_m'))
    async function open() {
      if (rotate) {
        await openMenu()
        await userEvent.click(screen.getByRole('menuitem', { name: 'Перевыпустить ссылку' }))
      } else {
        await userEvent.click(screen.getByRole('button', { name: 'Перевыпустить' }))
      }
      return within(screen.getAllByRole('dialog').at(-1)!)
    }
    const dialog = await open()
    const confirm = dialog.getByRole('button', { name: 'Перевыпустить' })
    act(() => { confirm.click(); confirm.click() })
    expect((await dialog.findByRole('alert')).textContent).toContain('Результат неизвестен')
    expect(s.writes()).toHaveLength(1)
    expect(reads).toBe(0)
    await userEvent.click(dialog.getByRole('button', { name: 'Отмена' }))
    const again = await open()
    expect(again.queryByRole('button', { name: 'Перевыпустить' })).toBeNull()
    for (const attempt of [1, 2]) {
      await userEvent.click(again.getByRole('button', { name: 'Проверить результат' }))
      await again.findByText(/Не удалось проверить/)
      expect(reads).toBe(attempt)
      expect(s.writes()).toHaveLength(1)
    }
    await userEvent.click(again.getByRole('button', { name: 'Проверить результат' }))
    await waitFor(() => expect(screen.queryAllByRole('dialog')).toHaveLength(rotate ? 0 : 1))
    expect(reads).toBe(3)
    expect(s.writes()).toEqual([{ method: 'POST', path: `/api/users/u1/${operation}`, body: undefined }])
    expect(screen.queryByText(/новая ссылка выпущена|ключи выпущены/)).toBeNull()
    if (rotate) await userEvent.click(screen.getByText('kate_m'))
    await screen.findByText(/second_12345/)
  })

  it('a link reissue does not promise dead configs (F-18)', async () => {
    server()
    page()
    await openMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Перевыпустить ссылку' }))
    expect((await screen.findByRole('dialog')).textContent).toMatch(/импортированные конфиги продолжат работать/)
  })

  it('a user without a term cannot be extended, and says why', async () => {
    server({ 'GET /api/users': { body: { users: [user({ expireAt: null })], total: 1 } } })
    page()
    await openMenu()
    const item = screen.getByRole('menuitem', { name: /Продлить/ }) as HTMLButtonElement
    expect(item.disabled).toBe(true)
    expect(item.textContent).toMatch(/нет срока/)
  })

  it('a disabled user is switched on without a window', async () => {
    const s = server({ 'GET /api/users': { body: { users: [user({ status: 'disabled' })], total: 1 } }, 'PUT /api/users/u1': { body: user() } })
    page()
    await openMenu()
    await userEvent.click(screen.getByRole('menuitem', { name: 'Включить' }))
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/users/u1', body: { status: 'active' } }]))
  })

  it('bulk disable reports failures by name and keeps them selected', async () => {
    const s = server({
      'GET /api/users': { body: { users: [user(), user({ id: 'u2', username: 'mira_s' })], total: 2 } },
      'POST /api/users/bulk': { body: { requested: 2, succeeded: 1, ok: ['u1'], failed: [{ userId: 'u2', error: 'gone' }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('checkbox', { name: 'Выбрать всех на странице' }))
    await userEvent.click(screen.getByRole('button', { name: 'Отключить' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Отключить' }))
    await screen.findByText(/Не вышло у 1: mira_s: gone/)
    expect(s.writes()[0]?.body).toEqual({ userIds: ['u1', 'u2'], action: 'disable' })
    expect(screen.getByText('Выбрано: 1')).toBeTruthy()
  })

  it('bulk delete lists exactly the selected users and cancellation sends nothing', async () => {
    const s = server({
      'GET /api/users': { body: { users: [user(), user({ id: 'u2', username: 'mira_s' })], total: 2 } },
    })
    page()
    await screen.findByText('mira_s')
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать kate_m' }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать mira_s' }))
    expect(screen.getByText('Выбрано: 2')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Удалить' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toMatch(/kate_m/)
    expect(dialog.textContent).toMatch(/mira_s/)
    await userEvent.click(within(dialog).getByRole('button', { name: 'Отмена' }))
    expect(s.writes()).toEqual([])
    expect(screen.getByText('Выбрано: 2')).toBeTruthy()
  })

  it('bulk delete sends the штатный bulk POST only for the selected user', async () => {
    const s = server({
      'GET /api/users': { body: { users: [user(), user({ id: 'u2', username: 'mira_s' })], total: 2 } },
      'POST /api/users/bulk': { body: { requested: 1, succeeded: 1, ok: ['u1'], failed: [] } },
    })
    page()
    await screen.findByText('mira_s')
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать kate_m' }))
    await userEvent.click(screen.getByRole('button', { name: 'Удалить' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Удалить' }))
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'POST', path: '/api/users/bulk', body: { userIds: ['u1'], action: 'delete' } }]))
  })

  it('bulk delete keeps a failed user selected and allows a retry', async () => {
    let retry = false
    const s = server({
      'GET /api/users': { body: { users: [user(), user({ id: 'u2', username: 'mira_s' })], total: 2 } },
      'POST /api/users/bulk': () => retry
        ? { body: { requested: 1, succeeded: 1, ok: ['u2'], failed: [] } }
        : { body: { requested: 2, succeeded: 1, ok: ['u1'], failed: [{ userId: 'u2', error: 'temporary failure' }] } },
    })
    page()
    await screen.findByText('mira_s')
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать всех на странице' }))
    await userEvent.click(screen.getByRole('button', { name: 'Удалить' }))
    let dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Удалить' }))
    await waitFor(() => expect(s.writes().filter((r) => r.method === 'POST')).toHaveLength(1))
    expect(s.writes()[0]?.body).toEqual({ userIds: ['u1', 'u2'], action: 'delete' })
    expect(screen.getByText('Выбрано: 1')).toBeTruthy()
    expect((screen.getByRole('checkbox', { name: 'Выбрать mira_s' }) as HTMLInputElement).checked).toBe(true)

    retry = true
    await userEvent.click(screen.getByRole('button', { name: 'Удалить' }))
    dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Удалить' }))
    await waitFor(() => expect(s.writes().filter((r) => r.method === 'POST')).toHaveLength(2))
    expect(s.writes().at(-1)?.body).toEqual({ userIds: ['u2'], action: 'delete' })
    expect(screen.queryByText('Выбрано: 1')).toBeNull()
  })

  it('bulk delete clears the selection only after every bulk result succeeds', async () => {
    const s = server({
      'GET /api/users': { body: { users: [user(), user({ id: 'u2', username: 'mira_s' })], total: 2 } },
      'POST /api/users/bulk': { body: { requested: 2, succeeded: 2, ok: ['u1', 'u2'], failed: [] } },
    })
    page()
    await screen.findByText('mira_s')
    await userEvent.click(screen.getByRole('checkbox', { name: 'Выбрать всех на странице' }))
    await userEvent.click(screen.getByRole('button', { name: 'Удалить' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Удалить' }))
    await waitFor(() => expect(s.writes().filter((r) => r.method === 'POST')).toHaveLength(1))
    expect(s.writes().at(-1)?.body).toEqual({ userIds: ['u1', 'u2'], action: 'delete' })
    expect(screen.queryByText('Выбрано: 2')).toBeNull()
  })

  it('the user window opens by the row, an untouched save is closed', async () => {
    const s = server()
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    expect((within(dialog).getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
    await within(dialog).findByText('proxy-all, умолчание панели')
  })

  it('exports only after a fresh read of the same active owner, address and credential', async () => {
    const original = user({ subscriptionToken: 'synthetic_123' })
    let latest: object = original
    let origin = 'https://next.example.test'
    const s = server({
      'GET /api/auth/status': () => ({ body: { panel: { publicUrl: origin, subscriptionPathPrefix: '/profiles' } } }),
      'GET /api/users': { body: { users: [original], total: 1 } },
      'GET /api/users/u1': () => ({ body: latest }),
    })
    const save = vi.spyOn(cards, 'downloadSubscriptionCard').mockImplementation(() => undefined)
    try {
      page()
      await userEvent.click(await screen.findByText('kate_m'))
      const dialog = within(await screen.findByRole('dialog'))
      await userEvent.click(await dialog.findByRole('button', { name: 'Подготовить карточку перехода' }))
      const button = dialog.getByRole('button', { name: 'Проверить и скачать' }) as HTMLButtonElement
      expect(button.disabled).toBe(true)
      expect(s.sent.filter((r) => r.path === '/api/users/u1')).toHaveLength(0)
      fireEvent.change(dialog.getByLabelText('Дата отключения прежнего адреса'), { target: { value: '2027-01-15' } })
      for (const change of [{ id: 'u2' }, { username: 'other' }, { subscriptionToken: 'rotated_12345' }, { subRevokedAt: iso(-1) }, { status: 'disabled' }, { expireAt: iso(-1) }, { trafficUsedBytes: 50 * GiB }]) {
        latest = { ...original, ...change }
        await userEvent.click(button)
        await dialog.findByText(/Не удалось подтвердить адрес/)
        expect(save).not.toHaveBeenCalled()
      }
      latest = original
      origin = 'https://other.example.test'
      await userEvent.click(button)
      await dialog.findByText(/Не удалось подтвердить адрес/)
      expect(save).not.toHaveBeenCalled()
      origin = 'https://next.example.test'
      await userEvent.click(button)
      await waitFor(() => expect(save).toHaveBeenCalledTimes(1))
      expect(s.sent.filter((r) => r.path === '/api/users/u1')).toHaveLength(9)
      expect(save.mock.calls[0]?.[0]).toBe(cards.subscriptionCard(origin + '/profiles/synthetic_123', '2027-01-15', 'ru'))
      expect(s.writes()).toEqual([])
    } finally {
      save.mockRestore()
    }
  })

  it('shows the requested QR for the exact link and selected protocol, but never for a revoked link', async () => {
    server({ 'GET /api/users/u1/endpoints': { body: { endpoints: [{ protocol: 'xray', label: 'xray', nodeId: 'n1', host: 'node.test', port: 443, uri: 'xray://synthetic' }] } } })
    const rendered = page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: 'Показать QR-код' }))
    const qr = within(dialog).getByRole('img', { name: 'QR-код подписки' })
    expect(qr.innerHTML).toContain(qrSvg('https://panel.test/sub/tok').path)
    expect(within(dialog).queryByRole('button', { name: 'Открыть как клиент' })).not.toBeNull()
    expect(within(dialog).getAllByRole('button', { name: 'Отозвать' })).toHaveLength(2)
    await userEvent.selectOptions(within(dialog).getByRole('combobox', { name: 'Что отдаёт ссылка' }), 'xray')
    expect(within(dialog).queryByRole('img', { name: 'QR-код подписки' })).toBeNull()
    await userEvent.click(within(dialog).getByRole('button', { name: 'Показать QR-код' }))
    expect(within(dialog).getByRole('img', { name: 'QR-код подписки' }).innerHTML).toContain(qrSvg('https://panel.test/sub/tok?protocols=xray').path)

    rendered.unmount()
    server({ 'GET /api/users': { body: { users: [user({ subRevokedAt: iso(-1) })], total: 1 } } })
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    const revoked = await screen.findByRole('dialog')
    expect(within(revoked).queryByRole('button', { name: 'Показать QR-код' })).toBeNull()
    expect(within(revoked).queryByRole('img', { name: 'QR-код подписки' })).toBeNull()
    expect(within(revoked).queryByRole('button', { name: 'Подготовить карточку перехода' })).toBeNull()
  })

  it('refreshes the copied subscription address after the effective public domain changes', async () => {
    let host = 'old.example.test'
    const s = server({ 'GET /api/auth/status': () => ({ body: { panel: { publicUrl: `https://${host}`, subscriptionPathPrefix: '/sub' } } }) })
    const { client } = page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText('https://old.example.test/sub/tok')

    host = 'new.example.test'
    await act(() => client.invalidateQueries({ queryKey: ['auth', 'status', 'panel'] }))
    await within(dialog).findByText('https://new.example.test/sub/tok')
    expect(s.sent.filter((request) => request.path === '/api/auth/status')).toHaveLength(2)
  })

  it('a fraction of a GB is refused at the field, the server takes whole GB only (Bk-119)', async () => {
    server()
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    fireEvent.change(within(dialog).getByLabelText('Лимит трафика'), { target: { value: '1,5' } })
    await within(dialog).findByText('Введите целое число от 1 до 8 589 934 591 ГБ')
    expect((within(dialog).getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('a save sends only what changed, a taken field stands at the field', async () => {
    const s = server({ 'PUT /api/users/u1': { body: user() } })
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    fireEvent.change(within(dialog).getByLabelText('Тег'), { target: { value: 'vip' } })
    await userEvent.click(within(dialog).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/users/u1', body: { tag: 'vip' } }]))
  })

  it('a user in a narrowed squad and a wide one is told the narrowing does not apply', async () => {
    server({
      'GET /api/users': { body: { users: [user({ groupIds: ['n', 'w', ALL_SQUAD_ID] })], total: 1 } },
      'GET /api/squads': { body: { squads: [squad(ALL_SQUAD_ID, 'All', [], ['p']), squad('n', 'premium', ['h'], ['p']), squad('w', 'wide', [], ['p'])] } },
    })
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    await within(await screen.findByRole('dialog')).findByText(/Сужение на этого юзера не действует.*wide/)
  })

  it('confirms that clearing all memberships assigns All and lifts the old narrowing', async () => {
    const s = server({
      'GET /api/users': { body: { users: [user({ groupIds: ['n'] })], total: 1 } },
      'GET /api/squads': { body: { squads: [squad(ALL_SQUAD_ID, 'All', [], ['p']), squad('n', 'premium', ['h'], ['p'])] } },
      'PUT /api/users/u1': { body: user({ groupIds: [] }) },
    })
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /Сквады/ })).toBeTruthy())
    await userEvent.click(within(dialog).getByRole('button', { name: /Сквады, premium/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Снять все' }))
    await userEvent.keyboard('{Escape}')
    const save = await waitFor(() => {
      expect(screen.queryByRole('button', { name: 'Снять все' })).toBeNull()
      const button = within(dialog).getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement
      expect(button.disabled).toBe(false)
      return button
    })
    await userEvent.click(save)
    const confirm = (await screen.findAllByRole('dialog')).at(-1) as HTMLElement
    expect(confirm.textContent).toMatch(/сервер назначит All.*прежнее сужение.*premium/i)
    expect(s.writes()).toEqual([])
    await userEvent.click(within(confirm).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect(s.writes()[0]?.body).toEqual({ groupIds: [] })
  })

  it('an old preset can only be cleared, and clearing sends both nulls', async () => {
    const s = server({
      'GET /api/users': { body: { users: [user({ customRoutingPresetId: 'c' })], total: 1 } },
      'PUT /api/users/u1': { body: user() },
    })
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(await within(dialog).findByRole('button', { name: 'Снять' }))
    await waitFor(() => expect(s.writes()[0]?.body).toEqual({ routingPreset: null, customRoutingPresetId: null }))
  })

  it('a failed block stays in its place, the rest of the window works', async () => {
    server({ 'GET /api/users/u1/hwid-devices': { status: 500, body: {} } })
    page()
    await userEvent.click(await screen.findByText('kate_m'))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText(/Список устройств не загрузился/)
    expect(within(dialog).getByText('Подписка')).toBeTruthy()
  })

  it('a new user: the right side guesses the configs from the squad, says it is a guess, and a narrowed squad narrows it', async () => {
    server({
      'GET /api/squads': { body: { squads: [squad(ALL_SQUAD_ID, 'All', [], ['p']), squad('n', 'premium', ['h-de'], ['p'])] } },
      'GET /api/nodes': { body: { nodes: [{ id: 'de', name: 'de-01', address: '1.1.1.1', status: 'online', countryCode: 'de', lastStatusChange: null, lastStatusMessage: null }, { id: 'nl', name: 'nl-01', address: '2.2.2.2', status: 'online', countryCode: 'nl', lastStatusChange: null, lastStatusMessage: null }], total: 2 } },
      'GET /api/profiles': { body: { profiles: [{ id: 'p', name: 'vless', protocol: 'xray' }] } },
      'GET /api/bindings': { body: { bindings: [{ id: 'b-de', profileId: 'p', nodeId: 'de', port: 443, enabled: true }, { id: 'b-nl', profileId: 'p', nodeId: 'nl', port: 8443, enabled: true }] } },
      'GET /api/hosts': { body: { hosts: [{ id: 'h-de', bindingId: 'b-de' }, { id: 'h-nl', bindingId: 'b-nl' }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText('nl-01')
    expect(within(dialog).getByText(/из 2 онлайн/)).toBeTruthy()
    expect(within(dialog).getByText('de-01')).toBeTruthy()
    expect(within(dialog).getByText(/Точный список появится после сохранения/)).toBeTruthy()
  })

  it('a new user: clearing the last squad estimates server-assigned All and explains the fallback', async () => {
    server({
      'GET /api/squads': { body: { squads: [squad(ALL_SQUAD_ID, 'All', [], ['p'])] } },
      'GET /api/nodes': { body: { nodes: [{ id: 'de', name: 'de-01', address: '1.1.1.1', status: 'online', countryCode: 'de', lastStatusChange: null, lastStatusMessage: null }], total: 1 } },
      'GET /api/profiles': { body: { profiles: [{ id: 'p', name: 'vless', protocol: 'xray' }] } },
      'GET /api/bindings': { body: { bindings: [{ id: 'b-de', profileId: 'p', nodeId: 'de', port: 443, enabled: true }] } },
      'GET /api/hosts': { body: { hosts: [{ id: 'h-de', bindingId: 'b-de' }] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText('de-01')
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /Сквады/ })).toBeTruthy())
    await userEvent.click(within(dialog).getByRole('button', { name: /Сквады/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Снять все' }))
    await userEvent.keyboard('{Escape}')
    expect(within(dialog).getByText(/сервер назначит All/i)).toBeTruthy()
    expect(within(dialog).getByText('de-01')).toBeTruthy()
    expect(within(dialog).getByText(/При сохранении сервер назначит All/i)).toBeTruthy()
  })

  it('a new user keeps the assignable All choice when the squad catalog omits it and marks the estimate unknown', async () => {
    server({
      'GET /api/squads': { body: { squads: [] } },
      'GET /api/profiles': { body: { profiles: [] } },
      'GET /api/bindings': { body: { bindings: [] } },
      'GET /api/hosts': { body: { hosts: [] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /Сквады/ })).toBeTruthy())
    expect(within(dialog).getByRole('button', { name: 'Сквады, All' })).toBeTruthy()
    await within(dialog).findByText(/системный сквад не пришёл/i)
    expect(within(dialog).queryByText(/конфигов не выходит/i)).toBeNull()
  })

  it('a new user: an estimate failure after clearing squads never says that All has no configs', async () => {
    server({
      'GET /api/profiles': { status: 500, body: {} },
      'GET /api/bindings': { body: { bindings: [] } },
      'GET /api/hosts': { body: { hosts: [] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    await waitFor(() => expect(within(dialog).getByRole('button', { name: /Сквады/ })).toBeTruthy())
    await userEvent.click(within(dialog).getByRole('button', { name: /Сквады/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Снять все' }))
    await userEvent.keyboard('{Escape}')
    await within(dialog).findByText(/Прикидка не посчиталась/)
    expect(within(dialog).getByText(/При сохранении сервер назначит All/i)).toBeTruthy()
    expect(within(dialog).queryByText(/конфигов не выходит/)).toBeNull()
  })

  it('a new user: a list the estimate needs did not come, said instead of «no configs»', async () => {
    server({ 'GET /api/profiles': { status: 500, body: {} }, 'GET /api/bindings': { body: { bindings: [] } }, 'GET /api/hosts': { body: { hosts: [] } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    await within(dialog).findByText(/Прикидка не посчиталась/, {}, { timeout: 8000 })
    expect(within(dialog).queryByText(/конфигов не выходит/)).toBeNull()
  })

  it('a new user: the current values save as a preset in this browser and get picked', async () => {
    const store = new Map<string, string>()
    vi.stubGlobal('localStorage', { getItem: (k: string) => store.get(k) ?? null, setItem: (k: string, v: string) => store.set(k, v) })
    const s = server({ 'GET /api/profiles': { body: { profiles: [] } }, 'GET /api/bindings': { body: { bindings: [] } }, 'GET /api/hosts': { body: { hosts: [] } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    await userEvent.selectOptions(within(dialog).getByLabelText('Пресет'), 'save-current')
    const ask = (await screen.findAllByRole('dialog')).at(-1) as HTMLElement
    expect(ask.textContent).toMatch(/Сохранится: 50 ГБ, 30 дн, сброс каждый месяц/)
    fireEvent.change(within(ask).getByLabelText('Название пресета'), { target: { value: 'family' } })
    await userEvent.click(within(ask).getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))
    const stored = JSON.parse(store.get('iceslab:user-presets') ?? '[]') as { name: string; trafficGb: number; expireDays: number; strategy: string }[]
    expect(stored.at(-1)).toMatchObject({ name: 'family', trafficGb: 50, expireDays: 30, strategy: 'month' })
    expect((within(dialog).getByLabelText('Пресет') as HTMLSelectElement).selectedOptions[0]?.textContent).toMatch(/^family/)
    expect(s.writes()).toEqual([])
  })

  it('a new user: bad name closes the button, a taken name stands at the field', async () => {
    const s = server({ 'POST /api/users': { status: 409, body: { error: 'USERNAME_TAKEN', message: 'taken', field: 'username' } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    const create = within(dialog).getByRole('button', { name: 'Создать' }) as HTMLButtonElement
    expect(create.disabled).toBe(true)
    fireEvent.change(within(dialog).getByRole('textbox', { name: /^Имя/ }), { target: { value: 'new_user' } })
    await waitFor(() => expect(create.disabled).toBe(false))
    await userEvent.click(create)
    await within(dialog).findByText('Такое имя уже есть')
    const sent = s.writes()[0]?.body as { username: string; trafficLimitGb: number; expireAt: string }
    expect(sent.username).toBe('new_user')
    expect(sent.trafficLimitGb).toBe(50)
    expect(Date.parse(sent.expireAt)).toBe(NOW + 30 * 86_400_000)
  })

  it('a new user: an empty required name is announced at its field', async () => {
    server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByRole('textbox', { name: /^Имя/ }).getAttribute('aria-required')).toBe('true')
    expect(within(dialog).getByText('Обязательно')).toBeTruthy()
  })
})
