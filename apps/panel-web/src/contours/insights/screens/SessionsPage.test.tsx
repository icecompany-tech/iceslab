// @vitest-environment jsdom
import { fireEvent, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { renderApp, stubServer } from '@/test/app'
import SessionsPage from './SessionsPage'

const node = { nodeId: 'node-a', nodeName: 'Fixture A', state: 'live' }
const row = {
  ...node, username: 'example', email: 'id-a', userId: 'id-a', address: '192.0.2.10',
  ticket: 'a'.repeat(48), removed: true, lastSeen: null, observedAt: '2026-11-29T09:00:00Z',
}
const get = 'GET /api/sessions'
afterEach(() => vi.unstubAllGlobals())

it('загрузка: waits for the operator snapshot', () => {
  stubServer({ [get]: { hold: true } })
  renderApp(<SessionsPage/>)
  expect(screen.getByRole('status').textContent).toContain('Загрузка')
})

it('пусто: an observed empty node shows its actual scope', async () => {
  stubServer({ [get]: { body: { rows: [], coverage: [node] } } })
  renderApp(<SessionsPage/>)
  await screen.findByText('Сейчас нет активных адресов Xray')
})

it('сбой: a retry can load fresh observations', async () => {
  let calls = 0
  stubServer({ [get]: () => ++calls === 1 ? { status: 503 } : { body: { rows: [row], coverage: [node] } } })
  renderApp(<SessionsPage/>)
  fireEvent.click(await screen.findByRole('button', {name:'Повторить'}))
  await screen.findByText('example')
  expect(calls).toBe(2)
})

it('не проверено: distinguishes missing coverage from an observed zero', async () => {
  stubServer({ [get]: { body: { rows: [], coverage: [{ ...node, state: 'unavailable' }] } } })
  renderApp(<SessionsPage/>)
  await screen.findByText('Fixture A · Нет свежих данных ядра')
  expect(screen.queryByText('Сейчас нет активных адресов Xray')).toBeNull()
})

it('shows the Hysteria byte count and keeps an unsupported per-stream disconnect disabled', async () => {
  stubServer({ [get]: { body: { rows: [{ ...row, engine:'hysteria', ticket:null, bytes:'512', startedAt:row.observedAt }], coverage: [{...node,sources:['hysteria']}] } } })
  renderApp(<SessionsPage/>)
  await screen.findByText('— · Hysteria 2')
  expect(screen.getByText(/512/)).toBeTruthy()
  fireEvent.click(screen.getByRole('button',{name:'Действия · example'}))
  const action=await screen.findByRole('menuitem',{name:/Оборвать поток/})
  expect(action.hasAttribute('disabled')).toBe(true)
})

it('cancel leaves every connection intact and confirmation submits the selected node and exact scope', async () => {
  const path = '/api/nodes/node-a/sessions/restart'
  const server = stubServer({
    [get]: { body: { rows: [row], coverage:[node] } },
    ['POST '+path]: { body:{ restarted:true } },
  })
  renderApp(<SessionsPage/>)
  async function open() {
    fireEvent.click(await screen.findByRole('button',{name:'Действия · example'}))
    fireEvent.click(await screen.findByRole('menuitem',{name:'Перезапустить Xray'}))
    return within(await screen.findByRole('dialog'))
  }
  const first = await open()
  expect(first.getByText(/Точное число соединений неизвестно/)).toBeTruthy()
  fireEvent.click(first.getByRole('button',{name:'Подождать клиента'}))
  expect(server.writes()).toEqual([])
  const second = await open()
  fireEvent.click(second.getByRole('button',{name:'Перезапустить Xray'}))
  await screen.findByText('Агент подтвердил перезапуск Xray.')
  expect(server.writes()).toEqual([{method:'POST',path,body:{scope:'all-xray-connections',engine:'xray',email:row.email,address:row.address,ticket:row.ticket}}])
})
