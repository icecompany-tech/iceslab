// @vitest-environment jsdom
import { QueryObserver } from '@tanstack/react-query'
import { act, fireEvent, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import ParamsPage from '@/contours/subscription/screens/ParamsPage'
import { renderApp, stubServer } from '@/test/app'

const settings = (over: object = {}) => ({ brandName: 'Iceslab', subscriptionProfileTitle: null, subscriptionUpdateIntervalHours: 24, subscriptionSupportUrl: null, subscriptionAnnounceTemplate: null, subscriptionRoutingPreset: 'proxy-all', subscriptionTlsFragment: false, subscriptionDefaultFormat: 'plain', subscriptionLinkShape: 'per-exit', subscriptionDeadTexts: null, subscriptionPublicHost: null, subscriptionPathPrefix: '/sub', subscriptionActiveCount: 5944, ...over })

const server = (over: Parameters<typeof stubServer>[0] = {}) =>
  stubServer({
    'GET /api/settings': { body: settings() },
    'GET /api/settings/subscription/preview-url': { body: { url: '/sub/preview-token' } },
    'PUT /api/settings': { body: { ok: true, updated: [] } },
    ...over,
  })

const saveButton = () => screen.findByRole('button', { name: 'Сохранить' }) as Promise<HTMLButtonElement>

afterEach(() => vi.unstubAllGlobals())
vi.setConfig({ testTimeout: 20_000 })

describe('ParamsPage', () => {
  it('загрузка', () => {
    server()
    renderApp(<ParamsPage />)
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('сбой: the settings say so and retry', async () => {
    server({ 'GET /api/settings': { status: 500, body: {} } })
    renderApp(<ParamsPage />)
    await screen.findByText('Настройки не загрузились', {}, { timeout: 8000 })
  })

  it('пусто: empty values read as omitted headers, the brand fills the title', async () => {
    server()
    renderApp(<ParamsPage />)
    await screen.findByText('Что получает клиент')
    expect(screen.getAllByText('заголовок не отдаётся').length).toBe(2)
    expect(screen.getByText(/Iceslab/)).toBeTruthy()
  })

  it('не проверено: the address says it is not checked until asked', async () => {
    server()
    renderApp(<ParamsPage />)
    await screen.findByText('Адрес не проверен.')
  })

  it('untouched form sends nothing, a change sends only itself', async () => {
    const s = server()
    renderApp(<ParamsPage />)
    const save = await saveButton()
    expect(save.disabled).toBe(true)
    fireEvent.change(screen.getByLabelText(/Название профиля/), { target: { value: 'Ice' } })
    await waitFor(() => expect(save.disabled).toBe(false))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/settings', body: { subscriptionProfileTitle: 'Ice' } }]))
    await waitFor(() => expect(save.disabled).toBe(true))
  })

  it('refuses an invalid IPv4 address before sending the settings update', async () => {
    const s = server()
    renderApp(<ParamsPage />)
    fireEvent.change(await screen.findByLabelText(/Публичный домен/), { target: { value: '256.256.256.256' } })
    expect(screen.getByText(/Для переноса в Happ нужны настройка сервера и Provider ID/).textContent).toContain('сведения об устройстве')
    await screen.findByText(/Укажите домен без пути/)
    expect((await saveButton()).disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it('drops the inactive public address cache after a domain save', async () => {
    const s = server()
    const { client } = renderApp(<ParamsPage />)
    client.setQueryData(['auth', 'status', 'panel'], { publicUrl: 'https://old.example.test', subscriptionPathPrefix: '/sub' })
    const endpointKeys = [['users', 'first', 'endpoints'], ['users', 'second', 'endpoints']]
    for (const key of endpointKeys) client.setQueryData(key, [{ uri: 'https://old.example.test/sub/awg' }])
    const preserved = [['users', 'list', { page: 1 }], ['users', 'first', 'devices'], ['users', 'first', 'delivery'], ['auth', 'status']]
    for (const key of preserved) client.setQueryData(key, 'unchanged')
    fireEvent.change(await screen.findByLabelText(/Публичный домен/), { target: { value: 'new.example.test' } })
    await userEvent.click(await saveButton())
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/settings', body: { subscriptionPublicHost: 'new.example.test' } }]))
    await waitFor(() => expect(client.getQueryData(['auth', 'status', 'panel'])).toBeUndefined())
    for (const key of endpointKeys) expect(client.getQueryData(key)).toBeUndefined()
    for (const key of preserved) {
      expect(client.getQueryData(key)).toBe('unchanged')
      expect(client.getQueryState(key)?.isInvalidated).toBe(false)
    }
  })

  it('keeps the old origin on a refused save and drops it when the domain is cleared', async () => {
    let refused = true
    const s = server({
      'GET /api/settings': { body: settings({ subscriptionPublicHost: 'old.example.test' }) },
      'PUT /api/settings': () => refused ? { status: 503 } : { body: { ok: true, updated: ['subscriptionPublicHost'] } },
    })
    const { client } = renderApp(<ParamsPage />)
    const queryKey = ['auth', 'status', 'panel']
    const oldAddress = { publicUrl: 'https://old.example.test', subscriptionPathPrefix: '/sub' }
    client.setQueryData(queryKey, oldAddress)
    fireEvent.change(await screen.findByLabelText(/Публичный домен/), { target: { value: '' } })
    await userEvent.click(await saveButton())
    await screen.findByRole('alert')
    expect(client.getQueryData(queryKey)).toEqual(oldAddress)
    refused = false
    await userEvent.click(await saveButton())
    await waitFor(() => expect(client.getQueryData(queryKey)).toBeUndefined())
    expect(s.writes().at(-1)?.body).toEqual({ subscriptionPublicHost: null })
  })

  it.each([
    ['status', 'success'], ['status', 'error'], ['endpoints', 'success'], ['endpoints', 'error'],
  ])('cancels the old %s query and ignores its late reply when the new request ends in %s', async (kind, outcome) => {
    server()
    const { client } = renderApp(<ParamsPage />)
    const queryKey = kind === 'status' ? ['auth', 'status', 'panel'] : ['users', 'first', 'endpoints']
    const address = (host: string) => kind === 'status'
      ? { publicUrl: `https://${host}`, subscriptionPathPrefix: '/sub' }
      : [{ uri: `https://${host}/sub/awg` }]
    const oldAddress = address('old.example.test')
    const newAddress = address('new.example.test')
    client.setQueryData(queryKey, oldAddress)
    let finishOld!: () => void
    let finishNew!: () => void
    const oldRequest = new Promise<typeof oldAddress>((resolve) => { finishOld = () => resolve(oldAddress) })
    const newRequest = new Promise<typeof oldAddress>((resolve, reject) => {
      finishNew = () => outcome === 'success' ? resolve(newAddress) : reject(new Error('status unavailable'))
    })
    const queryFn = vi.fn<(context: { signal: AbortSignal }) => Promise<typeof oldAddress>>()
      .mockReturnValueOnce(oldRequest).mockReturnValueOnce(newRequest)
    const observer = new QueryObserver(client, { queryKey, queryFn, staleTime: 300_000 })
    const unsubscribe = observer.subscribe(() => undefined)
    try {
      const pending = observer.refetch()
      const oldSignal = queryFn.mock.calls[0]?.[0].signal
      expect(oldSignal?.aborted).toBe(false)
      expect(observer.getCurrentResult().data).toEqual(oldAddress)
      fireEvent.change(await screen.findByLabelText(/Публичный домен/), { target: { value: 'new.example.test' } })
      await userEvent.click(await saveButton())
      await waitFor(() => expect(queryFn).toHaveBeenCalledTimes(2))
      expect(oldSignal?.aborted).toBe(true)
      expect(observer.getCurrentResult().data).toBeUndefined()
      expect(client.getQueryData(queryKey)).toBeUndefined()
      finishNew()
      await waitFor(() => expect(observer.getCurrentResult().status).toBe(outcome))
      finishOld()
      await pending
      const expected = outcome === 'success' ? newAddress : undefined
      expect(observer.getCurrentResult().data).toEqual(expected)
      expect(client.getQueryData(queryKey)).toEqual(expected)
    } finally {
      unsubscribe()
    }
  })

  it.each([false, undefined])('toggles and saves TLS fragmentation from %s', async (subscriptionTlsFragment) => {
    const s = server({ 'GET /api/settings': { body: settings({ subscriptionTlsFragment }) } })
    renderApp(<ParamsPage />)
    const toggle = await screen.findByRole<HTMLInputElement>('switch', { name: 'Фрагментация TLS' })
    const save = await saveButton()
    expect(toggle.checked).toBe(false)
    await userEvent.click(screen.getByText('Фрагментация TLS', { exact: true }))
    expect(toggle.checked).toBe(true)
    await userEvent.keyboard('[Space]')
    expect(toggle.checked).toBe(false)
    expect(save.disabled).toBe(true)
    expect(s.writes()).toEqual([])
    await userEvent.click(screen.getByText('Фрагментация TLS', { exact: true }))
    await userEvent.click(save)
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'PUT', path: '/api/settings', body: { subscriptionTlsFragment: true } }]))
  })

  it('F-11: a javascript link is refused at the field before any request', async () => {
    const s = server()
    renderApp(<ParamsPage />)
    fireEvent.change(await screen.findByLabelText(/Ссылка на поддержку/), { target: { value: 'javascript:alert(1)' } })
    await screen.findByText(/Только https:\/\/, http:\/\/ или tg:\/\//)
    expect((await saveButton()).disabled).toBe(true)
    expect(s.writes()).toEqual([])
    fireEvent.change(screen.getByLabelText(/Ссылка на поддержку/), { target: { value: 'tg://resolve?domain=x' } })
    await waitFor(async () => expect((await saveButton()).disabled).toBe(false))
  })

  it('a domain change warns with the count before the save', async () => {
    server()
    renderApp(<ParamsPage />)
    fireEvent.change(await screen.findByLabelText(/Публичный домен/), { target: { value: 'sub.example.com' } })
    await screen.findByText(/Действующих подписок на этом адресе: 5/)
  })

  it('a count the server did not send reads as unknown, not as nobody', async () => {
    server({ 'GET /api/settings': { body: settings({ subscriptionActiveCount: undefined }) } })
    renderApp(<ParamsPage />)
    fireEvent.change(await screen.findByLabelText(/Публичный домен/), { target: { value: 'sub.example.com' } })
    await screen.findByText(/сервер не сказал/)
  })

  it('the probe tells the route from an html page and from silence', async () => {
    server({ 'POST /api/settings/subscription/probe': { body: { ok: false, status: 200, ms: 40, url: 'https://a/sub/x', tlsExpiresAt: null, checkedAt: '2026-11-06T00:00:00Z', error: 'html' } } })
    renderApp(<ParamsPage />)
    await userEvent.click(await screen.findByRole('button', { name: 'Проверить адрес' }))
    await screen.findByText(/клиенты получат не конфиги/)
  })

  it('a preview link not issued fails only its column, the form lives', async () => {
    server({ 'GET /api/settings/subscription/preview-url': { status: 500, body: {} } })
    renderApp(<ParamsPage />)
    await screen.findByText(/Ссылка предпросмотра не выдана/, {}, { timeout: 8000 })
    expect(screen.getByLabelText(/Название профиля/)).toBeTruthy()
  })

  it('a refused save stays on screen, the form keeps the edit', async () => {
    server({ 'PUT /api/settings': { status: 400, body: { error: 'INVALID', message: 'bad host' } } })
    renderApp(<ParamsPage />)
    fireEvent.change(await screen.findByLabelText(/Публичный домен/), { target: { value: 'new.example.test' } })
    await userEvent.click(await saveButton())
    await screen.findByText(/bad host/)
    expect((screen.getByLabelText(/Публичный домен/) as HTMLInputElement).value).toBe('new.example.test')
  })

  it('dead texts edit one language and keep the other', async () => {
    const s = server({ 'GET /api/settings': { body: settings({ subscriptionDeadTexts: { expired: { en: 'over' } } }) } })
    renderApp(<ParamsPage />)
    fireEvent.change(await screen.findByLabelText('Срок закончился'), { target: { value: 'всё' } })
    await userEvent.click(await saveButton())
    await waitFor(() => expect(s.writes()[0]?.body).toEqual({ subscriptionDeadTexts: { expired: { ru: 'всё', en: 'over' } } }))
  })
  it('keeps the draft through a failed background settings read and retry', async () => {
    let offline = false
    server({ 'GET /api/settings': () => offline ? { status: 503 } : { body: settings() } })
    const { client } = renderApp(<ParamsPage />)
    const title = await screen.findByLabelText<HTMLInputElement>(/Название профиля/)
    fireEvent.change(title, { target: { value: 'Draft' } })
    offline = true
    await act(() => client.invalidateQueries({ queryKey: ['settings', 'all'] }))
    await screen.findByRole('button', { name: 'Повторить' })
    expect(screen.getByLabelText<HTMLInputElement>(/Название профиля/).value).toBe('Draft')
    offline = false
    await userEvent.click(screen.getByRole('button', { name: 'Повторить' }))
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Повторить' })).toBeNull())
    expect(screen.getByLabelText<HTMLInputElement>(/Название профиля/).value).toBe('Draft')
  })

  it('requests the inactive-page preview in the language being edited', async () => {
    const s = server()
    renderApp(<ParamsPage />)
    await userEvent.click(await screen.findByRole('button', { name: 'истекла' }))
    await userEvent.click(screen.getByRole('radio', { name: 'EN' }))
    await waitFor(() => expect(s.sent.some(r => {
      const url = new URL(r.path, 'http://panel.test')
      return url.pathname.endsWith('/preview-url') && url.searchParams.get('lang') === 'en' && url.searchParams.get('state') === 'expired'
    })).toBe(true))
    expect(s.writes()).toHaveLength(0)
  })

  it('discards the old address verdict only after a successful address change', async () => {
    let rejected = true
    server({
      'POST /api/settings/subscription/probe': { body: { ok: true, status: 404, ms: 11, url: 'https://old.example.test/sub/probe', tlsExpiresAt: null } },
      'PUT /api/settings': () => rejected ? { status: 503 } : { body: { ok: true, updated: ['subscriptionPublicHost'] } },
    })
    renderApp(<ParamsPage />)
    await userEvent.click(await screen.findByRole('button', { name: 'Проверить адрес' }))
    await screen.findByText(/https:\/\/old.example.test/)
    fireEvent.change(screen.getByLabelText(/Публичный домен/), { target: { value: 'new.example.test' } })
    await userEvent.click(await saveButton())
    await screen.findByRole('alert')
    expect(screen.getByText(/https:\/\/old.example.test/)).toBeTruthy()
    rejected = false
    await userEvent.click(await saveButton())
    await screen.findByText('Адрес не проверен.')
    expect(screen.queryByText(/https:\/\/old.example.test/)).toBeNull()
  })

})
