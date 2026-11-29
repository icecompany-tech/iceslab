// @vitest-environment jsdom
import { screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp, stubServer } from '@/test/app'
import SubscriptionPageEditor from './SubscriptionPageEditor'

const path = 'GET /api/settings'
const preview = 'POST /api/settings/subscription/preview-url'
afterEach(() => vi.unstubAllGlobals())
describe('SubscriptionPageEditor', () => {
  it('загрузка настроек', () => {
    stubServer({[path]:{hold:true}}); renderApp(<SubscriptionPageEditor />)
    expect(screen.getByRole('status').textContent).toContain('Загрузка')
  })
  it('сбой чтения настроек допускает повтор', async () => {
    stubServer({[path]:{status:503}}); renderApp(<SubscriptionPageEditor />)
    expect(await screen.findByText('Не удалось загрузить настройки страницы')).toBeTruthy()
    expect(screen.getByRole('button',{name:'Повторить'})).toBeTruthy()
  })
  it('пусто в списке приложений, ручная ссылка доступна', async () => {
    stubServer({[path]:{body:{subscriptionPageApps:[],subscriptionPageAppOptions:[]}},[preview]:{body:{}}})
    renderApp(<SubscriptionPageEditor />)
    expect(await screen.findByText(/Ссылка для ручной настройки доступна всегда/)).toBeTruthy()
    expect(screen.queryAllByRole('checkbox')).toHaveLength(0)
  })
  it('не проверено содержимое: сервер не выдал URL предпросмотра', async () => {
    const api = stubServer({[path]:{body:{brandName:'Demo'}},[preview]:{body:{}}})
    renderApp(<SubscriptionPageEditor />)
    await screen.findByText('Предпросмотр не открылся')
    expect(screen.queryByRole('link',{name:'Открыть в новой вкладке'})).toBeNull()
    expect(api.writes().some(r => r.method === 'PUT')).toBe(false)
  })
})
