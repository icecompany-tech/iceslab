// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { Route, Routes } from 'react-router-dom'
import { afterEach, describe, expect, it, vi } from 'vitest'
import TokenFormPage from '@/contours/account/screens/TokenFormPage'
import { renderApp, stubServer } from '@/test/app'

const issued = { id: 't', name: 'bot', scopes: ['users:read'], lastUsedAt: null, createdAt: '2026-11-06T00:00:00Z', token: 'icp_secret' }
const page = () =>
  renderApp(
    <Routes>
      <Route path="/account/tokens/new" element={<TokenFormPage />} />
      <Route path="/account" element={<div>account</div>} />
    </Routes>,
    { route: '/account/tokens/new' },
  )
const issue = () => screen.getByRole('button', { name: 'Выпустить' }) as HTMLButtonElement

afterEach(() => vi.unstubAllGlobals())
vi.setConfig({ testTimeout: 20_000 })

describe('TokenFormPage', () => {
  it('изменяет чтение и запись раздельно и применяет групповой выбор только к видимым запросам', async () => {
    const list = 'GET /api/nodes'
    const detail = 'GET /api/nodes/:id'
    const edit = 'PUT /api/nodes/:id'
    const remove = 'DELETE /api/nodes/:id'
    const catalog = [list, detail, edit, remove].map(id => ({ id, scope: id.startsWith('GET') ? 'nodes:read' : 'nodes:write' }))
    const api = stubServer({
      'GET /api/api-tokens/operations': { body: { editable: true, monitoring: [], operations: catalog } },
      'POST /api/api-tokens': { body: issued },
    })
    page()
    await screen.findByText('Какие запросы можно')
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'nodes' } })
    const check = (name: string) => screen.getByRole('checkbox', { name }) as HTMLInputElement
    await userEvent.click(check('Ноды · Чтение'))
    await userEvent.click(screen.getByRole('button', { name: 'Ноды nodes' }))
    expect(check(list).checked).toBe(true)
    expect(check(edit).checked).toBe(false)
    await userEvent.click(check(detail))
    expect(check('Ноды · Чтение').indeterminate).toBe(true)
    await userEvent.click(check('Ноды · Чтение'))
    const search = screen.getByRole('searchbox')
    fireEvent.change(search, { target: { value: 'изменить ноду' } })
    await userEvent.click(check('Ноды · Запись'))
    fireEvent.change(search, { target: { value: '' } })
    expect(check(edit).checked).toBe(true)
    expect(check(remove).checked).toBe(false)
    expect(check('Ноды · Запись').indeterminate).toBe(true)
    await userEvent.click(issue())
    await waitFor(() => expect(api.writes()[0]?.body).toEqual({
      name: 'nodes', scopes: ['nodes:read', 'nodes:write'],
      operations: [list, detail, edit],
    }))
  })

  it('сужает ранее выданный токен до одного метода и не меняет его имя или права раздела', async () => {
    const existing = {id:'demo', name:'qa', scopes:['squads:read'], operations:null, revision:5, createdAt:'2026-01-01T00:00:00Z', lastUsedAt:null}
    const catalog = ['GET /api/squads','GET /api/squads/:id']
    const api = stubServer({
      'GET /api/api-tokens/demo':{body:existing},
      'GET /api/api-tokens/operations':{body:{editable:true,monitoring:[],operations:catalog.map(id=>({id,scope:'squads:read'}))}},
      'PUT /api/api-tokens/demo':{body:{...existing,operations:[catalog[0]],revision:6}},
    })
    renderApp(<Routes><Route path="/account/tokens/:id" element={<TokenFormPage />} /><Route path="/account" element={<div>saved</div>} /></Routes>,{route:'/account/tokens/demo'})
    await screen.findByText('Какие запросы можно')
    fireEvent.change(screen.getByRole('searchbox'),{target:{value:':id'}})
    await userEvent.click(screen.getByRole('checkbox',{name:catalog[1]}))
    await userEvent.click(screen.getByRole('button',{name:'Сохранить'}))
    await screen.findByText('saved')
    expect(api.writes()).toEqual([{method:'PUT',path:'/api/api-tokens/demo',body:{expectedRevision:5,operations:[catalog[0]]}}])
  })
  it('переименование старого токена не меняет его права', async () => {
    const existing = {id:'rename', name:'old-name', scopes:['users:read'], operations:null, revision:7, createdAt:'2026-01-01T00:00:00Z', lastUsedAt:null}
    const api = stubServer({
      'GET /api/api-tokens/rename': { body: existing },
      'GET /api/api-tokens/operations': { body: { editable: true, monitoring: [], operations: [] } },
      'PUT /api/api-tokens/rename': { body: { ...existing, name: 'new-name', revision: 8 } },
    })
    renderApp(<Routes><Route path="/account/tokens/:id" element={<TokenFormPage />} /><Route path="/account" element={<div>saved</div>} /></Routes>, { route: '/account/tokens/rename' })
    const name = await screen.findByLabelText(/Имя/)
    fireEvent.change(name, { target: { value: 'new-name' } })
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить' }))
    await screen.findByText('saved')
    expect(api.writes()).toEqual([{ method: 'PUT', path: '/api/api-tokens/rename', body: { expectedRevision: 7, name: 'new-name' } }])
  })
  it('при конфликте версии хранит имя в черновике и блокирует повтор до явного перечитывания', async () => {
    const existing = {id:'demo',name:'qa',scopes:[],operations:null,revision:3,createdAt:'2026-01-01T00:00:00Z',lastUsedAt:null}
    const api = stubServer({
      'GET /api/api-tokens/demo':{body:existing},
      'GET /api/api-tokens/operations':{body:{editable:true,monitoring:[],operations:[]}},
      'PUT /api/api-tokens/demo':{status:409,body:{error:'TOKEN_REVISION_CONFLICT',currentRevision:4}},
    })
    renderApp(<Routes><Route path="/account/tokens/:id" element={<TokenFormPage />} /></Routes>,{route:'/account/tokens/demo'})
    const name = await screen.findByLabelText(/Имя/)
    fireEvent.change(name,{target:{value:'renamed'}})
    const save = screen.getByRole('button',{name:'Сохранить'}) as HTMLButtonElement
    await userEvent.click(save)
    await screen.findByText(/Токен изменил другой оператор/)
    expect(save.disabled).toBe(true)
    expect((name as HTMLInputElement).value).toBe('renamed')
    expect(api.writes()[0]?.body).toEqual({expectedRevision:3,name:'renamed'})
  })
  it('загрузка: nothing to wait for, the form opens closed until it has a name', () => {
    stubServer({})
    page()
    expect(issue().disabled).toBe(true)
    expect(screen.getByText('Дайте токену имя.')).toBeTruthy()
  })

  it('сбой: a refused issue stays on screen, the form keeps its values', async () => {
    stubServer({ 'POST /api/api-tokens': { status: 400, body: { error: 'VALIDATION_ERROR', message: 'bad name' } } })
    page()
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'bot' } })
    await userEvent.click(screen.getByRole('radio', { name: /Для бота/ }))
    await userEvent.click(issue())
    await screen.findByText(/bad name/)
    expect((screen.getByLabelText(/Имя/) as HTMLInputElement).value).toBe('bot')
  })

  it('пусто: B3: a manual pick with nothing closes the button and sends nothing', async () => {
    const s = stubServer({})
    page()
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'bot' } })
    await userEvent.click(screen.getByRole('radio', { name: /Вручную/ }))
    await screen.findByText(/токен без прав не выпускается/)
    expect(issue().disabled).toBe(true)
    expect(s.writes()).toEqual([])
  })

  it('не проверено: per-request switches and the Monitoring set are not offered, the server cannot do them', () => {
    stubServer({})
    page()
    expect(screen.queryByText(/Мониторинг/)).toBeNull()
    expect(screen.queryByText(/GET \/api/)).toBeNull()
  })

  it('B3: full access goes as an explicit star', async () => {
    const s = stubServer({ 'POST /api/api-tokens': { body: issued } })
    page()
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'root' } })
    await userEvent.click(screen.getByRole('radio', { name: /Полный админ/ }))
    await screen.findByText(/серверные ключи, в том числе будущие/ , { selector: 'p' })
    await userEvent.click(issue())
    await waitFor(() => expect(s.writes()).toEqual([{ method: 'POST', path: '/api/api-tokens', body: { name: 'root', scopes: ['*'] } }]))
  })

  it('A2: a new token requires an explicit permission choice before issue', () => {
    stubServer({})
    page()
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'bot' } })
    expect(issue().disabled).toBe(true)
    expect(screen.getByText(/выберите.*набор прав/i)).toBeTruthy()
  })

  it('the default set goes as named scopes, the token shows once in a window', async () => {
    const s = stubServer({ 'POST /api/api-tokens': { body: issued } })
    page()
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'bot' } })
    await userEvent.click(screen.getByRole('radio', { name: /Для бота/ }))
    await userEvent.click(issue())
    const dialog = await screen.findByRole('dialog')
    expect(dialog.textContent).toMatch(/icp_secret/)
    expect(dialog.textContent).toMatch(/показать его снова не сможет/)
    expect(s.writes()[0]?.body).toEqual({ name: 'bot', scopes: ['users:read', 'users:write', 'sub:read', 'squads:read'] })
    await userEvent.click(within(dialog).getByRole('button', { name: 'Готово, скопировал' }))
    await screen.findByText('account')
  })

  it('a manual pick sends only what is ticked', async () => {
    const s = stubServer({ 'POST /api/api-tokens': { body: issued } })
    page()
    fireEvent.change(screen.getByLabelText(/Имя/), { target: { value: 'ci' } })
    await userEvent.click(screen.getByRole('radio', { name: /Вручную/ }))
    for (const scope of ['Юзеры: Запись', 'Ссылки подписки юзера: Чтение', 'Сквады: Чтение']) await userEvent.click(screen.getByRole('checkbox', { name: scope }))
    await userEvent.click(screen.getByRole('checkbox', { name: 'Ноды: Запись' }))
    await userEvent.click(issue())
    await waitFor(() => expect(s.writes()[0]?.body).toEqual({ name: 'ci', scopes: ['users:write', 'sub:read', 'squads:read', 'nodes:write'] }))
  })
})
