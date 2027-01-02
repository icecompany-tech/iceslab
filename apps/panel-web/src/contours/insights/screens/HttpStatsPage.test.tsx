// @vitest-environment jsdom
import { screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderApp, stubServer } from '@/test/app'
import userEvent from '@testing-library/user-event'
import HttpStatsPage from './HttpStatsPage'

const path = 'GET /api/dashboard/http-stats'
const empty = {startedAt:'2026-11-01T00:00:00Z',total:0,serverErrors:0,perSecond:0,p50Ms:null,p95Ms:null,rows:[],series:[]}
afterEach(() => vi.unstubAllGlobals())
describe('HttpStatsPage', () => {
  it('загрузка', () => {
    stubServer({[path]:{hold:true}}); renderApp(<HttpStatsPage />)
    expect(screen.getByRole('status').textContent).toMatch(/Загрузка/)
  })
  it('пусто до первого запроса', async () => {
    stubServer({[path]:{body:empty}}); renderApp(<HttpStatsPage />)
    expect(await screen.findByText('Метрик пока нет')).toBeTruthy()
  })
  it('сбой можно повторить', async () => {
    stubServer({[path]:{status:503}}); renderApp(<HttpStatsPage />)
    expect(await screen.findByRole('button',{name:'Повторить'})).toBeTruthy()
  })
  it('не проверено время ответа; фильтр включает любую ошибку маршрута', async () => {
    const base = {total:1,ok:0,clientErrors:0,serverErrors:0,p50Ms:null,p95Ms:null}
    stubServer({[path]:{body:{...empty,total:2,rows:[{...base,route:'GET /healthy',ok:1},{...base,route:'GET /missing',clientErrors:1}],
      series:[{at:empty.startedAt,observed:false,total:0,serverErrors:0}]}}})
    renderApp(<HttpStatsPage />)
    await screen.findByText('GET /healthy')
    await userEvent.click(screen.getByRole('button',{name:/Только с ошибками/}))
    expect(screen.queryByText('GET /healthy')).toBeNull()
    expect(screen.getByText('GET /missing')).toBeTruthy()
    expect(screen.getAllByText('—').length).toBeGreaterThan(0)
  })
})
