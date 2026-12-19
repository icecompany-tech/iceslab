import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { getProfileFormats } from '@/lib/old/formats'
import { createBulkHosts, createHost, deleteHost, getHostFreshness, previewBulkHosts, reorderHosts, updateHost, type BulkHostPlan, type BulkHostPortRange, type CreateHostInput, type UpdateHostInput } from '@/lib/old/hosts'
import { listAllNodes } from '@/lib/old/nodes'
import { checkNodePort } from '@/lib/net/portCheck'
import { getProfileHostFields, listProfiles } from '@/lib/old/profiles'
import { listSquads, updateSquad } from '@/lib/old/squads'
import type { Transport } from '@iceslab/shared'

const POLL_MS = 30_000

export { useHostsList, useBindingsList } from '@/lib/domain/hostInventory'
export const useFleet = () => useQuery({ queryKey: ['fleet'], queryFn: () => listAllNodes(), refetchInterval: POLL_MS })
export const useProfilesList = () => useQuery({ queryKey: ['profiles'], queryFn: () => listProfiles() })
export const useOldSquads = () => useQuery({ queryKey: ['old-squads'], queryFn: listSquads })

export function useHostFields(profileId: string | null) {
  return useQuery({ queryKey: ['profile-host-fields', profileId], queryFn: () => getProfileHostFields(profileId ?? ''), enabled: profileId !== null })
}

export function useHostFormats(profileId: string | null, layer: 'default' | 'tls' | 'none') {
  return useQuery({ queryKey: ['profile-formats', profileId, layer], queryFn: () => getProfileFormats(profileId ?? '', layer), enabled: profileId !== null })
}

export const useFreshness = (id: string, enabled: boolean) => useQuery({ queryKey: ['host-freshness', id], queryFn: () => getHostFreshness(id), enabled, retry: false })

export function usePortCheck(nodeId: string | null, port: number | '', transport: Transport, exceptBindingId: string | undefined, enabled: boolean) {
  return useQuery({
    // Every mutable choice is part of the key. React Query therefore keeps a
    // late answer for the old node/port in its old cache entry; HostFormPage
    // also ignores data while the current key is fetching.
    queryKey: ['port-check', nodeId, port, transport, exceptBindingId],
    queryFn: () => checkNodePort(nodeId ?? '', { port: Number(port), transport, exceptBindingId }),
    enabled: enabled && nodeId !== null && port !== '',
    retry: false,
  })
}

function useRefresh() {
  const client = useQueryClient()
  return () => {
    void client.invalidateQueries({ queryKey: ['hosts'] })
    void client.invalidateQueries({ queryKey: ['bindings'] })
  }
}

export function useCreateHost() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (input: CreateHostInput) => createHost(input), onSuccess: refresh })
}

export function useUpdateHost(id: string) {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (input: UpdateHostInput) => updateHost(id, input), onSuccess: refresh })
}

export function useDeleteHost() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (id: string) => deleteHost(id), onSuccess: refresh })
}

export function useReorderHosts() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (ids: string[]) => reorderHosts(ids), onSettled: refresh })
}

export function usePreviewBulkHosts() {
  return useMutation({ mutationFn: ({ items, portRange }: { items: CreateHostInput[]; portRange?: BulkHostPortRange }) => previewBulkHosts(items, portRange) })
}

export function useCreateBulkHosts() {
  const refresh = useRefresh()
  return useMutation({
    mutationFn: ({ items, planHash, portRange }: { items: CreateHostInput[]; planHash: string; portRange?: BulkHostPortRange }) => createBulkHosts(items, planHash, portRange),
    onSuccess: refresh,
  })
}

export type { BulkHostPlan }

export interface GrantFailure {
  id: string
  name: string
  message: string
}

/**
 * The "hand to squads" step until Bk-124: a second request per squad, each read fresh first so a
 * neighbour's edit is not overwritten. The host stands whatever happens here; a failure is named.
 */
export function useGrantHost() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: async ({ hostId, profileId, targets, bodyOf, say, missing }: { hostId: string; profileId: string; targets: Pick<GrantFailure, 'id' | 'name'>[]; missing: string; bodyOf: (squad: { id: string; hostIds: string[]; profileIds: string[] }, hostId: string, profileId: string) => { hostIds?: string[]; profileIds?: string[] } | null; say: (err: unknown) => string }): Promise<GrantFailure[]> => {
      const { squads } = await listSquads()
      const failures: GrantFailure[] = []
      for (const { id, name } of targets) {
        const squad = squads.find((s) => s.id === id)
        if (!squad) {
          failures.push({ id, name, message: missing })
          continue
        }
        const body = bodyOf(squad, hostId, profileId)
        if (!body) continue
        try {
          await updateSquad(squad.id, body)
        } catch (err) {
          failures.push({ id, name: squad.name, message: say(err) })
        }
      }
      return failures
    },
    onSettled: () => {
      void client.invalidateQueries({ queryKey: ['old-squads'] })
      void client.invalidateQueries({ queryKey: ['squads'] })
    },
  })
}
