// @vitest-environment jsdom
import { fireEvent, screen } from '@testing-library/react'
import { Route, Routes } from 'react-router-dom'
import { expect, it, vi } from 'vitest'
import { LocaleProvider } from '@/lib/i18n'
import { renderApp, stubServer } from '@/test/app'
import Queues from './Queues'

const queue = { name: 'notifications', paused: false, failed: 1, waiting: 0, active: 0, delayed: 1, completed: 0, completed24h: 0 }
const job = { id: '74', ref: 'a'.repeat(64), operation: 'near_limits_digest', attempts: 1, maxAttempts: 3, createdAt: 1, startedAt: 2, finishedAt: 3, reason: 'delivery_unknown', target: null }

it.each(['ru', 'en'] as const)('shows delivery uncertainty without any queue actions in %s', async (locale) => {
  const server = stubServer({
    'GET /api/queues': { body: { queues: [] } },
    'GET /api/queues/notifications/jobs?state=failed&offset=0': { body: { queue, rows: [job], pageSize: 50 } },
    'GET /api/queues/notifications/jobs?state=delayed&offset=0': { body: { queue, rows: [{ ...job, id: '75', reason: 'failed', finishedAt: null }], pageSize: 50 } },
  })
  renderApp(<LocaleProvider locale={locale} setLocale={vi.fn()}>
    <Routes><Route path="/queues" element={<Queues />} /><Route path="/queues/:name" element={<Queues />} /></Routes>
  </LocaleProvider>, { route: '/queues' })
  const title = locale === 'ru' ? 'Уведомления' : 'Notifications'
  fireEvent.click(await screen.findByRole('link', { name: title }))
  expect(await screen.findByRole('heading', { name: title })).toBeTruthy()
  const reason = locale === 'ru' ? /Доставка не подтверждена/ : /Delivery unconfirmed/
  expect(screen.getByText(reason)).toBeTruthy()
  fireEvent.click(screen.getByRole('button', { name: '#74' }))
  expect(screen.getAllByText(reason)).toHaveLength(2)
  const actions = /Пауза|Продолжить|Очистить|Повторить|Удалить задачу|Pause|Resume|Clear|Retry|Remove job/
  expect(screen.queryAllByRole('button', { name: actions })).toHaveLength(0)
  fireEvent.click(screen.getByText(locale === 'ru' ? /Отложены/ : /Delayed/))
  expect(await screen.findByRole('button', { name: '#75' })).toBeTruthy()
  expect(screen.queryAllByRole('button', { name: actions })).toHaveLength(0)
  expect(server.unknown).toEqual([])
  expect(server.writes()).toEqual([])
})

it('keeps normal management controls for the existing queues', async () => {
  stubServer({ 'GET /api/queues/node-users/jobs': { body: {
    queue: { ...queue, name: 'node-users' }, rows: [{ ...job, operation: 'job', reason: 'failed' }], pageSize: 50,
  } } })
  renderApp(<Routes><Route path="/queues/:name" element={<Queues />} /></Routes>, { route: '/queues/node-users' })
  expect(await screen.findByRole('button', { name: 'Пауза' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Повторить упавшие' })).toBeTruthy()
})
