// @vitest-environment jsdom
import { screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import InsightsPage from '@/contours/insights/screens/InsightsPage'
import { renderApp, stubServer } from '@/test/app'

const answer = (over: { subRequests?: object; hwid?: object } = {}) => ({ windowDays: 7, subRequests: { total: 70, uniqueUsers: 2, byClient: [{ client: 'Happ', count: 60 }], byHourUtc: Array.from({ length: 24 }, (_, i) => i === 3 ? 70 : 0), ...over.subRequests }, hwid: { totalDevices: 9, usersWithDevices: 3, avgDevicesPerUser: 3, distribution: [{ bucket: '1', users: 1 }], atOrOverLimit: 1, ...over.hwid } })

afterEach(() => vi.unstubAllGlobals())

describe('InsightsPage', () => {
  it('shows both legacy cards and detail links', async () => {
    stubServer({ 'GET /api/dashboard/insights': { body: answer() } })
    renderApp(<InsightsPage />)
    await screen.findByText('Запросы подписки')
    expect(screen.getByRole('heading', { name: 'Устройства' })).toBeTruthy()
    expect(screen.getByText('5.0')).toBeTruthy()
    expect(screen.getByText('3.00')).toBeTruthy()
    expect(screen.getByRole('link', { name: 'Запросы' }).getAttribute('href')).toBe('/requests')
    expect(screen.getByRole('link', { name: 'Устройства' }).getAttribute('href')).toBe('/devices')
  })

  it('пусто: has an explicit empty state', async () => {
    stubServer({ 'GET /api/dashboard/insights': { body: answer({ subRequests: { total: 0, uniqueUsers: 0 }, hwid: { totalDevices: 0, usersWithDevices: 0, avgDevicesPerUser: 0, distribution: [], atOrOverLimit: 0 } }) } })
    renderApp(<InsightsPage />)
    await screen.findByText('Данных пока нет')
  })

  it('does not divide by zero when aggregates have no users', async () => {
    stubServer({ 'GET /api/dashboard/insights': { body: answer({ subRequests: { total: 0, uniqueUsers: 0 }, hwid: { totalDevices: 2, usersWithDevices: 0, avgDevicesPerUser: 0 } }) } })
    renderApp(<InsightsPage />)
    await screen.findByText('Запросы подписки')
    expect(screen.getByText('—')).toBeTruthy()
    expect(screen.getByText('0.00')).toBeTruthy()
  })

  it('не проверено: the HWID snapshot is not presented as period data', async () => {
    stubServer({ 'GET /api/dashboard/insights': { body: answer() } })
    renderApp(<InsightsPage />)
    await screen.findByText(/Снимок на сейчас/)
    expect(screen.getByText(/период к нему не относится/)).toBeTruthy()
  })

  it('загрузка: keeps the pending state visible', async () => {
    stubServer({ 'GET /api/dashboard/insights': { hold: true } })
    renderApp(<InsightsPage />)
    await screen.findByText('Считаем')
  })

  it('сбой: keeps loading and error states distinct', async () => {
    stubServer({ 'GET /api/dashboard/insights': { status: 500, body: {} } })
    renderApp(<InsightsPage />)
    await screen.findByText('Данные не загрузились', {}, { timeout: 8000 })
  })
})
