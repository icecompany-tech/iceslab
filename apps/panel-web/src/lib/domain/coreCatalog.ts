import { CORE_ARCHES, type CoreArch, type CoreComponent } from '@iceslab/shared'
import { isApiError } from '@/lib/net/errors'
import { request } from '@/lib/net/client'
import { arr, nullable, obj, optional, str } from '@/lib/net/parse'

export const managedAdapters = ['xray', 'singbox', 'mieru', 'mtproto'] as const
export type ManagedAdapter = typeof managedAdapters[number]
export const catalogAdapters: Record<ManagedAdapter, {
  name: string; component: CoreComponent; repository: string; format: string; suffix?: string; arches: readonly CoreArch[]
}> = {
  xray: { name: 'Xray', component: 'xray', repository: 'XTLS/Xray-core', format: 'ZIP', arches: CORE_ARCHES },
  singbox: { name: 'sing-box', component: 'singbox', repository: 'icecompany-tech/core-builds', format: 'tar.gz · with_v2ray_api', arches: CORE_ARCHES },
  mieru: { name: 'Mieru', component: 'mita', repository: 'enfein/mieru', format: 'mita · .deb', suffix: '.deb', arches: ['amd64', 'arm64'] },
  mtproto: { name: 'MTProto (mtg)', component: 'mtg', repository: '9seconds/mtg', format: 'tar.gz', suffix: '.tar.gz', arches: CORE_ARCHES },
}
export const isManagedAdapter = (id: string | undefined): id is ManagedAdapter => id !== undefined && Object.hasOwn(catalogAdapters, id)
export const adapterName = (adapter: ManagedAdapter) => catalogAdapters[adapter].name

export const missingChoicesApi = (error: unknown, engine: string) =>
  isApiError(error) && (error.status === 404 || (engine !== 'xray' && isManagedAdapter(engine) && error.status === 400 && error.code === 'INVALID_RELEASE'))

export const coreCatalogRoot = '/api/core-releases'
export const coreCatalogPath = (id: string) => coreCatalogRoot + '/' + encodeURIComponent(id)
export const choicesQueryKey = ['core-catalog-choices'] as const
const choices = obj({
  recommended: nullable(str),
  releases: arr(obj({ label: str, version: str, arches: arr(str) })),
  sources: optional(arr(obj({ id: str, name: str }))),
})
export const getCoreChoices = (id: string, arch?: CoreArch, includeSources?: true) =>
  request(coreCatalogPath(id) + '/choices', choices, { params: { arch, includeSources } })
