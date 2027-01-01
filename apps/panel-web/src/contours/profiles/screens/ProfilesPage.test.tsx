// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'
import ProfilesPage from '@/contours/profiles/screens/ProfilesPage'
import { PROFILE_COLUMN_VIEW_KEY } from '@/contours/profiles/lib/columns'
import { renderApp, stubServer } from '@/test/app'

const profile = (over: object = {}) => ({ id: 'p1', name: 'vless-1', protocol: 'xray', engine: null, effectiveEngine: 'xray', description: null, config: {}, enabled: true, awgProtocol: null, bindingCount: 1, userCount: 12, ...over })

const server = (over: Record<string, object> = {}) =>
  stubServer({
    'GET /api/profiles': { body: { profiles: [profile(), profile({ id: 'p2', name: 'hy-1', protocol: 'hysteria', effectiveEngine: 'hysteria', bindingCount: 0, userCount: 0 })] } },
    'GET /api/profile-node-bindings': { body: { bindings: [{ id: 'b1', profileId: 'p1', nodeId: 'n1', port: 443 }] } },
    'GET /api/bindings': { body: { bindings: [{ id: 'b1', profileId: 'p1', nodeId: 'n1', port: 443, enabled: true }] } },
    'GET /api/hosts': { body: { hosts: [{ id: 'h1', bindingId: 'b1', remark: 'Direct' }] } },
    ...over,
  })

const manyProfiles = (count: number) => Array.from({ length: count }, (_, index) => profile({
  id: `p${index + 1}`,
  name: `profile-${String(index + 1).padStart(2, '0')}`,
  effectiveEngine: index % 2 === 0 ? 'xray' : 'hysteria',
  userCount: index + 1,
}))

const largeServer = (count = 31) => stubServer({
  'GET /api/profiles': { body: { profiles: manyProfiles(count) } },
  'GET /api/profile-node-bindings': { body: { bindings: [] } },
  'GET /api/bindings': { body: { bindings: [] } },
  'GET /api/hosts': { body: { hosts: [] } },
})

afterEach(() => vi.unstubAllGlobals())

describe('ProfilesPage', () => {
  it('opens product access only from the explicit admin action', async () => {
    const s = server({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/product-access/availability': { body: { products: [], assignments: [] } },
    })
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('vless-1')
    expect(s.sent.filter((request) => request.path === '/api/product-access/availability')).toHaveLength(0)
    await userEvent.click(screen.getByRole('button', { name: 'Доступ продуктов' }))
    await screen.findByText('Привязки продукта')
    expect(s.sent.filter((request) => request.path === '/api/product-access/availability')).toHaveLength(1)
  })

  it('opens product access for an admin even when no direct binding is loaded', async () => {
    const s = server({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/bindings': { body: { bindings: [] } },
      'GET /api/product-access/availability': { body: { products: [], assignments: [] } },
    })
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('vless-1')
    await userEvent.click(screen.getByRole('button', { name: 'Доступ продуктов' }))
    await screen.findByText('Привязки продукта')
    expect(s.sent.filter((request) => request.path === '/api/product-access/availability')).toHaveLength(1)
  })

  it('загрузка', () => {
    server()
    renderApp(<ProfilesPage />, { route: '/profiles' })
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('сбой: a failed list is a failure, not "no profiles"', async () => {
    server({ 'GET /api/profiles': { status: 500, body: {} } })
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('Профили не загрузились', {}, { timeout: 8000 })
    expect(screen.queryByText('Профилей пока нет')).toBeNull()
  })

  it('пусто: says what a profile is and offers to create', async () => {
    server({ 'GET /api/profiles': { body: { profiles: [] } } })
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('Профилей пока нет')
  })

  it('не проверено: hosts that did not come are unknown, and the chip counts nobody', async () => {
    server({ 'GET /api/hosts': { status: 500, body: {} } })
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('vless-1')
    expect(screen.getAllByText(/хостов: неизвестно/).length).toBeGreaterThan(0)
  })

  it('offers the frame columns and filters those without hosts', async () => {
    server()
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('vless-1')
    await screen.findByText(/1 хост/)
    await userEvent.click(screen.getByRole('button', { name: /Без хостов/ }))
    expect(screen.queryByText('vless-1')).toBeNull()
    expect(screen.getByText('hy-1')).toBeTruthy()
  })

  it('reorders columns with the keyboard and persists visibility and density separately', async () => {
    const store = new Map<string, string>()
    vi.stubGlobal('localStorage', { getItem: (key: string) => store.get(key) ?? null, setItem: (key: string, value: string) => store.set(key, value) })
    server()
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('vless-1')
    await userEvent.click(screen.getByRole('radio', { name: 'Список' }))
    await userEvent.click(screen.getByRole('button', { name: 'Колонки' }))
    await userEvent.click(screen.getByRole('button', { name: 'Перетащить: Протокол' }))
    fireEvent.keyDown(screen.getByRole('button', { name: 'Перетащить: Протокол' }), { key: 'ArrowUp' })
    await userEvent.click(screen.getByRole('checkbox', { name: 'Протокол' }))
    await userEvent.click(screen.getByRole('button', { name: 'Плотность строк' }))
    const saved = JSON.parse(store.get(PROFILE_COLUMN_VIEW_KEY) ?? '{}') as { order: string[]; hidden: string[]; density: string }
    expect(saved.order.indexOf('protocol')).toBeLessThan(saved.order.indexOf('name'))
    expect(saved.hidden).toContain('protocol')
    expect(saved.density).toBe('compact')
    expect(screen.queryByRole('columnheader', { name: 'Протокол' })).toBeNull()
  })

  it('defaults to Auto by height and keeps the first profile after a resize', async () => {
    largeServer()
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('profile-01')
    await userEvent.click(screen.getByRole('radio', { name: 'Список' }))

    const perPage = screen.getByRole('combobox', { name: 'на странице' }) as HTMLSelectElement
    expect(perPage.value).toBe('auto')
    expect(Array.from(perPage.options).map((option) => option.textContent)).toEqual(expect.arrayContaining([
      expect.stringMatching(/Авто/i),
      expect.stringMatching(/10/),
      expect.stringMatching(/20/),
      expect.stringMatching(/50/),
    ]))

    const before = screen.getByText('profile-01')
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 520 })
    fireEvent(window, new Event('resize'))
    Object.defineProperty(window, 'innerHeight', { configurable: true, value: 1080 })
    fireEvent(window, new Event('resize'))
    expect(screen.getByText('profile-01')).toBe(before)
  })

  it.each(['10', '20', '50'] as const)('supports a manual page size of %s and preserves cards across pages', async (size) => {
    largeServer(61)
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('profile-01')
    await userEvent.click(screen.getByRole('radio', { name: 'Список' }))

    const perPage = screen.getByRole('combobox', { name: 'на странице' }) as HTMLSelectElement
    await userEvent.selectOptions(perPage, size)
    expect(perPage.value).toBe(size)
    expect(screen.getByText('profile-01')).toBeTruthy()
    expect((screen.getByRole('button', { name: 'Следующая страница' }) as HTMLButtonElement).disabled).toBe(false)

    await userEvent.click(screen.getByRole('button', { name: 'Следующая страница' }))
    expect(screen.queryByText('profile-01')).toBeNull()
    expect(screen.getByText(`profile-${String(Number(size) + 1).padStart(2, '0')}`)).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Предыдущая страница' }))
    expect(screen.getByText('profile-01')).toBeTruthy()
    await userEvent.click(screen.getByRole('radio', { name: 'Карточки' }))
    expect(screen.getByText('profile-01')).toBeTruthy()
  })

  it('changes list density without dropping profile cards and survives a view resize', async () => {
    largeServer(6)
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('profile-01')
    await userEvent.click(screen.getByRole('radio', { name: 'Список' }))
    const table = screen.getByRole('table')
    const before = table.getAttribute('class')
    await userEvent.click(screen.getByRole('button', { name: 'Плотность строк' }))
    expect(screen.getByRole('table').getAttribute('class')).not.toBe(before)

    await userEvent.click(screen.getByRole('radio', { name: 'Карточки' }))
    const first = screen.getByText('profile-01')
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 1366 })
    fireEvent(window, new Event('resize'))
    Object.defineProperty(window, 'innerWidth', { configurable: true, value: 1920 })
    fireEvent(window, new Event('resize'))
    expect(screen.getByText('profile-01')).toBe(first)
    expect(screen.getByText('profile-02')).toBeTruthy()
  })

  it('keeps the short list footer immediately useful after the last row', async () => {
    largeServer(4)
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('profile-01')
    await userEvent.click(screen.getByRole('radio', { name: 'Список' }))
    expect(screen.getByRole('contentinfo').textContent).toContain('1-4 из 4')
    expect((screen.getByRole('button', { name: 'Следующая страница' }) as HTMLButtonElement).disabled).toBe(true)
  })

  it('recomputes Auto after a filter is cleared', async () => {
    largeServer(40)
    renderApp(<ProfilesPage />, { route: '/profiles' })
    await screen.findByText('profile-01')
    await userEvent.click(screen.getByRole('radio', { name: 'Список' }))
    const search = screen.getByRole('textbox', { name: 'Имя, описание' })
    await userEvent.type(search, 'profile-01')
    await waitFor(() => expect(screen.getByRole('contentinfo').textContent).toContain('1-1 из 1'))
    await userEvent.clear(search)
    await waitFor(() => expect(screen.getByRole('contentinfo').textContent).toContain('1-10 из 40'))
    expect(screen.getByText('profile-01')).toBeTruthy()
  })

  it('derives Auto from table geometry and keeps the second page anchor after resize', async () => {
    largeServer(40)
    let geometry: 'tall' | 'short' = 'tall'
    const observers: Array<{ targets: Element[]; trigger: () => void }> = []
    class FakeResizeObserver {
      readonly targets: Element[] = []
      readonly trigger: () => void
      constructor(callback: ResizeObserverCallback) {
        this.trigger = () => callback([], this as unknown as ResizeObserver)
        observers.push(this)
      }
      observe(target: Element) { this.targets.push(target) }
      disconnect() {}
      unobserve() {}
    }
    vi.stubGlobal('ResizeObserver', FakeResizeObserver)
    const originalRect = HTMLElement.prototype.getBoundingClientRect
    const rectSpy = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (this: HTMLElement) {
      const rect = (height: number) => ({
        x: 0, y: 0, top: 0, right: 1200, bottom: height, left: 0, width: 1200, height,
        toJSON: () => ({}),
      }) as DOMRect
      const heights = geometry === 'tall'
        ? { box: 640, tools: 40, pager: 40, row: 30 }
        : { box: 400, tools: 40, pager: 40, row: 30 }
      if (this.tagName === 'SECTION') return rect(heights.box)
      if (this.tagName === 'DIV' && this.parentElement?.tagName === 'SECTION') return rect(heights.tools)
      if (this.tagName === 'FOOTER') return rect(heights.pager)
      if (this.tagName === 'TR' && this.parentElement?.tagName === 'TBODY') return rect(heights.row)
      return originalRect.call(this)
    })
    try {
      renderApp(<ProfilesPage />, { route: '/profiles' })
      await screen.findByText('profile-01')
      await userEvent.click(screen.getByRole('radio', { name: 'Список' }))
      await waitFor(() => expect(screen.getByText('1-18 из 40')).toBeTruthy())
      expect((screen.getByRole('combobox', { name: 'на странице' }) as HTMLSelectElement).value).toBe('auto')

      await userEvent.click(screen.getByRole('button', { name: 'Следующая страница' }))
      await screen.findByText('profile-19')
      expect(screen.getByText('19-36 из 40')).toBeTruthy()

      geometry = 'short'
      observers.forEach((observer) => observer.trigger())
      await waitFor(() => expect(screen.getByText('11-20 из 40')).toBeTruthy())
      expect(screen.queryByText('profile-01')).toBeNull()
      expect(screen.getByText('profile-11')).toBeTruthy()
    } finally {
      rectSpy.mockRestore()
    }
  })
})
