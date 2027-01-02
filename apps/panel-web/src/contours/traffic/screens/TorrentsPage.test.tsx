// @vitest-environment jsdom
import { screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp, stubServer } from '@/test/app'
import TorrentsPage from '@/contours/traffic/screens/TorrentsPage'

afterEach(() => vi.unstubAllGlobals())

const settings = { recording: true, retentionDays: 30, threshold: 100, windowHours: 1, action: 'record' }
const settingsPath = 'GET /api/torrents/settings'
const attemptsPath = 'GET /api/torrents/attempts'
const payload = (count: number) => ({ rows: [], total: 0, counts: { all: 0, disabled: 0 }, coverage: { reportingNodes: count, totalNodes: 2 } })

describe('TorrentsPage', () => {
  it('загрузка', () => {
    stubServer({ [settingsPath]: { hold: true } })
    renderApp(<TorrentsPage />)
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('пусто: a reporting agent makes an empty result meaningful', async () => {
    stubServer({ [settingsPath]: { body: settings }, [attemptsPath]: { body: payload(1) } })
    renderApp(<TorrentsPage />)
    await screen.findByText('Попыток не было')
  })

  it('сбой: an attempts failure has a retry', async () => {
    stubServer({ [settingsPath]: { body: settings }, [attemptsPath]: { status: 503 } })
    renderApp(<TorrentsPage />)
    await screen.findByText('Не удалось загрузить попытки')
    expect(screen.getByRole('button', { name: 'Повторить' })).toBeTruthy()
  })

  it('не проверено: no reporting agents do not mean zero attempts', async () => {
    stubServer({ [settingsPath]: { body: settings }, [attemptsPath]: { body: payload(0) } })
    renderApp(<TorrentsPage />)
    await screen.findByText('Агенты пока не передали сведения')
    expect(screen.queryByText('Попыток не было')).toBeNull()
  })
})
