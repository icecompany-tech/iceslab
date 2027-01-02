// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import CascadeFormPage from '@/contours/cascades/screens/CascadeFormPage'
import { DICT } from '@/contours/cascades/dict'
import { renderApp, stubServer } from '@/test/app'

const node = (id: string, name: string, over: object = {}) => ({ id, name, address: `${id}:1337`, protocol: 'xray', countryCode: 'DE', status: 'online', lastStatusChange: null, intendedEngines: ['xray'], coreVersion: '26.3.27', ...over })
const cascade = (over: object = {}) => ({
  id: 'c1',
  name: 'a4-test',
  enabled: true,
  mode: 'chain',
  hideHopsFromSub: true,
  autoProfile: false,
  hops: [],
  positions: [{ position: 0, nodeIds: ['n1'], entryProtocol: 'xray', linkProtocol: 'vless', linkParams: null }],
  directions: [{ id: 'd1', tag: 1, countryCode: 'SE', nodeIds: ['n2'], outboundId: null, linkProtocol: null, linkParams: null, linkPort: 24000 }],
  nextDirectionTag: 2,
  entryPolicy: null,
  tunnels: [],
  createdAt: '2026-11-01T00:00:00Z',
  updatedAt: '2026-11-01T00:00:00Z',
  ...over,
})

const server = (over: Parameters<typeof stubServer>[0] = {}) =>
  stubServer({
    'GET /api/cascades': { body: { cascades: [cascade()], fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'] } },
    'GET /api/nodes': { body: { nodes: [node('n1', 'de-01'), node('n2', 'se-01'), node('n3', 'fi-01', { status: 'unknown' })], total: 3 } },
    'GET /api/named-outbounds': { body: { outbounds: [] } },
    'GET /api/route-policies': { body: { policies: [] } },
    'GET /api/profiles': { body: { profiles: [] } },
    'GET /api/bindings': { body: { bindings: [] } },
    'GET /api/squads': { body: { squads: [] } },
    'GET /api/cascades/c1/status': { body: { done: true, broken: null, hops: [{ nodeId: 'n1', name: 'de-01', applied: true, online: true }] } },
    ...over,
  })

const page = (route = '/cascades/c1') =>
  renderApp(
    <Routes>
      <Route path="/cascades/new" element={<CascadeFormPage />} />
      <Route path="/cascades/:id" element={<CascadeFormPage />} />
      <Route path="/cascades" element={<div>list</div>} />
    </Routes>,
    { route },
  )

const saveLive = () => screen.findByRole('button', { name: 'Сохранить и разослать' }) as Promise<HTMLButtonElement>
const countryButtons = () => screen.getAllByRole('button', { name: /Страна/ })

async function pickCountry(index: number, code: string) {
  await userEvent.click(countryButtons()[index]!)
  await userEvent.type(screen.getByRole('searchbox'), code)
  await userEvent.click(within(screen.getByRole('listbox')).getByRole('option', { name: new RegExp(`\\b${code}$`) }))
}

afterEach(() => vi.unstubAllGlobals())
vi.setConfig({ testTimeout: 20_000 })

describe('CascadeFormPage', () => {
  it('groups identical installed core versions and keeps the node selectable', async () => {
    const cores = [
      { engine: 'xray', version: '26.3.27' }, { engine: 'xray', version: '26.3.27' },
      { engine: 'xray', version: '26.4.1' }, { engine: 'xray', version: '26.3.27', installed: false },
      ...Array.from({ length: 6 }, () => ({ engine: 'singbox', version: '1.13.14' })),
    ]
    const paris = node('fr', 'aeza-pars-01', { countryCode: 'FR', cores: { cores } })
    server({ 'GET /api/nodes': { body: { nodes: [paris], total: 1 } } })
    page('/cascades/new')
    await userEvent.click(await screen.findByRole('button', { name: /^Вход/ }))
    expect(screen.getByText('xray 26.3.27 ×2')).toBeTruthy()
    expect(screen.getByText('xray 26.4.1')).toBeTruthy()
    expect(screen.getByText('singbox 1.13.14 ×6')).toBeTruthy()
    await userEvent.click(screen.getByRole('checkbox', { name: paris.name }))
    expect(within(screen.getByRole('figure')).getByText(paris.name)).toBeTruthy()
  })

  it('загрузка', () => {
    server()
    page()
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем каскады/)
  })

  it('сбой: the cascade list and the node list each say so', async () => {
    server({ 'GET /api/nodes': { status: 500, body: {} } })
    page()
    await screen.findByText('Список нод не загрузился', {}, { timeout: 8000 })
  })

  it('пусто: a cascade gone from the list says so, not an empty form', async () => {
    server({ 'GET /api/cascades': { body: { cascades: [], fields: [] } } })
    page()
    await screen.findByText('Такого каскада больше нет')
  })

  it('не проверено: a node with no report stays unverified on the scheme', async () => {
    server({ 'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', { status: 'unknown' }), node('n2', 'se-01')], total: 2 } } })
    page()
    await screen.findByText('не проверена')
  })

  it('untouched form sends nothing, a rename sends only the name', async () => {
    const s = server({ 'PUT /api/cascades/c1': { body: cascade({ name: 'a5' }) } })
    page()
    const save = await saveLive()
    expect(save.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'a5' } })
    await waitFor(() => expect(save.disabled).toBe(false))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/cascades/c1', body: { name: 'a5' } }]))
    await waitFor(() => expect(save.disabled).toBe(true))
  })

  it('keeps a dirty draft when a newer cascade composition arrives', async () => {
    server()
    const rendered = page()
    const name = await screen.findByLabelText(/Имя/) as HTMLInputElement
    fireEvent.change(name, { target: { value: 'local-draft' } })
    await waitFor(() => expect(name.value).toBe('local-draft'))
    rendered.client.setQueryData(['cascades'], {
      cascades: [cascade({ name: 'remote-change', updatedAt: '2026-11-07T00:00:00Z', positions: [{ position: 0, nodeIds: ['n3'], entryProtocol: 'xray', linkProtocol: 'vless', linkParams: null }] })],
      fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'],
    })
    await waitFor(() => expect(name.value).toBe('local-draft'))
    expect(screen.getByText(/Каскад изменился на сервере/)).toBeTruthy()
    expect((await saveLive()).disabled).toBe(true)
    expect(screen.getByText('remote-change')).toBeTruthy()
  })

  it('ignores a delayed PUT response after a newer background composition', async () => {
    const old = cascade()
    const remote = cascade({ name: 'remote-change', updatedAt: '2026-11-07T00:00:00Z', positions: [{ position: 0, nodeIds: ['n3'], entryProtocol: 'xray', linkProtocol: 'vless', linkParams: null }] })
    let remoteVisible = false
    server({
      'GET /api/cascades': () => ({ body: { cascades: [remoteVisible ? remote : old], fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'] } }),
    })
    let resolvePut: ((response: Response) => void) | undefined
    const baseFetch = globalThis.fetch
    vi.stubGlobal('fetch', vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(String(input), 'http://panel.test')
      if (url.pathname === '/api/cascades/c1' && (init?.method ?? 'GET') === 'PUT') {
        return new Promise<Response>((resolve) => { resolvePut = resolve })
      }
      return baseFetch(input, init)
    }))
    const rendered = page()
    const name = await screen.findByLabelText(/Имя/) as HTMLInputElement
    fireEvent.change(name, { target: { value: 'local-draft' } })
    await userEvent.click(await saveLive())
    await waitFor(() => expect(resolvePut).toBeTypeOf('function'))
    remoteVisible = true
    rendered.client.setQueryData(['cascades'], { cascades: [remote], fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'] })
    await screen.findByText('remote-change')
    resolvePut!(new Response(JSON.stringify(old), { status: 200, headers: { 'content-type': 'application/json' } }))
    await waitFor(() => expect(rendered.client.isMutating()).toBe(0))
    await screen.findByText(/Каскад изменился на сервере/)
    expect((screen.getByLabelText(/Имя/) as HTMLInputElement).value).toBe('local-draft')
    expect((await saveLive()).disabled).toBe(true)
  })

  it('shows GRE beside Direct/AWG without offering an unsupported save', async () => {
    server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Связь между нодами/ }))
    const gre = screen.getByRole('radio', { name: 'через GRE' }) as HTMLButtonElement
    expect(gre.disabled).toBe(true)
    expect(gre.title).toMatch(/greTunnelV1.*greApplyV1/i)
    expect(screen.getByText(/GRE сам по себе не шифрует трафик/)).toBeTruthy()
    expect((screen.getByRole('radio', { name: 'напрямую' }) as HTMLButtonElement).disabled).toBe(false)
    expect((screen.getByRole('radio', { name: 'внутри AmneziaWG' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('keeps the GRE warning explicit in both locales', () => {
    for (const warning of [DICT.ru.underlayGreWarning, DICT.en.underlayGreWarning]) {
      expect(warning).toMatch(/encrypt|шифрует/i)
      expect(warning).toMatch(/authenticat|аутентифиц/i)
      expect(warning).toMatch(/proxy|прокс/i)
      expect(warning).toMatch(/(native TCP\/UDP\/ICMP|Нативная передача TCP\/UDP\/ICMP).*(недоступн|not available)/i)
      expect(warning).toMatch(/VLESS/i)
      expect(warning).toMatch(/automatic|автоматическ/i)
    }
  })

  it('enables GRE when the server admits both ends, while MTU stays explicit', async () => {
    const cores = { greTunnelV1: true, greApplyV1: true, observedAt: '2026-12-18T00:00:00Z', cores: [] }
    server({
      'GET /api/cascades': { body: { cascades: [cascade({ positions: [{ position: 0, nodeIds: ['n1'], entryProtocol: 'xray', linkProtocol: 'shadowsocks', linkParams: null }] })], fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'] } },
      'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', { cores }), node('n2', 'se-01', { cores })], total: 2 } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Связь между нодами/ }))
    await userEvent.selectOptions(screen.getAllByLabelText('Связь')[0]!, 'shadowsocks')
    expect((screen.getAllByLabelText('Связь')[0] as HTMLSelectElement).value).toBe('shadowsocks')
    const gre = screen.getByRole('radio', { name: 'через GRE' }) as HTMLButtonElement
    expect(gre.disabled).toBe(false)
    expect(gre.title).toBe('')
    expect(screen.getByText(/MTU IPv4 GRE: 1400/)).toBeTruthy()
  })

  it.each(['vless', 'shadowsocks', 'hy2', 'tuic'])('admits GRE for %s only with the multi-protocol capability', async (protocol) => {
    const cores = { greTunnelV1: true, greApplyV1: true, greMultiProtocolV1: true, observedAt: '2026-12-18T00:00:00Z', cores: [] }
    server({
      'GET /api/cascades': { body: { cascades: [cascade({ positions: [{ position: 0, nodeIds: ['n1'], entryProtocol: 'xray', linkProtocol: protocol, linkParams: null }] })], fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'] } },
      'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', { cores }), node('n2', 'se-01', { cores })], total: 2 } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Связь между нодами/ }))
    await userEvent.selectOptions(screen.getAllByLabelText('Связь')[0]!, protocol)
    expect((screen.getByRole('radio', { name: 'через GRE' }) as HTMLButtonElement).disabled).toBe(false)
    expect(screen.getByText(/VLESS только с TLS|VLESS only with TLS/)).toBeTruthy()
  })

  it('blocks GRE for a pair inside a larger cascade graph', async () => {
    const cores = { greTunnelV1: true, greApplyV1: true, observedAt: '2026-12-18T00:00:00Z', cores: [] }
    server({
      'GET /api/cascades': {
        body: {
          cascades: [cascade({
            positions: [
              { position: 0, nodeIds: ['n1'], entryProtocol: 'xray', linkProtocol: 'shadowsocks', linkParams: null },
              { position: 1, nodeIds: ['n2'], entryProtocol: null, linkProtocol: 'shadowsocks', linkParams: null },
            ],
            directions: [{ id: 'd1', tag: 1, countryCode: 'FI', nodeIds: ['n3'], outboundId: null, linkProtocol: null, linkParams: null, linkPort: 24001 }],
          })],
          fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'],
        },
      },
      'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', { cores }), node('n2', 'se-01', { cores }), node('n3', 'fi-01', { cores })], total: 3 } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Связь между нодами/ }))
    const gre = screen.getAllByRole('radio', { name: 'через GRE' }) as HTMLButtonElement[]
    expect(gre.length).toBeGreaterThan(1)
    expect(gre.every((button) => button.disabled)).toBe(true)
    expect(gre[0]?.title).toMatch(/одной позиции.*одного направления/i)
  })

  it('new cascade sends GRE and the edited MTU when both capability flags are present', async () => {
    const cores = { greTunnelV1: true, greApplyV1: true, observedAt: '2026-12-18T00:00:00Z', cores: [] }
    const s = server({
      'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', { cores }), node('n2', 'se-01', { cores })], total: 2 } },
      'POST /api/cascades': { body: cascade({ id: 'created' }) },
    })
    page('/cascades/new')
    fireEvent.change(await screen.findByLabelText(/Имя/), { target: { value: 'gre-new' } })
    await userEvent.click(screen.getByRole('button', { name: /^Вход/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'de-01' }))
    await userEvent.click(screen.getByRole('button', { name: /Выход/ }))
    await pickCountry(0, 'SE')
    fireEvent.change(screen.getByLabelText('Нода'), { target: { value: 'n2' } })
    await userEvent.click(screen.getByRole('button', { name: /Связь между нодами/ }))
    await userEvent.selectOptions(screen.getAllByLabelText('Связь')[0]!, 'shadowsocks')
    expect((screen.getAllByLabelText('Связь')[0] as HTMLSelectElement).value).toBe('shadowsocks')
    const gre = screen.getByRole('radio', { name: 'через GRE' }) as HTMLButtonElement
    expect(gre.disabled).toBe(false)
    await userEvent.click(gre)
    const mtu = screen.getByLabelText('MTU GRE') as HTMLInputElement
    expect(mtu.value).toBe('1400')
    fireEvent.change(mtu, { target: { value: '1460' } })
    await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect(s.writes()[0]?.body).toMatchObject({
      directions: [{ countryCode: 'SE', nodeIds: ['n2'], linkParams: { underlay: 'gre', greMtu: 1460 } }],
    })
  })

  it('round-trips a stored GRE leg and edits only its explicit MTU', async () => {
    const stored = cascade({
      positions: [{ position: 0, nodeIds: ['n1'], entryProtocol: 'xray', linkProtocol: 'shadowsocks', linkParams: { underlay: 'gre', greMtu: 1410 } }],
      directions: [{ id: 'd1', tag: 1, countryCode: 'SE', nodeIds: ['n2'], outboundId: null, linkProtocol: null, linkParams: null, linkPort: 24000 }],
    })
    const cores = { greTunnelV1: true, greApplyV1: true, observedAt: '2026-12-18T00:00:00Z', cores: [] }
    const s = server({
      'GET /api/cascades': { body: { cascades: [stored], fields: ['entryPolicy', 'directions[].linkProtocol', 'directions[].outboundId'] } },
      'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', { cores }), node('n2', 'se-01', { cores })], total: 2 } },
      'PUT /api/cascades/c1': { body: stored },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Связь между нодами/ }))
    const mtu = await screen.findByLabelText('MTU GRE') as HTMLInputElement
    expect(mtu.value).toBe('1410')
    fireEvent.change(mtu, { target: { value: '1460' } })
    await userEvent.click(await saveLive())
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect((s.writes()[0]?.body as { directions: Array<{ linkParams?: unknown }> }).directions[0]?.linkParams).toEqual({ underlay: 'gre', greMtu: 1460 })
  })

  it('a disabled cascade says plain save, nothing to push', async () => {
    server({ 'GET /api/cascades': { body: { cascades: [cascade({ enabled: false })], fields: ['entryPolicy'] } } })
    page()
    await screen.findByRole('button', { name: 'Сохранить' })
    expect(screen.getByText('Выключен: рассылать нечего.')).toBeTruthy()
    expect(screen.getByText('Ничего. Выключенный каскад никому не отдаётся.')).toBeTruthy()
  })

  it('keeps the Auto preference when a second exit is cleared and allows turning it off', async () => {
    const first = cascade().directions[0]!
    const saved = cascade({ autoProfile: true, directions: [first, { ...first, id: 'd2', countryCode: 'FI', nodeIds: ['n3'] }] })
    server({ 'GET /api/cascades': { body: { cascades: [saved], fields: ['entryPolicy'] } } })
    page()
    expect(await screen.findByText('a4-test → Auto')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: /^Выход/ }))
    await userEvent.selectOptions(screen.getAllByRole('combobox', { name: 'Нода' })[1]!, '')
    expect(screen.queryByText('a4-test → Auto')).toBeNull()
    expect(screen.queryByText('выбирает клиент или балансер Auto')).toBeNull()
    const subscription = screen.getByRole('button', { name: /Подписка.*Auto выбран/ })
    await userEvent.click(subscription)
    const auto = screen.getByRole<HTMLInputElement>('switch', { name: 'Строка Auto в подписке' })
    expect(auto.checked).toBe(true)
    await userEvent.click(auto)
    expect(auto.checked).toBe(false)
  })

  it('allows renaming a stored empty direction but requires a receiver before activation', async () => {
    const old = cascade({ enabled: false, directions: [{ id: 'd1', tag: 1, countryCode: 'SE', nodeIds: [], outboundId: null }] })
    const s = server({
      'GET /api/cascades': { body: { cascades: [old], fields: ['directions[].outboundId'] } },
      'PUT /api/cascades/c1': { body: { ...old, name: 'renamed' } },
    })
    page()
    fireEvent.change(await screen.findByLabelText(/Имя/), { target: { value: 'renamed' } })
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/cascades/c1', body: { name: 'renamed' } }]))
    await userEvent.click(screen.getByRole('switch', { name: 'Каскад включён' }))
    expect((await saveLive()).disabled).toBe(true)
    expect(screen.getByText('Выберите ноду или свой выход для направления 1.')).toBeTruthy()
  })

  it('a new direction goes back with the old ones by id, no tag or port', async () => {
    const s = server({ 'PUT /api/cascades/c1': { body: cascade() } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Выход/ }))
    await userEvent.click(screen.getByRole('button', { name: '+ Направление' }))
    await pickCountry(1, 'FI')
    expect((await saveLive()).disabled).toBe(true)
    await userEvent.selectOptions(screen.getAllByRole('combobox', { name: 'Нода' })[1]!, 'n3')
    await userEvent.click(await saveLive())
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    const body = s.writes()[0]?.body as { directions: unknown[]; positions: unknown[] }
    expect(body.positions).toEqual([{ nodeIds: ['n1'], position: 0, entryProtocol: 'xray', linkProtocol: 'vless' }])
    expect(body.directions).toEqual([{ id: 'd1', countryCode: 'SE', nodeIds: ['n2'] }, { countryCode: 'FI', nodeIds: ['n3'] }])
  })

  it('shows the two empty endpoints until a node is selected and restores them when it is cleared', async () => {
    server()
    page('/cascades/new')
    const figure = () => screen.getByRole('figure', { name: /Схема каскада/ })
    await screen.findByRole('figure', { name: /Схема каскада/ })
    expect(screen.getByRole('button', { name: /^Вход/ }).textContent).toContain('Обязательно')
    expect(screen.getByRole('button', { name: /^Выход/ }).textContent).toContain('Обязательно')
    expect(within(figure()).getAllByText('не выбран')).toHaveLength(2)
    expect(within(figure()).getByText('vless')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: /^Вход/ }))
    const node = screen.getByRole('checkbox', { name: 'fi-01' })
    await userEvent.click(node)
    expect(within(figure()).getByText('fi-01')).toBeTruthy()
    await userEvent.click(node)
    expect(within(figure()).getAllByText('не выбран')).toHaveLength(2)
  })

  it('the hop button closes at five with words', async () => {
    server({ 'GET /api/cascades': { body: { cascades: [cascade({ positions: [0, 1, 2, 3].map((position) => ({ position, nodeIds: [`x${position}`], entryProtocol: position === 0 ? 'xray' : null, linkProtocol: 'vless', linkParams: null })) })], fields: [] } } })
    page()
    expect(await screen.findByText('5 из 5 хопов, больше нельзя')).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: /Транзит/ }))
    expect((screen.getByRole('button', { name: '+ Хоп' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByText(/Больше нельзя/)).toBeTruthy()
  })

  it('F-K6: an entry change asks with the profiles, the consent lives on one request', async () => {
    const answers = [
      { status: 409, body: { error: 'ENTRY_CHANGE_DROPS_USERS', from: 'xray', to: 'hysteria', conflicts: [{ nodeName: 'de-01', profileName: 'vless-1' }] } },
      { body: cascade() },
    ]
    const s = server({ 'PUT /api/cascades/c1': () => answers.shift() ?? { body: cascade() } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Вход/ }))
    fireEvent.change(screen.getByLabelText('Протокол входа'), { target: { value: 'hysteria' } })
    await userEvent.click(await saveLive())
    const ask = await screen.findByRole('dialog')
    expect(ask.textContent).toMatch(/Сменить вход каскада с xray на hysteria/)
    expect(ask.textContent).toMatch(/vless-1 на de-01/)
    expect((s.writes()[0]?.body as object)).not.toHaveProperty('confirmEntryChange')
    await userEvent.click(within(ask).getByRole('button', { name: 'Всё равно сменить' }))
    await waitFor(() => expect(s.writes()).toHaveLength(2))
    expect(s.writes()[1]?.body).toHaveProperty('confirmEntryChange', true)
  })

  it('F-6: tags exhausted says the numbers and closes the button, the form stays', async () => {
    server({ 'PUT /api/cascades/c1': { status: 409, body: { error: 'DIRECTION_TAGS_EXHAUSTED', needed: 2, available: 1 } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Выход/ }))
    await userEvent.click(screen.getByRole('button', { name: '+ Направление' }))
    await pickCountry(1, 'FI')
    expect((await saveLive()).disabled).toBe(true)
    await userEvent.selectOptions(screen.getAllByRole('combobox', { name: 'Нода' })[1]!, 'n3')
    await userEvent.click(await saveLive())
    await screen.findByText(/Сохранению нужно тегов: 2, осталось: 1/)
    expect((screen.getByRole('button', { name: '+ Направление' }) as HTMLButtonElement).disabled).toBe(true)
    expect(screen.getByRole('link', { name: 'Новый каскад' }).getAttribute('href')).toBe('/cascades/new')
    expect(countryButtons()[1]?.textContent).toContain('Финляндия')
  })

  it('a node in another enabled cascade names it with the way there', async () => {
    server({ 'PUT /api/cascades/c1': { status: 409, body: { error: 'NODE_IN_OTHER_CASCADE', nodeName: 'de-01', cascadeId: 'c2', cascadeName: 'other' } } })
    page()
    fireEvent.change(await screen.findByLabelText(/Имя/), { target: { value: 'a5' } })
    await userEvent.click(await saveLive())
    await screen.findByText(/Нода de-01 уже во включённом каскаде «other»/)
    expect(screen.getByRole('link', { name: 'Открыть тот каскад' }).getAttribute('href')).toBe('/cascades/c2')
  })

  it('a create sends the whole shape and goes to the new cascade', async () => {
    const s = server({ 'POST /api/cascades': { body: cascade({ id: 'c1' }) } })
    page('/cascades/new')
    const save = (await screen.findByRole('button', { name: 'Создать' })) as HTMLButtonElement
    expect(save.disabled).toBe(true)
    expect(screen.getByRole('button', { name: /^Вход/ }).getAttribute('aria-expanded')).toBe('false')
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'eu-mix' } })
    await userEvent.click(screen.getByRole('button', { name: /^Вход/ }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'de-01' }))
    await userEvent.click(screen.getByRole('button', { name: /Выход/ }))
    await pickCountry(0, 'SE')
    expect(save.disabled).toBe(true)
    expect(s.writes()).toEqual([])
    fireEvent.change(screen.getByLabelText('Нода'), { target: { value: 'n2' } })
    await waitFor(() => expect(save.disabled).toBe(false))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()).toHaveLength(1))
    expect(s.writes()[0]?.body).toEqual({ name: 'eu-mix', enabled: true, hideHopsFromSub: true, positions: [{ nodeIds: ['n1'], position: 0, entryProtocol: 'xray', linkProtocol: 'xray' }], directions: [{ countryCode: 'SE', nodeIds: ['n2'] }] })
  })

  it('tunnels rotate only through a warning window, F-18: nothing promised about imported configs', async () => {
    const s = server({
      'GET /api/cascades': { body: { cascades: [cascade({ tunnels: [{ fromNodeId: 'n1', toNodeId: 'n2', iface: 'awg-l0', network: '10.67.0.0/30', fromAddress: '10.67.0.1', toAddress: '10.67.0.2', port: 27000, publicLinkPortOpen: false }] })], fields: [] } },
      'POST /api/cascades/c1/tunnels/rotate': { body: cascade() },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Новые ключи' }))
    const ask = await screen.findByRole('dialog')
    expect(s.writes()).toEqual([])
    await userEvent.click(within(ask).getByRole('button', { name: 'Новые ключи' }))
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'POST', path: '/api/cascades/c1/tunnels/rotate', body: { fromNodeId: 'n1', toNodeId: 'n2' } }]))
  })

  it('F-V6: the push panel keeps a core refusal and a silent node apart', async () => {
    server({
      'GET /api/cascades/c1/status': {
        body: { done: false, broken: 'se-01: bad config', hops: [{ nodeId: 'n1', name: 'de-01', applied: false, online: false }, { nodeId: 'n2', name: 'se-01', applied: false, online: true, broken: 'bad config' }] },
      },
    })
    page()
    await screen.findByText('Ядро отказало: bad config')
    expect(screen.getByText('нода не ответила')).toBeTruthy()
    expect(screen.getByText('se-01: bad config')).toBeTruthy()
  })

  it('F-V6: "fetch failed" on a silent node is a lost link, never called the core', async () => {
    server({
      'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', { status: 'unreachable' }), node('n2', 'se-01')], total: 2 } },
      'GET /api/cascades/c1/status': { body: { done: false, broken: 'de-01: fetch failed', hops: [{ nodeId: 'n1', name: 'de-01', applied: false, online: false, broken: 'fetch failed' }] } },
    })
    page()
    await screen.findByText(/Это обрыв связи, а не отказ ядра/)
    expect(screen.queryByText(/дро отказало/)).toBeNull()
    expect(screen.getByText('Нет связи').parentElement?.title).toBe('агент не отвечает панели')
  })
})
