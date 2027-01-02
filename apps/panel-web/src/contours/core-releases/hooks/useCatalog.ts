import { useQuery } from '@tanstack/react-query'
import { request, requestVoid } from '@/lib/net/client'
import { obj, str } from '@/lib/net/parse'
import { listAllNodes, listRegions } from '@/lib/old/nodes'
import { arches, base, catalogKey, inventoryKey, read, readInventory } from '@/contours/core-releases/api'

export function useInventory(locale: string) {
  return useQuery({ queryKey: [...inventoryKey, locale], queryFn: () => request('/api/core-releases', readInventory, { params: { lang: locale } }), retry: false })
}
export function useCatalog() {
  return useQuery({ queryKey: catalogKey, queryFn: () => request(base, read), retry: false })
}
export function useCatalogNodes() {
  return useQuery({ queryKey: ['fleet'], queryFn: () => listAllNodes(), retry: false })
}
export function useCatalogRegions() {
  return useQuery({ queryKey: ['regions'], queryFn: listRegions, retry: false })
}
export function write(path: string, method: 'PUT' | 'POST', body: unknown) {
  return requestVoid(base + path, { method, body, timeoutMs: 300000 })
}
export function saveCustom(body: {
  id?: string; revision?: number; label: string; version: string; publish: boolean
  files: { arch: typeof arches[number]; file: string; sha256: string; url: string }[]
}) {
  return request(base + '/custom', obj({ id: str }), { method: 'POST', body, timeoutMs: 300000 })
}
