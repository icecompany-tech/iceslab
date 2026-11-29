// @vitest-environment jsdom
import { screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp, stubServer } from '@/test/app'
import DnsPage from '@/contours/traffic/screens/DnsPage'

afterEach(() => vi.unstubAllGlobals())

describe('DnsPage', () => {
  it('загрузка', () => {
    stubServer({ 'GET /api/nodes': { hold: true } })
    renderApp(<DnsPage />)
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('пусто', async () => {
    stubServer({ 'GET /api/nodes': { body: { nodes: [], total: 0 } } })
    renderApp(<DnsPage />)
    await screen.findByText('Нод пока нет')
    expect(screen.getByRole('link', { name: 'Перейти к нодам' }).getAttribute('href')).toBe('/nodes')
  })

  it('сбой', async () => {
    stubServer({ 'GET /api/nodes': { status: 503 } })
    renderApp(<DnsPage />)
    await screen.findByText('Не удалось загрузить DNS нод')
    expect(screen.queryByText('Нод пока нет')).toBeNull()
  })

  it('не проверено: an older list cannot confirm application', async () => {
    stubServer({ 'GET /api/nodes': { body: { nodes: [{ id: 'n1', name: 'de-01', dns: null }], total: 1 } } })
    renderApp(<DnsPage />)
    await screen.findByText('Нет сведений о применении')
    expect(screen.queryByText('Подтверждено нодой')).toBeNull()
    const waiting = screen.getByRole<HTMLButtonElement>('button', { name: 'Не дошло до ноды' })
    expect(waiting.disabled).toBe(true)
  })
})
