import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { listCascades } from '@/lib/old/cascades'
import { listHosts } from '@/lib/old/hosts'
import { listNodePolicies } from '@/lib/old/nodePolicies'
import { listAllNodes } from '@/lib/old/nodes'
import { listBindings, listProfiles } from '@/lib/old/profiles'
import { listRoutePolicies, listRoutingPresets } from '@/lib/old/routePolicies'
import { createSquad, deleteSquad, listSquads, updateSquad, type CreateSquadInput, type UpdateSquadInput } from '@/lib/old/squads'
import { SQUADS_KEY } from '@/lib/domain/squads'

export const useOldSquads = () => useQuery({ queryKey: ['old-squads'], queryFn: listSquads })
export const useHostsAll = () => useQuery({ queryKey: ['hosts', 'all'], queryFn: () => listHosts() })
export const useBindingsAll = () => useQuery({ queryKey: ['bindings', 'all'], queryFn: () => listBindings() })
export const useProfilesAll = () => useQuery({ queryKey: ['profiles'], queryFn: () => listProfiles() })
export const useFleet = () => useQuery({ queryKey: ['fleet'], queryFn: () => listAllNodes() })
export const useCascadesAll = () => useQuery({ queryKey: ['cascades'], queryFn: listCascades })
export const useRoutePoliciesAll = () => useQuery({ queryKey: ['route-policies'], queryFn: listRoutePolicies })
export const useNodePoliciesAll = () => useQuery({ queryKey: ['node-policies'], queryFn: listNodePolicies })
export const usePresetsAll = () => useQuery({ queryKey: ['routing-presets'], queryFn: listRoutingPresets })

function useRefresh() {
  const client = useQueryClient()
  return () => {
    void client.invalidateQueries({ queryKey: ['old-squads'] })
    void client.invalidateQueries({ queryKey: SQUADS_KEY })
  }
}

export function useCreateSquad() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (input: CreateSquadInput) => createSquad(input), onSuccess: refresh })
}

export function useUpdateSquad(id: string) {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (input: UpdateSquadInput) => updateSquad(id, input), onSuccess: refresh })
}

export function useDeleteSquad() {
  const refresh = useRefresh()
  return useMutation({ mutationFn: (id: string) => deleteSquad(id), onSuccess: refresh })
}
