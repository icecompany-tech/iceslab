import { useQuery } from '@tanstack/react-query'
import { request } from '@/lib/net/client'
import { arr, nullable, obj, str } from '@/lib/net/parse'

export function useHysteriaReleases(enabled: boolean) {
  return useQuery({ queryKey: ['core-release-choices', 'hysteria'], enabled, retry: false,
    queryFn: () => request('/api/core-releases/hysteria/choices', obj({ recommended: nullable(str), releases: arr(obj({ label: str, version: str })) })) })
}
