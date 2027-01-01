import { describe, expect, it } from 'vitest'
import { stubServer } from '@/test/app'
import { clearProductAccessProduct, getProductAccess, getProductAccessAvailability, getSharedProductPool, getSharedProductPoolAvailability, isProductAccessConflict, productAccessBadResponse, recoverSharedProductPool, updateProductAccessAssignment, updateProductAccessPersonalSource, updateProductAccessProduct, updateSharedProductPool } from './productAccess'
import { isApiError } from '@/lib/net/errors'

const product = '11111111-1111-4111-8111-111111111111'
const assignment = '22222222-2222-4222-8222-222222222222'
const user = '33333333-3333-4333-8333-333333333333'
const squad = '44444444-4444-4444-8444-444444444444'
const binding = '55555555-5555-4555-8555-555555555555'
const address = '77777777-7777-4777-8777-777777777777'

const write = { version: 8, status: 'queued' }
const sharedPool = { productId: product, nodeId: 'node-1', revision: 3, candidates: [{ addressId: address, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }], assignments: [] }

describe('product access typed client', () => {
  it('parses the admin snapshot and preserves user/squad target shape', async () => {
    stubServer({ 'GET /api/product-access': { body: {
      products: [{ id: product, version: 4, bindingIds: [binding] }],
      assignments: [
        { id: assignment, version: 7, productId: product, userId: user, leaseVerified: false, denied: false, revoked: false },
        { id: '66666666-6666-4666-8666-666666666666', version: 2, productId: product, squadId: squad, denied: true, revoked: false },
      ],
    } } })
    await expect(getProductAccess()).resolves.toEqual({
      products: [{ id: product, version: 4, bindingIds: [binding] }],
      assignments: [
        { id: assignment, version: 7, productId: product, userId: user, leaseVerified: false, denied: false, revoked: false },
        { id: '66666666-6666-4666-8666-666666666666', version: 2, productId: product, squadId: squad, denied: true, revoked: false },
      ],
    })
  })

  it('preserves the explicit shared-ticket marker and rejects a non-boolean marker', async () => {
    stubServer({ 'GET /api/product-access': { body: {
      products: [{ id: product, version: 1, bindingIds: [] }],
      assignments: [{ id: assignment, version: 2, productId: product, userId: user, sharedSource: true, leaseVerified: false, denied: false, revoked: false }],
    } } })
    await expect(getProductAccess()).resolves.toMatchObject({ assignments: [{ sharedSource: true, leaseVerified: false }] })
    stubServer({ 'GET /api/product-access': { body: {
      products: [{ id: product, version: 1, bindingIds: [] }],
      assignments: [{ id: assignment, version: 2, productId: product, userId: user, sharedSource: 'yes', denied: false, revoked: false }],
    } } })
    await expect(getProductAccess()).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
  })

  it('preserves the dedicated-source marker from the product access snapshot', async () => {
    stubServer({ 'GET /api/product-access/availability': { body: {
      products: [{ id: product, version: 1, bindingIds: [] }],
      assignments: [{ id: assignment, version: 2, productId: product, userId: user, leaseVerified: false, dedicatedSource: true, denied: false, revoked: false }],
    } } })
    await expect(getProductAccessAvailability()).resolves.toMatchObject({ assignments: [{ dedicatedSource: true, leaseVerified: false }] })
    stubServer({ 'GET /api/product-access/availability': { body: {
      products: [{ id: product, version: 1, bindingIds: [] }],
      assignments: [{ id: assignment, version: 2, productId: product, userId: user, dedicatedSource: 'yes', denied: false, revoked: false }],
    } } })
    await expect(getProductAccessAvailability()).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
  })

  it('keeps the legacy snapshot closed to dedicatedSource', async () => {
    stubServer({ 'GET /api/product-access': { body: { products: [{ id: product, version: 1, bindingIds: [] }], assignments: [{ id: assignment, version: 2, productId: product, userId: user, dedicatedSource: true, denied: false, revoked: false }] } } })
    await expect(getProductAccess()).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
  })

  it('sends a non-empty product update and an explicit clear as separate operations', async () => {
    const s = stubServer({
      [`PUT /api/product-access/products/${product}`]: { body: write },
    })
    await updateProductAccessProduct(product, { expectedVersion: 4, bindingIds: [binding] })
    await clearProductAccessProduct(product, 5)
    expect(s.sent.map(({ method, path, body }) => ({ method, path, body }))).toEqual([
      { method: 'PUT', path: `/api/product-access/products/${product}`, body: { expectedVersion: 4, bindingIds: [binding] } },
      { method: 'PUT', path: `/api/product-access/products/${product}`, body: { expectedVersion: 5, bindingIds: [] } },
    ])
  })

  it('rejects accidental empty bindings and invalid assignment targets before fetch', async () => {
    const s = stubServer({})
    await expect(updateProductAccessProduct(product, { expectedVersion: 4, bindingIds: [] as never })).rejects.toThrow(/must not be empty/)
    await expect(updateProductAccessAssignment(assignment, { expectedVersion: 7, productId: product, userId: user, squadId: squad, denied: false, revoked: false } as never)).rejects.toThrow(/exactly one/)
    expect(s.sent).toHaveLength(0)
  })

  it('updates either a user or squad assignment with the exact body', async () => {
    const s = stubServer({ [`PUT /api/product-access/assignments/${assignment}`]: { body: write } })
    await updateProductAccessAssignment(assignment, { expectedVersion: 7, productId: product, userId: user, denied: false, revoked: true })
    await updateProductAccessAssignment(assignment, { expectedVersion: 8, productId: product, squadId: squad, denied: true, revoked: false })
    expect(s.sent[0]?.body).toEqual({ expectedVersion: 7, productId: product, userId: user, denied: false, revoked: true })
    expect(s.sent[1]?.body).toEqual({ expectedVersion: 8, productId: product, squadId: squad, denied: true, revoked: false })
  })

  it('surfaces one explicit 409 without retry and marks malformed responses', async () => {
    const s = stubServer({ [`PUT /api/product-access/products/${product}`]: { status: 409, body: { error: 'PRODUCT_ACCESS_CHANGED' } } })
    let error: unknown
    try { await updateProductAccessProduct(product, { expectedVersion: 4, bindingIds: [binding] }) } catch (caught) { error = caught }
    expect(isProductAccessConflict(error)).toBe(true)
    expect(s.sent).toHaveLength(1)
    const malformed = stubServer({ 'GET /api/product-access': { body: { products: [] } } })
    let malformedError: unknown
    try { await getProductAccess() } catch (caught) { malformedError = caught }
    expect(productAccessBadResponse(malformedError) && isApiError(malformedError)).toBe(true)
    expect(malformed.sent).toHaveLength(1)
  })

  it('requires JSON integer versions and accepts the new product version zero', async () => {
    stubServer({ 'GET /api/product-access': { body: { products: [{ id: product, version: 0, bindingIds: [] }], assignments: [] } } })
    await expect(getProductAccess()).resolves.toMatchObject({ products: [{ id: product, version: 0 }] })
    stubServer({ 'GET /api/product-access': { body: { products: [{ id: product, version: '1', bindingIds: [] }], assignments: [] } } })
    await expect(getProductAccess()).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
  })

  it('sends explicit personal-source attach and revoke bodies, rejecting non-positive versions', async () => {
    const s = stubServer({ [`PUT /api/product-access/assignments/${assignment}/personal-source`]: { body: write } })
    await updateProductAccessPersonalSource(assignment, { action: 'attach', expectedVersion: 1, leaseId: product, leaseVersion: 7 })
    await updateProductAccessPersonalSource(assignment, { action: 'attachShared', expectedVersion: 3, expectedRevision: 4, addressId: address })
    await updateProductAccessPersonalSource(assignment, { action: 'revoke', expectedVersion: 2 })
    expect(s.sent.map(({ body }) => body)).toEqual([
      { action: 'attach', expectedVersion: 1, leaseId: product, leaseVersion: 7 },
      { action: 'attachShared', expectedVersion: 3, expectedRevision: 4, addressId: address },
      { action: 'revoke', expectedVersion: 2 },
    ])
    await expect(updateProductAccessPersonalSource(assignment, { action: 'attach', expectedVersion: 0, leaseId: product, leaseVersion: 1 })).rejects.toThrow(/positive/)
    await expect(updateProductAccessPersonalSource(assignment, { action: 'attachShared', expectedVersion: 3, expectedRevision: 0, addressId: address })).rejects.toThrow(/positive/)
    expect(s.sent).toHaveLength(3)
  })

  it('reads the strict shared-pool snapshot and writes configure, assign and revoke bodies', async () => {
    const s = stubServer({
      [`GET /api/product-access/products/${product}/shared-pool`]: { body: { productId: product, nodeId: 'node-1', revision: 0, candidates: [{ addressId: address, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }], assignments: [{ userId: user, squadId: squad, addressId: address }] } },
      [`PUT /api/product-access/products/${product}/shared-pool`]: { body: sharedPool },
    })
    await expect(getSharedProductPool(product)).resolves.toEqual({ productId: product, nodeId: 'node-1', revision: 0, candidates: [{ addressId: address, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }], assignments: [{ userId: user, squadId: squad, addressId: address }] })
    await updateSharedProductPool(product, { action: 'configure', expectedRevision: 0, softLimit: 50, hardLimit: 100, candidates: [{ addressId: address, weight: 2 }] })
    await updateSharedProductPool(product, { action: 'assign', expectedRevision: 1, userId: user, squadId: squad })
    await updateSharedProductPool(product, { action: 'revoke', expectedRevision: 2, userId: user })
    expect(s.sent.map(({ method, path, body }) => ({ method, path, body }))).toEqual([
      { method: 'GET', path: `/api/product-access/products/${product}/shared-pool`, body: undefined },
      { method: 'PUT', path: `/api/product-access/products/${product}/shared-pool`, body: { action: 'configure', expectedRevision: 0, softLimit: 50, hardLimit: 100, candidates: [{ addressId: address, weight: 2 }] } },
      { method: 'PUT', path: `/api/product-access/products/${product}/shared-pool`, body: { action: 'assign', expectedRevision: 1, userId: user, squadId: squad } },
      { method: 'PUT', path: `/api/product-access/products/${product}/shared-pool`, body: { action: 'revoke', expectedRevision: 2, userId: user } },
    ])
  })

  it('parses dedicatedConflict strictly and preserves the optional flag only on availability', async () => {
    stubServer({ [`GET /api/product-access/products/${product}/shared-pool/availability`]: { body: { productId: product, nodeId: 'node-1', revision: 1, candidates: [{ addressId: address, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1, dedicatedConflict: true }], assignments: [] } } })
    await expect(getSharedProductPoolAvailability(product)).resolves.toMatchObject({ candidates: [{ dedicatedConflict: true }] })
    stubServer({ [`GET /api/product-access/products/${product}/shared-pool/availability`]: { body: { productId: product, nodeId: 'node-1', revision: 1, candidates: [{ addressId: address, weight: 1, softLimit: 50, hardLimit: 100, healthy: false, confirmed: true, assigned: 1, dedicatedConflict: 'yes' }], assignments: [] } } })
    await expect(getSharedProductPoolAvailability(product)).rejects.toMatchObject({ code: 'BAD_RESPONSE' })
  })

  it('rejects unsafe shared-pool configuration before sending', async () => {
    const s = stubServer({})
    await expect(updateSharedProductPool(product, { action: 'configure', expectedRevision: 0, softLimit: 50, hardLimit: 100, candidates: [{ addressId: address, weight: 0 }] })).rejects.toThrow(/weight/)
    await expect(updateSharedProductPool(product, { action: 'configure', expectedRevision: 0, softLimit: 101, hardLimit: 100, candidates: [{ addressId: address, weight: 1 }] })).rejects.toThrow(/softLimit/)
    await expect(updateSharedProductPool(product, { action: 'assign', expectedRevision: 1, userId: user } as never)).rejects.toThrow(/UUID/)
    expect(s.sent).toHaveLength(0)
  })

  it('posts recovery preview and a bounded commit with the exact digest', async () => {
    const s = stubServer({
      [`POST /api/product-access/products/${product}/shared-pool/recovery`]: request => ({ body: { revision: (request.body as { action: string }).action === 'commit' ? 4 : 3, digest: 'digest-1', moves: [{ userId: user, fromAddressId: address, toAddressId: binding }] } }),
    })
    await expect(recoverSharedProductPool(product, { action: 'preview', expectedRevision: 2, failedAddressId: address })).resolves.toEqual({ revision: 3, digest: 'digest-1', moves: [{ userId: user, fromAddressId: address, toAddressId: binding }] })
    await expect(recoverSharedProductPool(product, { action: 'commit', expectedRevision: 3, failedAddressId: address, digest: 'digest-1', batchSize: 1 })).resolves.toMatchObject({ revision: 4, digest: 'digest-1' })
    expect(s.sent.map(({ body }) => body)).toEqual([
      { action: 'preview', expectedRevision: 2, failedAddressId: address },
      { action: 'commit', expectedRevision: 3, failedAddressId: address, digest: 'digest-1', batchSize: 1 },
    ])
    await expect(recoverSharedProductPool(product, { action: 'commit', expectedRevision: 3, failedAddressId: address, digest: 'digest-1', batchSize: 26 })).rejects.toThrow(/batchSize/)
    expect(s.sent).toHaveLength(2)
  })
})
