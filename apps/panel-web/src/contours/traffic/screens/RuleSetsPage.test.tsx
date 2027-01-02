// @vitest-environment jsdom
import { screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp, stubServer } from '@/test/app'
import RuleSetsPage from '@/contours/traffic/screens/RuleSetsPage'

afterEach(() => vi.unstubAllGlobals())

const endpoint = 'GET /api/rule-sets'

describe('RuleSetsPage', () => {
  it('загрузка', () => {
    stubServer({ [endpoint]: { hold: true } })
    renderApp(<RuleSetsPage />)
    expect(screen.getByRole('status').textContent).toMatch(/Загружаем/)
  })

  it('пусто', async () => {
    stubServer({ [endpoint]: { body: { ruleSets: [] } } })
    renderApp(<RuleSetsPage />)
    await screen.findByText('Наборов пока нет')
    expect(screen.getByRole('button', { name: 'Новый набор' })).toBeTruthy()
  })

  it('сбой', async () => {
    stubServer({ [endpoint]: { status: 503 } })
    renderApp(<RuleSetsPage />)
    await screen.findByText('Не удалось загрузить наборы')
    expect(screen.queryByText('Наборов пока нет')).toBeNull()
  })

  it('не проверено: a remote source with no completed check has no timestamp or success claim', async () => {
    stubServer({ [endpoint]: { body: { ruleSets: [{ id: 'set', name: 'Source', kind: 'domain', source: 'url',
      entries: [], url: 'https://example.invalid/list', refreshHours: 24, reference: 'ext:source:list',
      uses: [], lastCheckedAt: null, lastError: null }] } } })
    renderApp(<RuleSetsPage />)
    await screen.findByRole('heading', { name: 'Source' })
    expect(screen.queryByText(/Последняя проверка|Список обновлён/)).toBeNull()
    expect(screen.getByRole('button', { name: 'Обновить сейчас' })).toBeTruthy()
  })
})
