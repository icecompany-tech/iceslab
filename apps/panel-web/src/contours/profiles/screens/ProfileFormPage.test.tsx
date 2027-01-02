// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import ProfileFormPage from '@/contours/profiles/screens/ProfileFormPage'
import { LocaleProvider } from '@/lib/i18n'
import { renderApp, stubServer } from '@/test/app'
import { ToastContext } from '@/ui/Toast/useToast'

const xray = { id: 'p1', name: 'vless-1', protocol: 'xray', engine: null, effectiveEngine: 'xray', description: null, enabled: true, awgProtocol: null, bindingCount: 2, userCount: 12, config: { realityDest: 'www.cloudflare.com:443', realityServerNames: ['www.cloudflare.com'], realityShortIds: ['ab'], realityPrivateKey: 'priv', realityPublicKey: 'pub', network: 'raw', security: 'reality', subprotocol: 'vless', flow: 'xtls-rprx-vision', fingerprint: 'firefox', realityMode: 'steal-others' } }

const awg = { ...xray, id: 'p2', name: 'awg-1', protocol: 'amneziawg', effectiveEngine: 'amneziawg', config: { subnet: '10.66.66.0/24', serverPrivateKey: 'p', serverPublicKey: 'q', obfuscation: { jc: 4, jmin: 40, jmax: 70, s1: 0, s2: 0, s3: 0, s4: 0, h1: 11, h2: 22, h3: 33, h4: 44 } } }

const server = (over: Record<string, object> = {}) =>
  stubServer({
    'GET /api/profiles': { body: { profiles: [xray, awg] } },
    'GET /api/bindings': { body: { bindings: [] } },
    'GET /api/hosts': { body: { hosts: [] } },
    'GET /api/nodes': { body: { nodes: [], total: 0 } },
    'GET /api/profiles/p1/formats': { body: { formats: [] } },
    'GET /api/profiles/p2/formats': { body: { formats: [] } },
    'GET /api/profiles/p1/key-impact': { body: { hosts: 2, nodes: 1, bindings: 2, configs: 21 } },
    'GET /api/profiles/p2/key-impact': { body: { hosts: 0, nodes: 0, bindings: 0, configs: 0 } },
    'POST /api/profiles/generate-keypair': { body: { privateKey: 'new-priv', publicKey: 'new-pub' } },
    'GET /api/squads': { body: { squads: [] } },
    ...over,
  })

const page = (route = '/profiles/p1') =>
  renderApp(
    <Routes>
      <Route path="/profiles/new" element={<ProfileFormPage />} />
      <Route path="/profiles/:id" element={<ProfileFormPage />} />
      <Route path="/profiles" element={<div>list</div>} />
    </Routes>,
    { route },
  )

afterEach(() => vi.unstubAllGlobals())
vi.setConfig({ testTimeout: 20_000 })

describe('ProfileFormPage', () => {
  it('guides the user to the missing name in English Hysteria Raw mode', async () => {
    server()
    renderApp(
      <LocaleProvider locale="en" setLocale={vi.fn()}>
        <Routes><Route path="/profiles/new" element={<ProfileFormPage />} /></Routes>
      </LocaleProvider>,
      { route: '/profiles/new?type=hysteria&mode=console' },
    )
    const name = await screen.findByRole('textbox', { name: 'Name' })
    expect(name.getAttribute('aria-required')).toBe('true')
    expect(screen.getByText('Required')).toBeTruthy()
    expect(screen.getByRole('radio', { name: 'Raw' })).toBeTruthy()
    expect(await screen.findByText('Generated from the form')).toBeTruthy()
    expect(screen.getByText('Validate and create')).toBeTruthy()
    await userEvent.type(name, 'paris')
    expect(screen.queryByText('Required')).toBeNull()
    expect((screen.getByRole('button', { name: 'Create' }) as HTMLButtonElement).disabled).toBe(false)
  })

  it('localizes the Raw editor, managed fields, errors and save hint in English', async () => {
    server()
    renderApp(
      <LocaleProvider locale="en" setLocale={vi.fn()}>
        <Routes><Route path="/profiles/new" element={<ProfileFormPage />} /></Routes>
      </LocaleProvider>,
      { route: '/profiles/new?type=vless' },
    )
    await userEvent.click(await screen.findByRole('radio', { name: 'Raw' }))
    const area = await screen.findByLabelText('config.json') as HTMLTextAreaElement
    expect(screen.getByRole('radio', { name: 'Form' })).toBeTruthy()
    expect(screen.getByText('Set in host settings')).toBeTruthy()
    expect(screen.getByText('Populated when you add users')).toBeTruthy()
    expect(screen.getByText('Generated from the form')).toBeTruthy()
    expect(screen.getByText('Validate and create')).toBeTruthy()
    expect(screen.getByRole('button', { name: 'Copy configuration' })).toBeTruthy()
    fireEvent.change(area, { target: { value: area.value.slice(0, -1) } })
    await screen.findByText('Changes not saved')
    expect(area.parentElement?.parentElement?.textContent).not.toMatch(/[а-яё]/i)
  })

  it('проверяет ввод с задержкой, исправление не оставляет прежнюю ошибку', async () => {
    const api = server()
    page('/profiles/new?type=vless&mode=console')
    const area = await screen.findByLabelText('config.json') as HTMLTextAreaElement
    expect(screen.getByRole('radio', { name: 'Raw' })).toBeTruthy()
    expect(screen.getByText('Собрано из формы')).toBeTruthy()
    const original = area.value
    const edit = (value: string) => fireEvent.change(area, { target: { value } })
    edit(original.slice(0, -1))
    edit(original.replace('"port": null', '"port": 7777, "port": null'))
    await screen.findByText(/Поле повторяется/)
    fireEvent.keyDown(area, { ctrlKey: true, key: 'ы', code: 'KeyS' })
    expect(api.writes()).toHaveLength(0)
    edit(original)
    expect(screen.queryByText(/Поле повторяется/)).toBeNull()
    expect(area.value).toBe(original)
  })

  it('does not submit the old draft after a managed edit is refused', async () => {
    const api = server()
    page('/profiles/new?type=vmess&mode=console')
    const area = await screen.findByLabelText('config.json') as HTMLTextAreaElement
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'managed' } })
    const original = area.value
    const save = () => fireEvent.keyDown(area, { ctrlKey: true, key: 's', code: 'KeyS' })
    for (const value of [original.replace('"port": null', '"port": 4545'), original.replace('"clients": []', '"clients": [{}]')]) {
      fireEvent.change(area, { target: { value } })
      expect(area.value).toBe(original)
      expect((screen.getByRole('button', { name: 'Создать' }) as HTMLButtonElement).disabled).toBe(true)
      save()
      expect(api.writes()).toHaveLength(0)
    }
    fireEvent.change(area, { target: { value: original + ' ' } })
    save()
    await waitFor(() => expect(api.writes()).toHaveLength(1))
  })

  it('загрузка', () => {
    server()
    page()
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('сбой', async () => {
    server({ 'GET /api/profiles': { status: 500, body: {} } })
    page()
    await screen.findByText('Профили не загрузились', {}, { timeout: 8000 })
  })

  it('пусто: a deleted profile says so', async () => {
    server({ 'GET /api/profiles': { body: { profiles: [] } } })
    page()
    await screen.findByText('Уже удалён')
  })

  it('не проверено: formats that did not come are unknown, not "all clients"', async () => {
    server({ 'GET /api/profiles/p1/formats': { status: 500, body: {} } })
    page()
    await screen.findByText('неизвестно: ответ сервера не пришёл.', {}, { timeout: 8000 })
  })

  it('shows xray disabled for Hysteria 2 and omits engine on an unrelated edit', async () => {
    const hy2 = { ...xray, protocol: 'hysteria', effectiveEngine: 'hysteria', config: {}, name: 'hy2-1' }
    const s = server({ 'GET /api/profiles': { body: { profiles: [hy2] } }, 'PUT /api/profiles/p1': { body: hy2 } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Ядро.*Hysteria 2/ }))
    expect((screen.getByRole('radio', { name: 'Hysteria 2' }) as HTMLInputElement).checked).toBe(true)
    expect((screen.getByRole('radio', { name: /^xray/ }) as HTMLInputElement).disabled).toBe(true)
    expect(screen.getByText('Агент не поддерживает Hysteria 2 на xray.')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Описание'), { target: { value: 'Для проверки' } })
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes()[0]?.body).toEqual({ description: 'Для проверки', revisionSource: 'form' }))
  })

  it('an untouched form cannot save, a change sends only itself', async () => {
    const s = server({ 'PUT /api/profiles/p1': { body: { ...xray, name: 'vless-2' } }, 'POST /api/profiles/p1/test-connect': { body: { results: [] } } })
    page()
    const save = (await screen.findByRole('button', { name: 'Сохранить' })) as HTMLButtonElement
    expect(save.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'vless-2' } })
    await waitFor(() => expect(save.disabled).toBe(false))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()[0]).toEqual({ method: 'PUT', path: '/api/profiles/p1', body: { name: 'vless-2', revisionSource: 'form' } }))
  })

  it('Bk-170: the TCP fields name each node by its agent answer (true, false, none) and a save sends only the set field', async () => {
    const core = (rendersSockopt?: boolean) => ({ name: 'xray', engine: 'xray', ...(rendersSockopt === undefined ? {} : { rendersSockopt }) })
    const node = (id: string, name: string, rendersSockopt?: boolean) => ({ id, name, cores: { cores: [core(rendersSockopt)] } })
    const s = server({
      'GET /api/bindings': { body: { bindings: ['n1', 'n2', 'n3'].map((nodeId, i) => ({ id: `b${i}`, profileId: 'p1', nodeId, port: 443 })) } },
      'GET /api/nodes': { body: { nodes: [node('n1', 'de-01', true), node('n2', 'nl-02', false), node('n3', 'kz-01')], total: 3 } },
      'PUT /api/profiles/p1': { body: xray },
      'POST /api/profiles/p1/test-connect': { body: { results: [] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Дополнительно/ }))
    const nodes = await screen.findByRole('list', { name: 'Ноды профиля' })
    await waitFor(() => expect(nodes.textContent).toMatch(/de-01: агент поддерживает/))
    expect(nodes.textContent).toMatch(/nl-02: агент этой ноды не поддерживает опцию/)
    expect(nodes.textContent).toMatch(/kz-01: поддержка не подтверждена/)
    expect(screen.getByText(/Эти строки показывают только поддержку TCP-полей ядром/)).toBeTruthy()
    expect(screen.getByText('Где «не знаю», обновите агент ноды до v0.4.0: старый агент об этих полях не сообщает.')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Проверка соединения: интервал'), { target: { value: '10' } })
    const save = screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement
    await waitFor(() => expect(save.disabled).toBe(false))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()[0]?.method).toBe('PUT'))
    const config: Record<string, unknown> = { ...(s.writes()[0]?.body as { config: object }).config }
    expect(config.tcpKeepAliveInterval).toBe(10)
    expect('tcpUserTimeout' in config || 'tcpKeepAliveIdle' in config).toBe(false)
  })

  it('T17: a stored XHTTP mismatch blocks a rename until the operator explicitly fixes it', async () => {
    const stored = { ...xray, config: { ...xray.config, network: 'xhttp', tcpUserTimeout: 15000, tcpKeepAliveIdle: 0 } }
    const api = server({
      'GET /api/profiles': { body: { profiles: [stored] } },
      'PUT /api/profiles/p1': { body: stored },
      'POST /api/profiles/p1/test-connect': { body: { results: [] } },
    })
    page()
    const save = await screen.findByRole('button', { name: 'Сохранить' }) as HTMLButtonElement
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'fixed' } })
    expect(save.disabled).toBe(true)
    await screen.findByText(/tcpUserTimeout.*120000/)
    await userEvent.click(screen.getByRole('button', { name: 'Открыть настройки TCP' }))
    const timeout = screen.getByLabelText('Таймаут без подтверждения') as HTMLInputElement
    const idle = screen.getByLabelText('Проверка соединения: первая через') as HTMLInputElement
    expect(timeout.value).toBe('15000')
    expect(idle.value).toBe('0')
    expect(idle.getAttribute('aria-invalid')).toBe('true')
    expect(api.writes()).toEqual([])
    await userEvent.click(screen.getByRole('button', { name: 'Исправить параметры TCP для XHTTP' }))
    expect(timeout.value).toBe('120000')
    expect(idle.value).toBe('120')
    expect(save.disabled).toBe(false)
    expect(api.writes()).toEqual([])
    await userEvent.click(save)
    await waitFor(() => expect(api.writes()[0]?.method).toBe('PUT'))
    const config = (api.writes()[0]?.body as { config: object }).config
    expect(config).toMatchObject({ network: 'xhttp', tcpUserTimeout: 120000, tcpKeepAliveIdle: 120 })
    expect(config).not.toHaveProperty('tcpKeepAliveInterval')
  })

  it('N3: a stored SplitHTTP profile is read as xhttp and keeps mode and padding on an unrelated edit', async () => {
    const stored = { ...xray, config: { ...xray.config, network: 'xhttp', xhttpMode: 'packet-up', xhttpPaddingBytes: '100-200', tcpUserTimeout: 120000, tcpKeepAliveIdle: 120, tcpKeepAliveInterval: 30 } }
    const s = server({
      'GET /api/profiles': { body: { profiles: [stored] } },
      'PUT /api/profiles/p1': { body: stored },
      'POST /api/profiles/p1/test-connect': { body: { results: [] } },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
    expect((screen.getByRole('radio', { name: /xhttp/ }) as HTMLInputElement).checked).toBe(true)
    expect((screen.getByLabelText('Режим xhttp') as HTMLSelectElement).value).toBe('packet-up')
    expect((screen.getByLabelText('Padding xhttp (байты)') as HTMLInputElement).value).toBe('100-200')
    fireEvent.change(screen.getByLabelText('Path'), { target: { value: '/edited-path' } })
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles/p1')).toBe(true))
    const config = (s.writes().find((w) => w.path === '/api/profiles/p1')?.body as { config: Record<string, unknown> }).config
    expect(config).toMatchObject({ network: 'xhttp', xhttpMode: 'packet-up', xhttpPaddingBytes: '100-200' })
  })

  it.each(['SplitHTTP', 'splithttp', 'XHTTP', 'xhttp'] as const)('N3: normalizes stored network alias %s and writes canonical xhttp with its server fields', async (network) => {
    const stored = { ...xray, config: { ...xray.config, security: 'none', network, xhttpMode: 'stream-up', xhttpPaddingBytes: '200-400', tcpUserTimeout: 120000, tcpKeepAliveIdle: 120, tcpKeepAliveInterval: 30 } }
    const s = server({
      'GET /api/profiles': { body: { profiles: [stored] } },
      'PUT /api/profiles/p1': { body: stored },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
    expect((screen.getByRole('radio', { name: /xhttp/ }) as HTMLInputElement).checked).toBe(true)
    expect((screen.getByLabelText('Режим xhttp') as HTMLSelectElement).value).toBe('stream-up')
    expect((screen.getByLabelText('Padding xhttp (байты)') as HTMLInputElement).value).toBe('200-400')
    fireEvent.change(screen.getByLabelText('Path'), { target: { value: '/alias-path' } })
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles/p1')).toBe(true))
    const config = (s.writes().find((w) => w.path === '/api/profiles/p1')?.body as { config: Record<string, unknown> }).config
    expect(config).toMatchObject({ network: 'xhttp', xhttpMode: 'stream-up', xhttpPaddingBytes: '200-400', path: '/alias-path', tcpUserTimeout: 120000, tcpKeepAliveIdle: 120, tcpKeepAliveInterval: 30 })
  })

  it('N3: does not silently turn an unknown stored transport into raw on an unrelated config edit', async () => {
    const stored = { ...xray, config: { ...xray.config, security: 'none', network: 'future-transport' } }
    const s = server({
      'GET /api/profiles': { body: { profiles: [stored] } },
      'PUT /api/profiles/p1': { body: stored },
    })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Дополнительно/ }))
    await userEvent.selectOptions(screen.getByLabelText('Отпечаток'), 'safari')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles/p1')).toBe(true))
    const config = (s.writes().find((w) => w.path === '/api/profiles/p1')?.body as { config: Record<string, unknown> }).config
    expect(config.network).toBe('future-transport')
    expect(config.network).not.toBe('raw')
  })

  it('N3: entering XHTTP with empty TCP fields warns that node synchronization is unconfirmed', async () => {
    const stored = { ...xray, config: { ...xray.config, security: 'none', network: 'raw' } }
    const saved = { ...stored, config: { ...stored.config, network: 'xhttp' } }
    const s = server({
      'GET /api/profiles': { body: { profiles: [stored] } },
      'PUT /api/profiles/p1': { body: saved },
    })
    const toast = { show: vi.fn() }
    renderApp(
      <ToastContext.Provider value={toast}>
        <Routes><Route path="/profiles/:id" element={<ProfileFormPage />} /></Routes>
      </ToastContext.Provider>,
      { route: '/profiles/p1' },
    )
    await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
    await userEvent.click(screen.getByRole('radio', { name: /xhttp/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles/p1')).toBe(true))
    expect(toast.show).toHaveBeenCalledWith(expect.stringMatching(/Профиль сохранён в панели/), 'partial')
  })

  it('N3: leaving XHTTP with empty TCP fields also warns about node synchronization', async () => {
    const stored = { ...xray, config: { ...xray.config, security: 'none', network: 'xhttp', xhttpMode: 'stream-up', xhttpPaddingBytes: '200-400' } }
    const saved = { ...stored, config: { ...stored.config, network: 'raw', xhttpMode: undefined, xhttpPaddingBytes: undefined } }
    const s = server({
      'GET /api/profiles': { body: { profiles: [stored] } },
      'PUT /api/profiles/p1': { body: saved },
    })
    const toast = { show: vi.fn() }
    renderApp(
      <ToastContext.Provider value={toast}>
        <Routes><Route path="/profiles/:id" element={<ProfileFormPage />} /></Routes>
      </ToastContext.Provider>,
      { route: '/profiles/p1' },
    )
    await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
    await userEvent.click(screen.getByRole('radio', { name: /^raw/ }))
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles/p1')).toBe(true))
    expect(toast.show).toHaveBeenCalledWith(expect.stringMatching(/Профиль сохранён в панели/), 'partial')
  })

  it('T17: English Raw XHTTP rejects an explicit zero on Ctrl+S and accepts the required value', async () => {
    const api = server({ 'POST /api/profiles': { body: xray } })
    renderApp(
      <LocaleProvider locale="en" setLocale={vi.fn()}>
        <Routes>
          <Route path="/profiles/new" element={<ProfileFormPage />} />
          <Route path="/profiles/:id" element={<div>saved</div>} />
        </Routes>
      </LocaleProvider>,
      { route: '/profiles/new?type=vmess&mode=console' },
    )
    const area = await screen.findByLabelText('config.json') as HTMLTextAreaElement
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'sample' } })
    const doc = JSON.parse(area.value)
    const submit = (tcpKeepAliveInterval: number) => {
      doc.streamSettings.network = 'xhttp'
      doc.streamSettings.xhttpSettings = { path: '', host: '', mode: 'auto' }
      doc.streamSettings.sockopt = { tcpKeepAliveInterval }
      fireEvent.change(area, { target: { value: JSON.stringify(doc, null, 2) } })
      fireEvent.keyDown(area, { ctrlKey: true, key: 's', code: 'KeyS' })
    }
    submit(0)
    await screen.findByText(/XHTTP requires tcpKeepAliveInterval.*30/)
    expect(api.writes()).toEqual([])
    submit(30)
    await waitFor(() => expect(api.writes()[0]?.body).toMatchObject({ config: { network: 'xhttp', tcpKeepAliveInterval: 30 } }))
  })

  it('F-34: a typo over a stored timeout is an error at the field and the save stays closed', async () => {
    const stored = { ...xray, config: { ...xray.config, tcpUserTimeout: 15000 } }
    const s = server({ 'GET /api/profiles': { body: { profiles: [stored, awg] } } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Дополнительно/ }))
    const field = screen.getByLabelText('Таймаут без подтверждения') as HTMLInputElement
    expect(field.value).toBe('15000')
    fireEvent.change(field, { target: { value: 'abc' } })
    await screen.findByText('Целое число от 1 до 2147483647.')
    expect((screen.getByRole('button', { name: 'Сохранить' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it('F-34: a SOCKS5 profile with stored timeouts does not claim node application', async () => {
    const socks = { ...xray, config: { subprotocol: 'socks', security: 'none', network: 'raw', tcpKeepAliveIdle: 30 } }
    server({ 'GET /api/profiles': { body: { profiles: [socks, awg] } } })
    page()
    // The step titled SOCKS5, not «Протокол» whose value reads SOCKS5.
    const step = (await screen.findAllByRole('button', { name: /^SOCKS5/ })).find((b) => b.hasAttribute('aria-expanded'))
    if (step?.getAttribute('aria-expanded') === 'false') await userEvent.click(step)
    await screen.findByText(/Таймауты TCP сохранены в профиле: первая проверка через 30 с\. Применение нодой не подтверждено/)
  })

  it('Bk-170: a profile on no node says support is not application', async () => {
    server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Дополнительно/ }))
    await screen.findByText(/Это сохранение в панели, а применение нодой здесь не подтверждается/)
    expect(screen.queryByText(/Где «не знаю»/)).toBeNull()
  })

  it('a new pair asks with the server numbers read again, in the right case', async () => {
    const s = server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Защита/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Новая пара' }))
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toMatch(/2 хоста на 1 ноде/)
    expect(dialog.textContent).toMatch(/21/)
    expect(s.writes()).toEqual([])
    await userEvent.click(within(dialog).getByRole('button', { name: 'Отмена' }))
  })

  it('a count that did not come asks without numbers', async () => {
    server({ 'GET /api/profiles/p1/key-impact': { status: 500, body: {} } })
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Защита/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Новая пара' }))
    expect((await screen.findByRole('dialog', {}, { timeout: 8000 })).textContent).toMatch(/Цену узнать не удалось/)
  })

  it('no window when nothing can break: zeros generate at once', async () => {
    const s = server()
    page('/profiles/p2')
    await userEvent.click(await screen.findByRole('button', { name: /Ключи/ }))
    await userEvent.click(await screen.findByRole('button', { name: 'Новая пара' }))
    await waitFor(() => expect(s.sent.some((r) => r.method === 'POST' && r.path.startsWith('/api/profiles/generate-keypair'))).toBe(true))
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('AWG: says how many users the subnet holds, and does not advise changing it on a live profile', async () => {
    server()
    page('/profiles/p2')
    await userEvent.click(await screen.findByRole('button', { name: /Сеть/ }))
    await screen.findByText(/Хватит на 253 юзеров.*каждый юзер с охватом/)
    expect((screen.getByLabelText(/Подсеть/) as HTMLInputElement).disabled).toBe(true)
  })

  it('a transport REALITY cannot run on keeps the choice and closes the save with the reason', async () => {
    server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
    await userEvent.click(screen.getByRole('radio', { name: /^ws/ }))
    expect(((await screen.findByRole('button', { name: 'Сохранить' })) as HTMLButtonElement).disabled).toBe(true)
    await userEvent.click(screen.getByRole('button', { name: /Защита/ }))
    expect(screen.getByRole('alert').textContent).toMatch(/выбранная защита не работает/)
  })

  it('E23: a refusing target stands at the field after the save, in numbers from the answer', async () => {
    const s = server({
      'PUT /api/profiles/p1': { body: xray },
      'POST /api/profiles/p1/test-connect': { body: { results: [{ bindingId: 'b', hostId: null, hostRemark: 'h', protocol: 'xray', nodeName: 'n', endpoint: 'e', port: 443, probe: 'tls', kind: 'dest', ok: false, handshakeRecordMax: 8273, error: 'too big' }] } },
    })
    page()
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'x' } })
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await screen.findByText(/запись сертификата 8273 байт/)
    expect(s.sent.some((r) => r.path === '/api/profiles/p1/test-connect')).toBe(true)
  })

  it('delete asks with the cost', async () => {
    const s = server()
    page()
    await userEvent.click(await screen.findByRole('button', { name: 'Удалить профиль' }))
    expect((await screen.findByRole('dialog')).textContent).toMatch(/Профиль стоит на нодах: 2/)
    expect(s.writes()).toEqual([])
  })

  it('U2: profile deletion names affected squads from the server refusal', async () => {
    const s = server({
      'DELETE /api/profiles/p1': { status: 409, body: { error: 'HOST_SELECTION_REQUIRED', message: 'Update the affected squads first.', squadIds: ['s1', 's2'] } },
      'GET /api/squads': { body: { squads: [{ id: 's1', name: 'premium', hostIds: [], profileIds: ['p1'], memberCount: 1, description: null, hwidDeviceLimit: null }] } },
    })
    page()
    const dialog = await screen.findByRole('button', { name: 'Удалить профиль' })
    await userEvent.click(dialog)
    const confirm = await screen.findByRole('dialog')
    await userEvent.click(within(confirm).getByRole('button', { name: 'Удалить профиль' }))
    await screen.findByText(/premium.*s2/)
    expect(s.writes()).toHaveLength(1)
  })

  it('F-32: squads still loading close the delete with the reason', async () => {
    server({ 'GET /api/squads': { hold: true } })
    page()
    await screen.findByText(/Не могу проверить сквады/)
    expect((screen.getByRole('button', { name: 'Удалить профиль' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('F-32: bindings that failed close the delete, not "nobody loses"', async () => {
    const s = server({ 'GET /api/bindings': { status: 500, body: {} } })
    page()
    await screen.findByText(/Не могу проверить сквады/, {}, { timeout: 8000 })
    expect((screen.getByRole('button', { name: 'Удалить профиль' }) as HTMLButtonElement).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it.each([
    ['vless', 'VLESS'], ['vmess', 'VMess'], ['trojan', 'Trojan'], ['hysteria', 'Hysteria 2'],
    ['amneziawg', 'AmneziaWG'], ['shadowsocks', 'Shadowsocks 2022'], ['naive', 'NaiveProxy'],
    ['mieru', 'Mieru'], ['mtproto', 'MTProto'], ['socks5', 'SOCKS5'], ['http', 'HTTP'],
    ['tuic', 'TUIC'], ['anytls', 'AnyTLS'], ['shadowtls', 'ShadowTLS'],
  ])('opens the requested %s profile without saving a default', (key, label) => {
    const api = server()
    page('/profiles/new?type=' + key)
    expect(screen.getByRole('radio', { name: label }).getAttribute('aria-checked')).toBe('true')
    const protocols = within(screen.getByRole('radiogroup', { name: 'Протокол' }))
    expect(protocols.getAllByRole('radio', { checked: true })).toHaveLength(1)
    expect(api.writes()).toHaveLength(0)
  })

  it('a new profile picks a protocol from flat tiles and creates', async () => {
    const s = server({ 'POST /api/profiles': { status: 201, body: { ...awg, id: 'p3', name: 'hy' } } })
    page('/profiles/new')
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'hy' } })
    expect(screen.getByRole('radio', { name: 'VLESS' })).toBeTruthy()
    await userEvent.click(screen.getByRole('radio', { name: 'Hysteria 2' }))
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect((s.writes()[0]?.body as { protocol: string }).protocol).toBe('hysteria'))
  })

  it.each([
    ['vless', 'VLESS', 'xray', 'vless'], ['vmess', 'VMess', 'xray', 'vmess'], ['trojan', 'Trojan', 'xray', 'trojan'],
    ['hysteria', 'Hysteria 2', 'hysteria', undefined], ['amneziawg', 'AmneziaWG', 'amneziawg', undefined],
    ['shadowsocks', 'Shadowsocks 2022', 'shadowsocks', undefined], ['naive', 'NaiveProxy', 'naive', undefined],
    ['mieru', 'Mieru', 'mieru', undefined], ['mtproto', 'MTProto', 'mtproto', undefined], ['socks5', 'SOCKS5', 'xray', 'socks'],
    ['http', 'HTTP', 'xray', 'http'], ['tuic', 'TUIC', 'tuic', undefined], ['anytls', 'AnyTLS', 'anytls', undefined],
    ['shadowtls', 'ShadowTLS', 'shadowtls', undefined],
  ])('creates %s with the selected protocol and a non-empty POST body', async (key, label, protocol, subprotocol) => {
    const s = server({ 'POST /api/profiles': { status: 201, body: { ...xray, id: `new-${key}`, name: key, protocol } } })
    page('/profiles/new')
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: `profile-${key}` } })
    await userEvent.click(await screen.findByRole('radio', { name: label }))
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes().some((w) => w.method === 'POST' && w.path === '/api/profiles')).toBe(true))
    const body = s.writes().find((w) => w.method === 'POST' && w.path === '/api/profiles')?.body as { protocol?: string; name?: string; engine?: string | null; config?: { subprotocol?: string } }
    expect(body.protocol).toBe(protocol)
    expect(body.name).toBe(`profile-${key}`)
    expect(body.config).toEqual(expect.any(Object))
    if (subprotocol) expect(body.config?.subprotocol).toBe(subprotocol)
    if (protocol === 'xray') expect(body.engine).toBeNull()
  })

  it('creates the selected sing-box engine for a shared xray protocol', async () => {
    const s = server({ 'POST /api/profiles': { status: 201, body: { ...xray, id: 'new-singbox', name: 'profile-vless-singbox' } } })
    page('/profiles/new')
    fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'profile-vless-singbox' } })
    await userEvent.click(await screen.findByRole('radio', { name: 'VLESS' }))
    const engineStep = await screen.findByRole('button', { name: /Ядро/ })
    await userEvent.click(engineStep)
    await userEvent.click(await screen.findByRole('radio', { name: /sing-box/i }))
    const create = screen.getByRole('button', { name: 'Создать' })
    fireEvent.click(create)
    fireEvent.click(create)
    await waitFor(() => expect(s.writes().some((w) => w.method === 'POST' && w.path === '/api/profiles')).toBe(true))
    expect(s.writes().filter((w) => w.path.startsWith('/api/profiles/generate-keypair'))).toHaveLength(1)
    const body = s.writes().find((w) => w.method === 'POST' && w.path === '/api/profiles')?.body as { engine?: string | null; config?: { subprotocol?: string } }
    expect(body.engine).toBe('singbox')
    expect(body.config?.subprotocol).toBe('vless')
  })

  it('new REALITY form generates one pair and a short ID before the single save', async () => {
    const s = server({ 'POST /api/profiles': { status: 201, body: { ...xray, id: 'new-reality', name: 'new-reality' } } })
    page('/profiles/new')
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'new-reality' } })
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles')).toBe(true))
    expect(s.writes().filter((w) => w.path.startsWith('/api/profiles/generate-keypair'))).toHaveLength(1)
    expect(s.writes().filter((w) => w.path === '/api/profiles')).toHaveLength(1)
    const body = s.writes().find((w) => w.path === '/api/profiles')?.body as { config: { realityPrivateKey: string; realityPublicKey: string; realityShortIds: string[] } }
    expect(body.config).toMatchObject({ realityPrivateKey: 'new-priv', realityPublicKey: 'new-pub' })
    expect(body.config.realityShortIds).toHaveLength(6)
    expect(body.config.realityShortIds.every((id) => /^[0-9a-f]{16}$/.test(id))).toBe(true)
  })

  it('new REALITY preserves a manually entered pair and only fills a missing short ID', async () => {
    const s = server({ 'POST /api/profiles': { status: 201, body: { ...xray, id: 'manual-reality', name: 'manual-reality' } } })
    page('/profiles/new')
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'manual-reality' } })
    await userEvent.click(await screen.findByRole('button', { name: /Защита/ }))
    fireEvent.change(screen.getByLabelText('Приватный ключ'), { target: { value: 'manual-private' } })
    fireEvent.change(screen.getByLabelText('Публичный ключ'), { target: { value: 'manual-public' } })
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles')).toBe(true))
    expect(s.writes().some((w) => w.path.startsWith('/api/profiles/generate-keypair'))).toBe(false)
    const body = s.writes().find((w) => w.path === '/api/profiles')?.body as { config: { realityPrivateKey: string; realityPublicKey: string; realityShortIds: string[] } }
    expect(body.config).toMatchObject({ realityPrivateKey: 'manual-private', realityPublicKey: 'manual-public' })
    expect(body.config.realityShortIds).toHaveLength(6)
  })

  it('new REALITY refuses a partial pair without replacing it or saving', async () => {
    const s = server()
    page('/profiles/new')
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'partial-reality' } })
    await userEvent.click(await screen.findByRole('button', { name: /Защита/ }))
    fireEvent.change(screen.getByLabelText('Приватный ключ'), { target: { value: 'manual-private' } })
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText(/Укажите оба ключа REALITY/)
    expect(s.writes()).toEqual([])
  })

  it('does not save when the automatic REALITY pair generation fails', async () => {
    const s = server({ 'POST /api/profiles/generate-keypair?protocol=xray': { status: 503, body: {} } })
    page('/profiles/new')
    fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'failed-reality' } })
    await userEvent.click(screen.getByRole('button', { name: 'Создать' }))
    await screen.findByText(/Не удалось сгенерировать ключи/)
    expect(s.writes().filter((w) => w.path === '/api/profiles')).toHaveLength(0)
    expect(s.writes().filter((w) => w.path.startsWith('/api/profiles/generate-keypair'))).toHaveLength(1)
  })

  const wire = (over: object = {}) => ({ schemaVersion: 2, id: 'xray-reality-xhttp', engine: 'native', protocol: 'xray', subprotocol: 'vless', emoji: 'x', name: 'EN name', description: 'EN desc', details: 'EN details', dpiResistance: 4, speed: 3, apply: { xrayNetwork: 'xhttp', xrayFlow: '' }, region: 'GLOBAL', verified: true, sourceId: 'default', sourceName: 'official', ...over })
  const registry = (recipes: object[], over: object = {}) => ({ 'GET /api/recipes/registry': { body: { fetchedAt: '', source: 'icecompany-tech/iceslab-recipes', recipes, stale: false, sources: [], hidden: [], ...over } } })

  describe('mKCP', () => {
    const kcp = { ...xray, id: 'p3', name: 'kcp-1', config: { ...xray.config, network: 'kcp', security: 'none', flow: '' } }

    it('a new profile is not offered it', async () => {
      server()
      page('/profiles/new')
      await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
      await screen.findByRole('radio', { name: /xhttp/ })
      expect(screen.queryByRole('radio', { name: /mKCP/ })).toBeNull()
      expect(screen.queryByText(/такой конфиг не принимает/)).toBeNull()
    })

    it('a stored profile on another transport is not offered it', async () => {
      server()
      page()
      await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
      await screen.findByRole('radio', { name: /xhttp/ })
      expect(screen.queryByRole('radio', { name: /mKCP/ })).toBeNull()
    })

    it('a stored mKCP profile shows as it is, with the sentence, and can leave it', async () => {
      server({ 'GET /api/profiles': { body: { profiles: [kcp] } }, 'GET /api/profiles/p3/formats': { body: { formats: [] } } })
      page('/profiles/p3')
      await userEvent.click(await screen.findByRole('button', { name: /Транспорт/ }))
      await screen.findByText(/mKCP: ядро xray такой конфиг не принимает/)
      expect((screen.getByRole('radio', { name: /mKCP/ }) as HTMLInputElement).checked).toBe(true)
      await userEvent.click(screen.getByRole('radio', { name: /^ws/ }))
      await waitFor(() => expect(screen.queryByText(/такой конфиг не принимает/)).toBeNull())
      expect(screen.getByRole('radio', { name: /mKCP/ })).toBeTruthy()
    })
  })

  describe('рецепты', () => {
    it('the rail speaks the panel words by id, a click fills the fields, the save carries them', async () => {
      const s = server({ ...registry([wire()]), 'PUT /api/profiles/p1': { body: xray } })
      page()
      await userEvent.click(await screen.findByRole('button', { name: /REALITY \+ xhttp \(HTTP\/2 chunked\)/ }))
      await screen.findByText('Применён: REALITY + xhttp (HTTP/2 chunked)')
      expect(screen.getByText('Path случайный: не показывайте его публично')).toBeTruthy()
      await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
      await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles/p1')).toBe(true))
      const put = s.writes().find((w) => w.path === '/api/profiles/p1')?.body as { config: { network: string; realityPrivateKey: string } }
      expect(put.config.network).toBe('xhttp')
      // Present keys stay: a recipe never changes them in passing.
      expect(put.config.realityPrivateKey).toBe('priv')
      expect(s.writes().some((w) => w.path.includes('generate-keypair'))).toBe(false)
    })

    it('a field a recipe may not set is not written', async () => {
      const s = server({ ...registry([wire({ apply: { xrayNetwork: 'xhttp', xrayPrivateKey: 'everyone-knows', name: 'x' } })]), 'PUT /api/profiles/p1': { body: xray } })
      page()
      await userEvent.click(await screen.findByRole('button', { name: /REALITY \+ xhttp/ }))
      await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
      await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles/p1')).toBe(true))
      const put = s.writes().find((w) => w.path === '/api/profiles/p1')?.body as { name?: string; config: { realityPrivateKey: string } }
      expect(put.config.realityPrivateKey).toBe('priv')
      expect(put.name).toBeUndefined()
    })

    it('new profile: a recipe generates the missing keys and shortIds', async () => {
      const s = server({ ...registry([wire()]), 'POST /api/profiles': { status: 201, body: { ...xray, id: 'p9', name: 'mine' } }, 'POST /api/profiles/p9/test-connect': { body: { results: [] } }, 'GET /api/profiles/p9/formats': { body: { formats: [] } } })
      page('/profiles/new')
      await userEvent.click(await screen.findByRole('button', { name: /REALITY \+ xhttp/ }))
      await waitFor(() => expect(s.writes().filter((w) => w.path.includes('generate-keypair'))).toHaveLength(1))
      fireEvent.change(screen.getByLabelText('Имя'), { target: { value: 'mine' } })
      await userEvent.click(await screen.findByRole('button', { name: 'Создать' }))
      await waitFor(() => expect(s.writes().some((w) => w.path === '/api/profiles')).toBe(true))
      const post = s.writes().find((w) => w.path === '/api/profiles')?.body as { config: { network: string; realityPrivateKey: string; realityShortIds: string[] } }
      expect(post.config.network).toBe('xhttp')
      expect(post.config.realityPrivateKey).toBe('new-priv')
      expect(post.config.realityShortIds.length).toBeGreaterThan(0)
    })

    it('recipe generation is reused when Save is clicked immediately', async () => {
      const s = server({ ...registry([wire()]), 'POST /api/profiles': { status: 201, body: { ...xray, id: 'p10', name: 'quick-recipe' } } })
      const originalFetch = globalThis.fetch
      let release!: () => void
      let keypairStarted = false
      const keypairGate = new Promise<void>((resolve) => { release = resolve })
      vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
        const url = new URL(input, 'http://panel.test')
        if (url.pathname === '/api/profiles/generate-keypair') {
          keypairStarted = true
          await keypairGate
        }
        return originalFetch(input, init)
      }))
      page('/profiles/new')
      fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'quick-recipe' } })
      fireEvent.click(await screen.findByRole('button', { name: /REALITY \+ xhttp/ }))
      const create = screen.getByRole('button', { name: 'Создать' })
      fireEvent.click(create)
      await waitFor(() => expect(keypairStarted).toBe(true))
      expect(s.writes().filter((w) => w.path.startsWith('/api/profiles/generate-keypair'))).toHaveLength(0)
      expect(s.writes().filter((w) => w.path === '/api/profiles')).toHaveLength(0)
      expect((create as HTMLButtonElement).disabled).toBe(true)
      release()
      await waitFor(() => expect((create as HTMLButtonElement).disabled).toBe(false))
      fireEvent.click(create)
      await waitFor(() => expect(s.writes().filter((w) => w.path === '/api/profiles')).toHaveLength(1))
      expect(s.writes().filter((w) => w.path.startsWith('/api/profiles/generate-keypair'))).toHaveLength(1)
      const post = s.writes().find((w) => w.path === '/api/profiles')?.body as { config: { network: string; realityPrivateKey: string } }
      expect(post.config).toMatchObject({ network: 'xhttp', realityPrivateKey: 'new-priv' })
    })

    it('keeps submitBusy until the profile mutation finishes', async () => {
      const s = server({ 'POST /api/profiles': { status: 201, body: { ...xray, id: 'p11', name: 'slow-save' } } })
      const originalFetch = globalThis.fetch
      let release!: () => void
      let saveResponseStarted = false
      const saveGate = new Promise<void>((resolve) => { release = resolve })
      vi.stubGlobal('fetch', vi.fn(async (input: string, init?: RequestInit) => {
        const response = await originalFetch(input, init)
        const url = new URL(input, 'http://panel.test')
        if (url.pathname === '/api/profiles' && (init?.method ?? 'GET') === 'POST') {
          saveResponseStarted = true
          await saveGate
        }
        return response
      }))
      page('/profiles/new')
      fireEvent.change(await screen.findByLabelText('Имя'), { target: { value: 'slow-save' } })
      fireEvent.click(screen.getByRole('button', { name: 'Создать' }))
      await waitFor(() => expect(saveResponseStarted).toBe(true))
      fireEvent.click(screen.getByRole('button', { name: 'Создать' }))
      expect(s.writes().filter((w) => w.path === '/api/profiles')).toHaveLength(1)
      release()
      await waitFor(() => expect(s.writes().filter((w) => w.path === '/api/profiles')).toHaveLength(1))
    })

    it('the registry is down and has no snapshot: said apart from "none for this protocol"', async () => {
      server(registry([], { stale: true }))
      page()
      await screen.findByText(/Реестр рецептов недоступен/)
    })

    it('none for the tile: said with the protocol name, import still offered', async () => {
      server(registry([wire({ protocol: 'hysteria', subprotocol: undefined })]))
      page()
      await screen.findByText('В реестре рецептов для VLESS нет. Импортируйте свой или предложите его в реестр.')
      expect(screen.getByRole('button', { name: 'Импорт' })).toBeTruthy()
    })

    it('from the empty list the full list opens at once', async () => {
      server(registry([wire()]))
      page('/profiles/new?from=recipe')
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByRole('heading', { name: 'Все рецепты' })).toBeTruthy()
    })

    it('all recipes: hide sends the whole list, the hidden come back, the failed source has a line', async () => {
      const s = server({ ...registry([wire(), wire({ id: 'other', name: 'Other' })], { hidden: ['other'], sources: [{ id: 'd', name: 'mirror', ok: false, reason: 'not-found' }] }), 'PUT /api/recipes/hidden': { body: { hidden: ['other', 'xray-reality-xhttp'] } } })
      page()
      await userEvent.click(await screen.findByRole('button', { name: 'Все рецепты' }))
      const dialog = await screen.findByRole('dialog')
      within(dialog).getByText('Реестр mirror не найден (404): репозитория нет')
      await userEvent.click(within(dialog).getByRole('button', { name: 'скрыт 1, показать' }))
      within(dialog).getByRole('button', { name: 'Вернуть' })
      await userEvent.click(within(dialog).getByRole('button', { name: 'Скрыть' }))
      await waitFor(() => expect(s.writes()[0]?.body).toEqual({ ids: ['other', 'xray-reality-xhttp'] }))
    })

    it('all recipes: an own one is marked and has a delete window that says profiles stay', async () => {
      const s = server({ ...registry([wire({ id: 'my', name: 'Mine', sourceId: 'mine', verified: false })]), 'DELETE /api/recipes/mine/my': { status: 404, body: { error: 'RECIPE_NOT_FOUND' } } })
      page()
      await userEvent.click(await screen.findByRole('button', { name: 'Все рецепты' }))
      const dialog = await screen.findByRole('dialog')
      within(dialog).getByText('мой')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Удалить' }))
      const ask = (await screen.findAllByRole('dialog')).at(-1) as HTMLElement
      expect(ask.textContent).toMatch(/Профили, к которым он уже применён, останутся/)
      await userEvent.click(within(ask).getByRole('button', { name: 'Удалить' }))
      await waitFor(() => expect(s.writes()).toHaveLength(1))
      await waitFor(() => expect(screen.getAllByRole('dialog')).toHaveLength(1))
    })

    it('import: a GitHub page becomes raw in sight, refusals stand at the field', async () => {
      server({ ...registry([wire()]), 'POST /api/recipes/import': { body: { recipes: [] } } })
      page()
      await userEvent.click(await screen.findByRole('button', { name: 'Импорт' }))
      const dialog = await screen.findByRole('dialog')
      fireEvent.change(within(dialog).getByLabelText(/Адрес рецепта/), { target: { value: 'https://github.com/o/r/blob/main/a.json' } })
      await within(dialog).findByText('Будет загружено: https://raw.githubusercontent.com/o/r/main/a.json')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Загрузить' }))
      await within(dialog).findByText('Валидных рецептов не найдено.')
    })

    it('import: other protocols are counted, the picked one applies and is saved alone', async () => {
      const mine = wire({ id: 'imp', name: 'Imp', sourceId: undefined })
      const s = server({
        ...registry([wire()]),
        'POST /api/recipes/import': (request: { body?: unknown }) => {
          const body = request.body as { save?: boolean }
          return { body: body.save ? { recipes: [mine], saved: { id: 'imp', replaced: false } } : { recipes: [mine, wire({ id: 'hy', protocol: 'hysteria', subprotocol: undefined })] } }
        },
      })
      page()
      await userEvent.click(await screen.findByRole('button', { name: 'Импорт' }))
      const dialog = await screen.findByRole('dialog')
      fireEvent.change(within(dialog).getByLabelText(/Адрес рецепта/), { target: { value: 'https://x/a.json' } })
      await userEvent.click(within(dialog).getByRole('button', { name: 'Загрузить' }))
      await within(dialog).findByText('Скрыто рецептов для других протоколов: 1.')
      await userEvent.click(within(dialog).getByRole('button', { name: 'Применить' }))
      await waitFor(() => expect(s.writes()).toHaveLength(2))
      expect(s.writes()[0]?.body).toEqual({ url: 'https://x/a.json' })
      expect(JSON.parse((s.writes()[1]?.body as { json: string }).json).id).toBe('imp')
      expect((s.writes()[1]?.body as { save: boolean }).save).toBe(true)
      await screen.findByText('Применён: Imp')
    })

    it('export of a saved profile is the server recipe: the fork path, the ratings warning, no write', async () => {
      const s = server({ ...registry([wire()]), 'GET /api/profiles/p1/recipe': { body: wire({ id: 'my-rec', name: 'From server' }) } })
      page()
      await userEvent.click(await screen.findByRole('button', { name: 'Экспорт' }))
      const dialog = await screen.findByRole('dialog')
      await within(dialog).findByText('recipes/native/xray/vless/my-rec.json')
      expect(within(dialog).getByText(/Оценки DPI и скорости выставлены 3 из 5/)).toBeTruthy()
      expect((within(dialog).getByLabelText('Название') as HTMLInputElement).value).toBe('From server')
      // The screen's provenance stamp stays out of a file that goes to the registry.
      expect((within(dialog).getByLabelText('Экспорт в рецепт') as HTMLTextAreaElement).value).not.toMatch(/"source"/)
      expect(s.writes()).toEqual([])
    })

    it('export of an unsaved profile comes from the form and says so, with no secret', async () => {
      server(registry([wire()]))
      page('/profiles/new')
      await userEvent.click(await screen.findByRole('button', { name: 'Экспорт' }))
      const dialog = await screen.findByRole('dialog')
      expect(within(dialog).getByText(/профиль ещё не сохранён/)).toBeTruthy()
      fireEvent.change(within(dialog).getByLabelText('Название'), { target: { value: 'My RU' } })
      const json = await within(dialog).findByLabelText('Экспорт в рецепт') as HTMLTextAreaElement
      expect(json.value).toMatch(/"id": "my-ru"/)
      expect(json.value).not.toMatch(/xrayPrivateKey/)
    })
  })
})
