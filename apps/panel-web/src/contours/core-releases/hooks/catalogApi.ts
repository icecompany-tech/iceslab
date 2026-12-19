import { request } from '@/lib/net/client'
import { coreCatalogPath, coreCatalogRoot, type ManagedAdapter } from '@/lib/domain/coreCatalog'
import { arr, bool, maybe, nullable, num, obj, oneOf, optional, str } from '@/lib/net/parse'
import { arches, inventoryRow } from '@/contours/core-releases/api'

export const managedKey = (id: string) => ['core-release-catalog', id] as const
const arch = oneOf(arches)
export const visibilities = ['always', 'auto', 'hidden'] as const
export type Visibility = typeof visibilities[number]
const visibility = oneOf(visibilities)
const assetState = { arch, file: str, verified: bool, issue: nullable(str) }
const asset = obj({ ...assetState, sha256: nullable(str), url: maybe(str) })
const settings = obj({ repository: nullable(str), enabled: bool, prereleases: bool, intervalHours: num, arches: arr(arch) })
const release = obj({
  version: str, tag: nullable(str), repository: nullable(str), origin: oneOf(['builtin', 'manual', 'auto', 'discovered', 'custom']),
  visibility, compatible: bool, visibleArches: arr(arch),
  assets: arr(asset),
})
const catalog = obj({
  settings, recommended: nullable(str), checkedAt: nullable(str), nextCheckAt: nullable(str), lastError: nullable(str), releases: arr(release),
  lastRun: maybe(obj({ at: str, releases: arr(obj({ version: str, assets: arr(obj(assetState)) })) })),
  importResult: optional(obj({ version: str, assets: arr(asset) })),
  versionCeiling: maybe(str),
})
const upstream = obj({ releases: arr(obj({ version: str, tag: str, prerelease: bool, assets: arr(obj({ arch, file: str })) })) })
export type Architecture = typeof arches[number]
export type ManagedCatalog = ReturnType<typeof catalog>
export type ManagedSettings = ReturnType<typeof settings>
export type UpstreamRelease = ReturnType<typeof upstream>['releases'][number]
export const getManagedCatalog = (id: string) => request(coreCatalogPath(id), catalog)
export const getUpstream = (id: string) => request(coreCatalogPath(id) + '/upstream', upstream)
export const updateManaged = (id: string, path: string, method: 'PUT' | 'POST', body: unknown) =>
  request(coreCatalogPath(id) + path, catalog, { method, body, timeoutMs: 300000 })
export const createCore = (body: { name: string; adapter: ManagedAdapter; source: 'github' | 'custom'; repository?: string }) =>
  request(coreCatalogRoot, inventoryRow, { method: 'POST', body })
