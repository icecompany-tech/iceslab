// @vitest-environment jsdom
import userEvent from '@testing-library/user-event'
import { fireEvent, screen, waitFor, within } from '@testing-library/react'
import { QueryClient } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'
import ProductAccessDialog from '@/contours/profiles/components/ProductAccessDialog'
import { renderApp, stubServer } from '@/test/app'

const productId = '11111111-1111-4111-8111-111111111111'
const bindingId = '22222222-2222-4222-8222-222222222222'
const assignmentId = '33333333-3333-4333-8333-333333333333'

const base = {
  'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
  'GET /api/cascades': { body: { cascades: [] } },
  'GET /api/product-access/availability': { body: { products: [{ id: productId, version: 1, bindingIds: [] }], assignments: [{ id: assignmentId, version: 4, productId, userId: '44444444-4444-4444-8444-444444444444', denied: false, revoked: false, leaseVerified: false }, { id: '55555555-5555-4555-8555-555555555555', version: 5, productId, squadId: '66666666-6666-4666-8666-666666666666', denied: false, revoked: false, leaseVerified: true }, { id: '77777777-7777-4777-8777-777777777777', version: 6, productId, userId: '88888888-8888-4888-8888-888888888888', denied: false, revoked: true }] } },
}

describe('ProductAccessDialog', () => {
  it('confirms a direct binding update and reports queued status', async () => {
    const server = stubServer({
      ...base,
      [`PUT /api/product-access/products/${productId}`]: { body: { version: 2, status: 'queued' } },
    })
    renderApp(<ProductAccessDialog directBindings={[{ id: bindingId, profileName: 'vless-1', port: 443, nodeId: 'node-1' }]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getAllByRole('button', { name: 'Выбрать' })[0]!)
    await userEvent.type(screen.getByLabelText('UUID привязок прямых Xray-входов'), bindingId)
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить набор' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByRole('status')
    expect(screen.getByRole('status').textContent).toContain('поставлена в очередь')
    expect(server.writes()).toHaveLength(1)
    expect(server.writes()[0]!.body).toEqual({ expectedVersion: 1, bindingIds: [bindingId] })
  })

  it('opens dedicatedSource as a state-only reservation and never exposes personal revoke', async () => {
    const server = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/cascades': { body: { cascades: [] } },
      'GET /api/product-access/availability': { body: { products: [{ id: productId, version: 1, bindingIds: [] }], assignments: [{ id: assignmentId, version: 7, productId, userId: '44444444-4444-4444-8444-444444444444', leaseVerified: false, dedicatedSource: true, denied: false, revoked: false }] } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 7, status: 'active', leaseVersion: 12 } },
    })
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText('Выделенная бронь')
    await userEvent.click(screen.getByRole('button', { name: 'Выделенный VPS' }))
    expect(screen.queryByRole('button', { name: 'Отозвать персональный выход' })).toBeNull()
    expect(server.sent.some((request) => request.path.includes('/dedicated-node'))).toBe(false)
    await userEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    await screen.findByText(/версия аренды 12/)
    expect(server.sent.filter((request) => request.path.includes('/dedicated-node'))).toHaveLength(1)
    expect(server.sent.some((request) => request.path.includes('/dedicated-nodes/'))).toBe(false)
  })

  it('keeps two dedicated reservation rows distinguishable by full assignment, user, and product IDs', async () => {
    const first = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
    const second = 'bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb'
    const firstUser = 'cccccccc-cccc-4ccc-8ccc-cccccccccccc'
    const secondUser = 'dddddddd-dddd-4ddd-8ddd-dddddddddddd'
    const server = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/cascades': { body: { cascades: [] } },
      'GET /api/product-access/availability': { body: { products: [{ id: productId, version: 1, bindingIds: [] }], assignments: [
        { id: first, version: 1, productId, userId: firstUser, leaseVerified: false, dedicatedSource: true, denied: false, revoked: false },
        { id: second, version: 2, productId, userId: secondUser, leaseVerified: false, dedicatedSource: true, denied: false, revoked: false },
      ] } },
    })
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText(first)
    expect(screen.getByText(first).parentElement?.textContent).toContain(firstUser)
    expect(screen.getByText(first).parentElement?.textContent).toContain(productId)
    expect(screen.getByText(second).parentElement?.textContent).toContain(secondUser)
    expect(screen.getByText(second).parentElement?.textContent).toContain(productId)
    expect(server.writes()).toHaveLength(0)
  })

  it('keeps a dedicated stale lock when its panel is closed and reopened', async () => {
    const server = stubServer({
      'GET /api/auth/me': { body: { id: 'admin', username: 'admin', role: 'admin' } },
      'GET /api/cascades': { body: { cascades: [] } },
      'GET /api/product-access/availability': { body: { products: [{ id: productId, version: 1, bindingIds: [] }], assignments: [{ id: assignmentId, version: 7, productId, userId: '44444444-4444-4444-8444-444444444444', leaseVerified: false, dedicatedSource: true, denied: false, revoked: false }] } },
      [`GET /api/product-access/assignments/${assignmentId}/dedicated-node`]: { body: { version: 7, status: 'active', leaseVersion: 12 } },
      [`PUT /api/product-access/assignments/${assignmentId}/dedicated-node`]: { status: 409, body: { error: 'DEDICATED_ASSIGNMENT_CHANGED' } },
    })
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText('Выделенная бронь')
    await userEvent.click(screen.getByRole('button', { name: 'Выделенный VPS' }))
    await userEvent.click(screen.getByRole('button', { name: 'Проверить состояние' }))
    await screen.findByText(/версия аренды 12/)
    await userEvent.click(screen.getByRole('button', { name: 'Отозвать бронь' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByText(/Состояние изменилось|state changed/i)
    const reservationPanel = screen.getByRole('region', { name: 'Выделенный VPS' })
    expect(reservationPanel.textContent).toContain(assignmentId)
    expect(reservationPanel.textContent).toContain('44444444-4444-4444-8444-444444444444')
    expect(reservationPanel.textContent).toContain(productId)
    await userEvent.click(within(reservationPanel).getByRole('button', { name: 'Закрыть' }))
    expect(screen.queryByRole('region', { name: 'Выделенный VPS' })).toBeNull()
    await userEvent.click(screen.getByRole('button', { name: 'Выделенный VPS' }))
    await screen.findByRole('button', { name: 'Обновить доступ продуктов' })
    expect((screen.getByRole('button', { name: 'Проверить состояние' }) as HTMLButtonElement).disabled).toBe(true)
    expect(server.writes()).toHaveLength(1)
  })

  it('creates local UUID drafts and adds only a loaded direct binding', async () => {
    renderApp(<ProductAccessDialog directBindings={[{ id: bindingId, profileName: 'vless-1', port: 443, nodeId: 'node-1' }]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getByRole('button', { name: 'Новый продукт' }))
    expect((screen.getAllByLabelText('ID продукта')[0] as HTMLInputElement).value).toMatch(/^[0-9a-f-]{36}$/i)
    expect((screen.getAllByLabelText('Версия')[0] as HTMLInputElement).value).toBe('0')
    await userEvent.selectOptions(screen.getByLabelText('Прямая Xray-привязка'), bindingId)
    await userEvent.click(screen.getByRole('button', { name: 'Добавить вход' }))
    expect((screen.getByLabelText('UUID привязок прямых Xray-входов') as HTMLTextAreaElement).value).toBe(bindingId)
    await userEvent.click(screen.getByRole('button', { name: 'Новое назначение' }))
    expect((screen.getByLabelText('ID назначения') as HTMLInputElement).value).toMatch(/^[0-9a-f-]{36}$/i)
    expect((screen.getAllByLabelText('ID продукта')[1] as HTMLInputElement).value).toBe(productId)
  })

  it('warns when a new product is first enabled and refuses uppercase private/revoked IDs', async () => {
    const server = stubServer({
      ...base,
      [`PUT /api/product-access/products/${productId}`]: { body: { version: 2, status: 'queued' } },
    })
    renderApp(<ProductAccessDialog directBindings={[{ id: bindingId, profileName: 'vless-1', port: 443, nodeId: 'node-1' }]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getByRole('button', { name: 'Новый продукт' }))
    const productInputs = screen.getAllByLabelText('ID продукта')
    fireEvent.change(productInputs[0]!, { target: { value: '99999999-9999-4999-8999-999999999999' } })
    const versionInputs = screen.getAllByLabelText('Версия')
    await userEvent.clear(versionInputs[0]!)
    await userEvent.type(versionInputs[0]!, '0')
    fireEvent.change(screen.getByLabelText('UUID привязок прямых Xray-входов'), { target: { value: bindingId.toUpperCase() } })
    await waitFor(() => expect((screen.getByRole('button', { name: 'Сохранить набор' }) as HTMLButtonElement).disabled).toBe(false))
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить набор' }))
    expect(screen.getByText(/Первое включение закроет/)).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Отмена' }))
    const assignmentIdInput = screen.getByLabelText('ID назначения')
    const assignmentProductInput = productInputs[1]!
    const targetInput = screen.getByLabelText('userId')
    await userEvent.type(assignmentIdInput, assignmentId.toUpperCase())
    await userEvent.clear(assignmentProductInput)
    await userEvent.type(assignmentProductInput, productId.toUpperCase())
    await userEvent.type(targetInput, '44444444-4444-4444-8444-444444444444')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить назначение' }))
    expect(screen.queryByText('Подтвердить изменение доступа?')).toBeNull()
    expect(server.writes()).toHaveLength(0)
  })

  it('blocks stale writes until refresh and does not expose lease-pending assignments as ready', async () => {
    const server = stubServer({
      ...base,
      [`PUT /api/product-access/products/${productId}`]: { status: 409, body: { error: 'STALE' } },
    })
    renderApp(<ProductAccessDialog directBindings={[{ id: bindingId, profileName: 'vless-1', port: 443, nodeId: 'node-1' }]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    expect((screen.getAllByRole('button', { name: 'Выбрать' })[0]! as HTMLButtonElement).disabled).toBe(false)
    expect(screen.getAllByRole('button', { name: 'Отозвать персональный выход' })).toHaveLength(2)
    expect(screen.queryAllByRole('button', { name: 'Только чтение' })).toHaveLength(0)
    await userEvent.click(screen.getAllByRole('button', { name: 'Выбрать' })[0]!)
    fireEvent.change(screen.getByLabelText('UUID привязок прямых Xray-входов'), { target: { value: bindingId } })
    await waitFor(() => expect((screen.getByRole('button', { name: 'Сохранить набор' }) as HTMLButtonElement).disabled).toBe(false))
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить набор' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByText(/Снимок устарел/)
    expect((screen.getByRole('button', { name: 'Сохранить набор' }) as HTMLButtonElement).disabled).toBe(true)
    expect(server.writes()).toHaveLength(1)
    await userEvent.click(screen.getByRole('button', { name: 'Обновить' }))
    await waitFor(() => expect(screen.queryByText(/Снимок устарел/)).toBeNull())
    expect(server.writes()).toHaveLength(1)
  })

  it('excludes entries on the position-zero node of an enabled cascade, but keeps disabled cascades available', async () => {
    const hiddenId = '99999999-9999-4999-8999-999999999999'
    const visibleId = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
    stubServer({
      ...base,
      'GET /api/cascades': { body: { cascades: [
        { enabled: true, positions: [{ position: 0, nodeIds: ['node-active'] }], hops: [] },
        { enabled: false, positions: [{ position: 0, nodeIds: ['node-disabled'] }], hops: [] },
      ] } },
    })
    renderApp(<ProductAccessDialog directBindings={[
      { id: hiddenId, profileName: 'active-entry', port: 443, nodeId: 'node-active' },
      { id: visibleId, profileName: 'disabled-entry', port: 8443, nodeId: 'node-disabled' },
    ]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    const select = screen.getByLabelText('Прямая Xray-привязка') as HTMLSelectElement
    await waitFor(() => expect([...select.options].map((option) => option.value)).toContain(visibleId))
    expect([...select.options].map((option) => option.value)).not.toContain(hiddenId)
  })

  it('blocks add/replace when cascades cannot be read but still permits disabling a selected product', async () => {
    const server = stubServer({
      ...base,
      'GET /api/cascades': { status: 500, body: {} },
      [`PUT /api/product-access/products/${productId}`]: { body: { version: 2, status: 'queued' } },
    })
    renderApp(<ProductAccessDialog directBindings={[{ id: bindingId, profileName: 'vless-1', port: 443, nodeId: 'node-1' }]} onClose={() => undefined} />)
    await screen.findByText(/Список каскадов недоступен/)
    expect((screen.getByRole('button', { name: 'Добавить вход' }) as HTMLButtonElement).disabled).toBe(true)
    await userEvent.click(screen.getAllByRole('button', { name: 'Выбрать' })[0]!)
    await userEvent.click(screen.getByRole('button', { name: 'Отключить продукт' }))
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByRole('status')
    expect(server.writes()).toHaveLength(1)
  })

  it('clears deny/revoke when assignment target fields are edited and states the exact action', async () => {
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getByRole('button', { name: 'Новое назначение' }))
    const target = screen.getByLabelText('userId')
    await userEvent.type(target, '44444444-4444-4444-8444-444444444444')
    await userEvent.click(screen.getByRole('checkbox', { name: 'Отозвать' }))
    await userEvent.clear(target)
    await userEvent.type(target, '55555555-5555-4555-8555-555555555555')
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить назначение' }))
    expect(screen.getByText(/разрешить в панели/)).toBeTruthy()
    expect(screen.queryByText(/отозвать навсегда/)).toBeNull()
  })

  it('rechecks cascade eligibility at confirmation and sends no PUT after an intervening change', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
    let changed = false
    const server = stubServer({
      ...base,
      'GET /api/cascades': () => ({ body: { cascades: changed
        ? [{ enabled: true, positions: [{ position: 0, nodeIds: ['node-1'] }], hops: [] }]
        : [],
      } }),
      [`PUT /api/product-access/products/${productId}`]: { body: { version: 2, status: 'queued' } },
    })
    renderApp(<ProductAccessDialog directBindings={[{ id: bindingId, profileName: 'vless-1', port: 443, nodeId: 'node-1' }]} onClose={() => undefined} />, { client })
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getAllByRole('button', { name: 'Выбрать' })[0]!)
    await userEvent.type(screen.getByLabelText('UUID привязок прямых Xray-входов'), bindingId)
    await userEvent.click(screen.getByRole('button', { name: 'Сохранить набор' }))
    changed = true
    await client.refetchQueries({ queryKey: ['product-access-cascades'] })
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByText(/Каскады изменились/)
    expect(server.writes()).toHaveLength(0)
  })

  it('renders lease assignments as read-only without exposing closed identifiers or inventing expiry', async () => {
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    expect(screen.getAllByText('Персональное назначение')).toHaveLength(2)
    expect(screen.getByText('Подтверждение аренды отсутствует.')).toBeTruthy()
    expect(screen.getByText('Подтверждение аренды есть; это только состояние проверки.')).toBeTruthy()
    expect(screen.getAllByText(/Срок не передан API/)).toHaveLength(2)
    expect(screen.getAllByRole('button', { name: 'Отозвать персональный выход' })).toHaveLength(2)
    expect(screen.queryAllByRole('button', { name: 'Только чтение' })).toHaveLength(0)
    expect(screen.queryByText(assignmentId)).toBeNull()
    expect(screen.queryByText('44444444-4444-4444-8444-444444444444')).toBeNull()
    expect(screen.queryByText('66666666-6666-4666-8666-666666666666')).toBeNull()
    expect(screen.queryByText(/expires|истекает/i)).toBeNull()
  })

  it('attaches an explicitly entered confirmed lease only to an ordinary user grant', async () => {
    const ordinaryId = '99999999-9999-4999-8999-999999999999'
    const leaseId = 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa'
    const server = stubServer({
      ...base,
      'GET /api/product-access/availability': { body: { products: [], assignments: [{ id: ordinaryId, version: 2, productId, userId: '44444444-4444-4444-8444-444444444444', denied: false, revoked: false }] } },
      [`PUT /api/product-access/assignments/${ordinaryId}/personal-source`]: { body: { version: 3, status: 'queued' } },
    })
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getAllByRole('button', { name: 'Выбрать' })[0]!)
    await userEvent.type(screen.getByLabelText('ID подтверждённой аренды'), leaseId)
    await userEvent.type(screen.getByLabelText('Версия аренды'), '7')
    await userEvent.click(screen.getByRole('button', { name: 'Подключить персональный выход' }))
    expect(screen.getByText(/Агент проверит её отдельно/)).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByRole('status')
    expect(server.writes()[0]?.body).toEqual({ action: 'attach', expectedVersion: 2, leaseId, leaseVersion: 7 })
  })

  it('offers only final revoke for an existing private assignment', async () => {
    const server = stubServer({
      ...base,
      [`PUT /api/product-access/assignments/${assignmentId}/personal-source`]: { body: { version: 5, status: 'queued' } },
    })
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getAllByRole('button', { name: 'Отозвать персональный выход' })[0]!)
    expect(screen.getByText(/Окончательно отозвать персональный выход/)).toBeTruthy()
    await userEvent.click(screen.getByRole('button', { name: 'Подтвердить' }))
    await screen.findByRole('status')
    expect(server.writes()[0]?.body).toEqual({ action: 'revoke', expectedVersion: 4 })
  })

  it('keeps personal-source attach disabled for invalid UUID and non-positive or non-numeric lease versions', async () => {
    const ordinaryId = '99999999-9999-4999-8999-999999999999'
    stubServer({
      ...base,
      'GET /api/product-access/availability': { body: { products: [], assignments: [{ id: ordinaryId, version: 2, productId, userId: '44444444-4444-4444-8444-444444444444', denied: false, revoked: false }] } },
    })
    renderApp(<ProductAccessDialog directBindings={[]} onClose={() => undefined} />)
    await screen.findByText('Привязки продукта')
    await userEvent.click(screen.getAllByRole('button', { name: 'Выбрать' })[0]!)
    const attach = screen.getByRole('button', { name: 'Подключить персональный выход' }) as HTMLButtonElement
    const leaseId = screen.getByLabelText('ID подтверждённой аренды')
    const leaseVersion = screen.getByLabelText('Версия аренды')
    await userEvent.type(leaseId, 'not-a-uuid')
    await userEvent.type(leaseVersion, '0')
    expect(attach.disabled).toBe(true)
    await userEvent.clear(leaseId)
    await userEvent.type(leaseId, 'aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa')
    await userEvent.clear(leaseVersion)
    await userEvent.type(leaseVersion, 'abc')
    expect(attach.disabled).toBe(true)
    await userEvent.clear(leaseVersion)
    await userEvent.type(leaseVersion, '7')
    expect(attach.disabled).toBe(false)
    expect(screen.queryByRole('button', { name: 'Подтвердить' })).toBeNull()
  })
})
