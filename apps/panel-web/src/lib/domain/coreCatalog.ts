import type { CoreArch } from '@iceslab/shared'
import { request } from '@/lib/net/client'
import { arr, nullable, obj, str } from '@/lib/net/parse'

export const coreCatalogRoot = '/api/core-releases'
export const coreCatalogPath = (id: string) => coreCatalogRoot + '/' + encodeURIComponent(id)
export const choicesQueryKey = ['core-catalog-choices'] as const
const choices = obj({ recommended: nullable(str), releases: arr(obj({ label: str, version: str, arches: arr(str) })) })
export const getCoreChoices = (id: string, arch?: CoreArch) =>
  request(coreCatalogPath(id) + '/choices', choices, { params: { arch } })
