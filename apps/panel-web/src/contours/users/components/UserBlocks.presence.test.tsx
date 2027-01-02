// @vitest-environment jsdom
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { DICT } from '@/contours/users/dict'
import { presenceState, type User } from '@/contours/users/lib/users'
import { useLiveNow } from '@/contours/users/lib/useLiveNow'
import { isOnlineAt } from '@iceslab/shared'
import { ClockProvider } from '@/lib/clock'
import { LocaleProvider } from '@/lib/i18n'
import { stubServer } from '@/test/app'
import { DevicesBlock } from './UserBlocks'

const NOW = Date.parse('2026-11-06T12:00:00Z')

const user = { id: 'u1', hwidDeviceLimit: null } as User

function PresenceProbe({ lastOnlineAt }: { lastOnlineAt: Date }) {
  const at = useLiveNow()
  return <span>{isOnlineAt(lastOnlineAt, at) ? 'Online' : 'Offline'}</span>
}

function renderDevices(now: () => number) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  return render(
    <ClockProvider value={now}>
      <LocaleProvider locale="ru" setLocale={() => undefined}>
        <QueryClientProvider client={client}>
          <DevicesBlock user={user} />
        </QueryClientProvider>
      </LocaleProvider>
    </ClockProvider>,
  )
}

describe('user presence and subscription devices', () => {
  afterEach(() => {
    vi.useRealTimers()
    vi.unstubAllGlobals()
  })

  it('switches Online to Offline at five minutes without a network refresh', () => {
    vi.useFakeTimers()
    const clock = { at: NOW }
    const now = () => clock.at
    render(
      <ClockProvider value={now}>
        <PresenceProbe lastOnlineAt={new Date(NOW)} />
      </ClockProvider>,
    )

    expect(screen.getByText('Online')).toBeTruthy()
    clock.at = NOW + 5 * 60 * 1000
    act(() => vi.advanceTimersByTime(1000))
    expect(screen.getByText('Offline')).toBeTruthy()
  })

  it('polls the visible HWID card every 30 seconds, pauses while hidden, and stops when closed', async () => {
    vi.useFakeTimers()
    const clock = { at: NOW }
    const now = () => clock.at
    let answer = 0
    const server = stubServer({
      'GET /api/users/u1/hwid-devices': () => {
        answer += 1
        return {
          body: {
            devices: [{ id: 'd1', hwid: 'hwid-1', label: null, firstSeenAt: new Date(NOW - 10 * 60 * 1000).toISOString(), lastSeenAt: new Date(answer === 1 ? NOW - 4 * 60 * 1000 - 59 * 1000 : NOW - 10 * 1000).toISOString() }],
          },
        }
      },
    })
    const rendered = renderDevices(now)

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1)
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(screen.getByText('4 мин назад')).toBeTruthy()
    expect(screen.getByText('Последний запрос подписки')).toBeTruthy()
    expect(screen.getByTitle(DICT.ru.deviceLastHint)).toBeTruthy()
    expect(screen.getByText('1 устройство')).toBeTruthy()
    const requests = server.sent.length

    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000)
    })
    expect(server.sent.length).toBe(requests + 1)
    expect(screen.getByText('10 сек назад')).toBeTruthy()

    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' })
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000)
    })
    expect(server.sent.length).toBe(requests + 1)

    Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' })
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'))
      await Promise.resolve()
      await Promise.resolve()
    })
    expect(server.sent.length).toBe(requests + 2)

    rendered.unmount()
    await act(async () => {
      await vi.advanceTimersByTimeAsync(60_000)
    })
    expect(server.sent.length).toBe(requests + 2)
  })
})

it('keeps the operator wording explicit in both locales', () => {
  expect(DICT.ru.connectionHint).toContain('5 минут')
  expect(DICT.ru.deviceLast).toBe('Последний запрос подписки')
  expect(DICT.en.connectionHint).toContain('5 minutes')
  expect(DICT.en.deviceLast).toBe('Last subscription request')
})

it('keeps never-connected users distinct from offline users', () => {
  expect(presenceState(null, NOW)).toBe('never')
  expect(presenceState(new Date(NOW - 6 * 60 * 1000).toISOString(), NOW)).toBe('offline')
  expect(presenceState(new Date(NOW - 4 * 60 * 1000).toISOString(), NOW)).toBe('online')
})
