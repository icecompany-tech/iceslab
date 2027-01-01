import { ApiError, isApiError } from '@/lib/net/errors'
import { requestLoose } from '@/lib/net/client'

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i

export type NonEmptyUuidList = readonly [string, ...string[]]

export interface ProductAccessProduct {
  id: string
  version: number
  bindingIds: string[]
}

export interface ProductAccessAssignment {
  id: string
  version: number
  productId: string
  userId?: string
  squadId?: string
  leaseVerified?: boolean
  dedicatedSource?: boolean
  sharedSource?: boolean
  denied: boolean
  revoked: boolean
}

export interface ProductAccessSnapshot {
  products: ProductAccessProduct[]
  assignments: ProductAccessAssignment[]
}

export interface SharedPoolCandidate {
  addressId: string
  weight: number
  softLimit: number
  hardLimit: number
  healthy: boolean
  confirmed: boolean
  assigned: number
  /** True only when the reserved address conflicts with a VPS lease. */
  dedicatedConflict?: boolean
}

export interface SharedPoolAssignment {
  userId: string
  squadId: string
  addressId: string
}

export interface SharedPoolSnapshot {
  productId: string
  nodeId: string
  revision: number
  candidates: SharedPoolCandidate[]
  assignments: SharedPoolAssignment[]
}

export interface SharedPoolRecoveryMove {
  userId: string
  fromAddressId: string
  toAddressId: string
}

export interface SharedPoolRecoveryResult {
  revision: number
  digest: string
  moves: SharedPoolRecoveryMove[]
}

export type SharedPoolRecoveryInput =
  | { action: 'preview'; expectedRevision: number; failedAddressId: string }
  | { action: 'commit'; expectedRevision: number; failedAddressId: string; digest: string; batchSize: number }

export type SharedPoolCandidateInput = {
  addressId: string
  weight: number
  softLimit?: number
  hardLimit?: number
}

export type SharedPoolWriteInput =
  | { action: 'configure'; expectedRevision: number; softLimit: number; hardLimit: number; candidates: SharedPoolCandidateInput[] }
  | { action: 'assign'; expectedRevision: number; userId: string; squadId: string }
  | { action: 'revoke'; expectedRevision: number; userId: string }

/** Lease-bearing/private assignments are material checks only; the ordinary admin PUT is forbidden. */
export function canEditProductAccessAssignment(assignment: ProductAccessAssignment): boolean {
  return assignment.sharedSource !== true && assignment.leaseVerified === undefined && !assignment.revoked
}

export interface ProductAccessWriteResult {
  version: number
  status: 'queued'
}

export interface UpdateProductAccessProductInput {
  expectedVersion: number
  bindingIds: NonEmptyUuidList
}

type AssignmentTarget = { userId: string; squadId?: never } | { squadId: string; userId?: never }

export type UpdateProductAccessAssignmentInput = {
  expectedVersion: number
  productId: string
  denied: boolean
  revoked: boolean
} & AssignmentTarget

export type ProductAccessPersonalSourceInput =
  | { action: 'attach'; expectedVersion: number; leaseId: string; leaseVersion: number }
  | { action: 'attachShared'; expectedVersion: number; expectedRevision: number; addressId: string }
  | { action: 'revoke'; expectedVersion: number }

function fail(message: string): never {
  throw new TypeError(message)
}

function uuid(value: string, name: string): string {
  if (!UUID.test(value)) fail(`${name} must be a UUID`)
  return value.toLowerCase()
}

export function isProductAccessUuid(value: string): boolean {
  return UUID.test(value.trim())
}

function version(value: unknown, name: string): number {
  if (typeof value !== 'number' || !Number.isSafeInteger(value) || value < 0) fail(`${name} must be a non-negative safe integer`)
  return value
}

function positiveVersion(value: number, name: string): number {
  const parsed = version(value, name)
  if (parsed <= 0) fail(`${name} must be positive`)
  return parsed
}

function record(value: unknown, name: string): Record<string, unknown> {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) fail(`${name} must be an object`)
  return value as Record<string, unknown>
}

function parsedSnapshot(value: unknown, allowDedicatedSource: boolean): ProductAccessSnapshot {
  try {
    const root = record(value, 'product access response')
    const parseProduct = (item: unknown): ProductAccessProduct => {
      const product = record(item, 'product')
      if (!Array.isArray(product.bindingIds) || !product.bindingIds.every((id) => typeof id === 'string' && UUID.test(id))) fail('product bindingIds must contain UUIDs')
      return { id: uuid(String(product.id), 'product id'), version: version(product.version, 'product version'), bindingIds: [...product.bindingIds] }
    }
    const parseAssignment = (item: unknown): ProductAccessAssignment => {
      const assignment = record(item, 'assignment')
      const hasUser = typeof assignment.userId === 'string'
      const hasSquad = typeof assignment.squadId === 'string'
      if (hasUser === hasSquad) fail('assignment must target exactly one user or squad')
      if (typeof assignment.denied !== 'boolean' || typeof assignment.revoked !== 'boolean') fail('assignment denied/revoked must be boolean')
      if (assignment.leaseVerified !== undefined && typeof assignment.leaseVerified !== 'boolean') fail('assignment leaseVerified must be boolean')
      if (assignment.dedicatedSource !== undefined && !allowDedicatedSource) fail('assignment dedicatedSource is not present on the legacy snapshot')
      if (assignment.dedicatedSource !== undefined && typeof assignment.dedicatedSource !== 'boolean') fail('assignment dedicatedSource must be boolean')
      if (assignment.sharedSource !== undefined && typeof assignment.sharedSource !== 'boolean') fail('assignment sharedSource must be boolean')
      return {
        id: uuid(String(assignment.id), 'assignment id'),
        version: version(assignment.version, 'assignment version'),
        productId: uuid(String(assignment.productId), 'assignment productId'),
        ...(hasUser ? { userId: uuid(assignment.userId as string, 'assignment userId') } : { squadId: uuid(assignment.squadId as string, 'assignment squadId') }),
      ...(assignment.leaseVerified === undefined ? {} : { leaseVerified: assignment.leaseVerified }),
      ...(assignment.dedicatedSource === undefined ? {} : { dedicatedSource: assignment.dedicatedSource }),
      ...(assignment.sharedSource === undefined ? {} : { sharedSource: assignment.sharedSource }),
        denied: assignment.denied,
        revoked: assignment.revoked,
      }
    }
    if (!Array.isArray(root.products) || !Array.isArray(root.assignments)) fail('product access response must contain products and assignments')
    return { products: root.products.map(parseProduct), assignments: root.assignments.map(parseAssignment) }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function parsedWrite(value: unknown): ProductAccessWriteResult {
  try {
    const root = record(value, 'product access write response')
    if (root.status !== 'queued') fail('product access write status must be queued')
    return { version: version(root.version, 'write version'), status: 'queued' }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function limit(value: unknown, name: string, max: number): number {
  const parsed = version(value, name)
  if (parsed < 1 || parsed > max) fail(`${name} must be between 1 and ${max}`)
  return parsed
}

function nodeId(value: unknown): string {
  if (typeof value !== 'string' || value.trim() === '' || /[/?#\\]/.test(value) || [...value].some((character) => {
    const code = character.charCodeAt(0)
    return code < 0x20 || code === 0x7f
  })) fail('nodeId must be a safe non-empty string')
  return value
}

function parsedSharedPool(value: unknown): SharedPoolSnapshot {
  try {
    const root = record(value, 'shared pool response')
    if (!Array.isArray(root.candidates) || !Array.isArray(root.assignments)) fail('shared pool response must contain candidates and assignments')
    const candidates = root.candidates.map((item) => {
      const candidate = record(item, 'shared pool candidate')
      if (typeof candidate.healthy !== 'boolean' || typeof candidate.confirmed !== 'boolean') fail('shared pool candidate health flags must be boolean')
      if (candidate.dedicatedConflict !== undefined && typeof candidate.dedicatedConflict !== 'boolean') fail('shared pool candidate dedicatedConflict must be boolean')
      return {
        addressId: uuid(String(candidate.addressId), 'addressId'),
        weight: limit(candidate.weight, 'weight', 1000),
        softLimit: limit(candidate.softLimit, 'softLimit', 1_000_000),
        hardLimit: limit(candidate.hardLimit, 'hardLimit', 1_000_000),
        healthy: candidate.healthy,
        confirmed: candidate.confirmed,
        assigned: version(candidate.assigned, 'assigned'),
        ...(candidate.dedicatedConflict === undefined ? {} : { dedicatedConflict: candidate.dedicatedConflict }),
      }
    })
    const assignments = root.assignments.map((item) => {
      const assignment = record(item, 'shared pool assignment')
      return {
        userId: uuid(String(assignment.userId), 'userId'),
        squadId: uuid(String(assignment.squadId), 'squadId'),
        addressId: uuid(String(assignment.addressId), 'addressId'),
      }
    })
    return {
      productId: uuid(String(root.productId), 'productId'),
      nodeId: nodeId(root.nodeId),
      revision: version(root.revision, 'revision'),
      candidates,
      assignments,
    }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function sharedPoolPath(id: string): string {
  return `/api/product-access/products/${encodeURIComponent(uuid(id, 'product id'))}/shared-pool`
}

function sharedPoolAvailabilityPath(id: string): string {
  return `${sharedPoolPath(id)}/availability`
}

function recoveryPath(id: string): string {
  return `${sharedPoolPath(id)}/recovery`
}

function safeDigest(value: unknown): string {
  if (typeof value !== 'string' || value.length === 0 || value.length > 512 || [...value].some((character) => character.charCodeAt(0) < 0x20 || character.charCodeAt(0) === 0x7f)) fail('recovery digest must be a safe non-empty string')
  return value
}

function parsedRecovery(value: unknown): SharedPoolRecoveryResult {
  try {
    const root = record(value, 'shared pool recovery response')
    if (!Array.isArray(root.moves)) fail('shared pool recovery moves must be an array')
    const moves = root.moves.map((item) => {
      const move = record(item, 'shared pool recovery move')
      return {
        userId: uuid(String(move.userId), 'recovery userId'),
        fromAddressId: uuid(String(move.fromAddressId), 'recovery fromAddressId'),
        toAddressId: uuid(String(move.toAddressId), 'recovery toAddressId'),
      }
    })
    return { revision: version(root.revision, 'recovery revision'), digest: safeDigest(root.digest), moves }
  } catch (error) {
    if (error instanceof TypeError) throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: error.message, body: value })
    throw error
  }
}

function validateRecoveryInput(input: SharedPoolRecoveryInput): Record<string, unknown> {
  const expectedRevision = version(input.expectedRevision, 'expectedRevision')
  const failedAddressId = uuid(input.failedAddressId, 'failedAddressId')
  if (input.action === 'preview') return { action: 'preview', expectedRevision, failedAddressId }
  const batchSize = limit(input.batchSize, 'batchSize', 25)
  return { action: 'commit', expectedRevision, failedAddressId, digest: safeDigest(input.digest), batchSize }
}

function validateSharedPoolInput(input: SharedPoolWriteInput): Record<string, unknown> {
  const expectedRevision = version(input.expectedRevision, 'expectedRevision')
  if (input.action === 'configure') {
    const softLimit = limit(input.softLimit, 'softLimit', 1_000_000)
    const hardLimit = limit(input.hardLimit, 'hardLimit', 1_000_000)
    if (softLimit > hardLimit) fail('softLimit must not exceed hardLimit')
    if (!Array.isArray(input.candidates) || (input.candidates.length === 0 && expectedRevision === 0)) fail('candidates must not be empty for a new pool')
    const seen = new Set<string>()
    const candidates = input.candidates.map((candidate) => {
      const addressId = uuid(candidate.addressId, 'addressId')
      if (seen.has(addressId)) fail('candidate addressId must be unique')
      seen.add(addressId)
      const weight = limit(candidate.weight, 'weight', 1000)
      const hasSoft = candidate.softLimit !== undefined
      const hasHard = candidate.hardLimit !== undefined
      if (hasSoft !== hasHard) fail('candidate softLimit and hardLimit must be provided together')
      const result: Record<string, unknown> = { addressId, weight }
      if (hasSoft && hasHard) {
        const candidateSoft = limit(candidate.softLimit, 'candidate softLimit', 1_000_000)
        const candidateHard = limit(candidate.hardLimit, 'candidate hardLimit', 1_000_000)
        if (candidateSoft > candidateHard) fail('candidate softLimit must not exceed hardLimit')
        result.softLimit = candidateSoft
        result.hardLimit = candidateHard
      }
      return result
    })
    return { action: input.action, expectedRevision, softLimit, hardLimit, candidates }
  }
  if (input.action === 'assign') {
    return { action: input.action, expectedRevision, userId: uuid(input.userId, 'userId'), squadId: uuid(input.squadId, 'squadId') }
  }
  return { action: input.action, expectedRevision, userId: uuid(input.userId, 'userId') }
}

function expected(value: number): number {
  return version(value, 'expectedVersion')
}

function productPath(id: string): string {
  return `/api/product-access/products/${encodeURIComponent(uuid(id, 'product id'))}`
}

function assignmentPath(id: string): string {
  return `/api/product-access/assignments/${encodeURIComponent(uuid(id, 'assignment id'))}`
}

function personalSourcePath(id: string): string {
  return `${assignmentPath(id)}/personal-source`
}

function validateBindingIds(bindingIds: readonly string[], allowEmpty: boolean): string[] {
  if (!allowEmpty && bindingIds.length === 0) fail('bindingIds must not be empty; use clearProductAccessProduct explicitly')
  return bindingIds.map((id) => uuid(id, 'binding id'))
}

function validateAssignment(input: UpdateProductAccessAssignmentInput) {
  expected(input.expectedVersion)
  uuid(input.productId, 'productId')
  if (typeof input.denied !== 'boolean' || typeof input.revoked !== 'boolean') fail('denied/revoked must be boolean')
  const hasUser = typeof input.userId === 'string'
  const hasSquad = typeof input.squadId === 'string'
  if (hasUser === hasSquad) fail('assignment must target exactly one user or squad')
  if (hasUser) uuid(input.userId, 'userId')
  if (hasSquad) uuid(input.squadId, 'squadId')
}

/** GET is read-only; no retry or hidden fallback is performed here. */
export async function getProductAccess(): Promise<ProductAccessSnapshot> {
  return parsedSnapshot(await requestLoose('/api/product-access'), false)
}

/** Availability snapshot may expose dedicatedSource; the legacy endpoint intentionally does not. */
export async function getProductAccessAvailability(): Promise<ProductAccessSnapshot> {
  return parsedSnapshot(await requestLoose('/api/product-access/availability'), true)
}

/** Read-only shared address reserve for one eligible direct product. */
export async function getSharedProductPool(productId: string): Promise<SharedPoolSnapshot> {
  return parsedSharedPool(await requestLoose(sharedPoolPath(productId)))
}

/** Availability extends the closed legacy snapshot with the optional dedicated-conflict marker. */
export async function getSharedProductPoolAvailability(productId: string): Promise<SharedPoolSnapshot> {
  return parsedSharedPool(await requestLoose(sharedPoolAvailabilityPath(productId)))
}

/** Shared-pool writes are explicit same-origin admin actions; 409 is not retried. */
export async function updateSharedProductPool(productId: string, input: SharedPoolWriteInput): Promise<SharedPoolSnapshot> {
  return parsedSharedPool(await requestLoose(sharedPoolPath(productId), { method: 'PUT', body: validateSharedPoolInput(input) }))
}

/** Recovery is always an explicit preview or one committed batch; no retry or implicit follow-up is performed. */
export async function recoverSharedProductPool(productId: string, input: SharedPoolRecoveryInput): Promise<SharedPoolRecoveryResult> {
  const result = parsedRecovery(await requestLoose(recoveryPath(productId), { method: 'POST', body: validateRecoveryInput(input) }))
  if (input.action === 'commit' && (result.digest !== input.digest || result.revision <= input.expectedRevision)) {
    throw new ApiError({ status: 200, code: 'BAD_RESPONSE', serverMessage: 'recovery commit response does not confirm the requested digest and revision', body: result })
  }
  return result
}

/** A normal product update requires at least one binding. */
export async function updateProductAccessProduct(id: string, input: UpdateProductAccessProductInput): Promise<ProductAccessWriteResult> {
  const body = { expectedVersion: expected(input.expectedVersion), bindingIds: validateBindingIds(input.bindingIds, false) }
  return parsedWrite(await requestLoose(productPath(id), { method: 'PUT', body }))
}

/** Clearing all bindings is intentional and must use this explicit operation. */
export async function clearProductAccessProduct(id: string, expectedVersion: number): Promise<ProductAccessWriteResult> {
  const body = { expectedVersion: expected(expectedVersion), bindingIds: validateBindingIds([], true) }
  return parsedWrite(await requestLoose(productPath(id), { method: 'PUT', body }))
}

export async function updateProductAccessAssignment(id: string, input: UpdateProductAccessAssignmentInput): Promise<ProductAccessWriteResult> {
  validateAssignment(input)
  const body = input.userId !== undefined
    ? { expectedVersion: input.expectedVersion, productId: uuid(input.productId, 'productId'), userId: uuid(input.userId, 'userId'), denied: input.denied, revoked: input.revoked }
    : { expectedVersion: input.expectedVersion, productId: uuid(input.productId, 'productId'), squadId: uuid(input.squadId!, 'squadId'), denied: input.denied, revoked: input.revoked }
  return parsedWrite(await requestLoose(assignmentPath(id), { method: 'PUT', body }))
}

/** Explicit personal-source attach/revoke. Ordinary assignment updates never carry lease material. */
export async function updateProductAccessPersonalSource(id: string, input: ProductAccessPersonalSourceInput): Promise<ProductAccessWriteResult> {
  const body = input.action === 'attach'
    ? { action: 'attach' as const, expectedVersion: positiveVersion(input.expectedVersion, 'expectedVersion'), leaseId: uuid(input.leaseId, 'leaseId'), leaseVersion: positiveVersion(input.leaseVersion, 'leaseVersion') }
    : input.action === 'attachShared'
      ? { action: 'attachShared' as const, expectedVersion: positiveVersion(input.expectedVersion, 'expectedVersion'), expectedRevision: positiveVersion(input.expectedRevision, 'expectedRevision'), addressId: uuid(input.addressId, 'addressId') }
    : { action: 'revoke' as const, expectedVersion: positiveVersion(input.expectedVersion, 'expectedVersion') }
  return parsedWrite(await requestLoose(personalSourcePath(id), { method: 'PUT', body }))
}

/** 409 is surfaced unchanged and is never retried by this client. */
export function isProductAccessConflict(error: unknown): boolean {
  return isApiError(error) && error.status === 409
}

export function productAccessBadResponse(error: unknown): boolean {
  return isApiError(error) && error.code === 'BAD_RESPONSE'
}

export { ApiError }
