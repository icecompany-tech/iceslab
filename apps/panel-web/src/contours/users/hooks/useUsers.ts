import { skipToken, keepPreviousData, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { parseBulkReport, parseDelivery, parseDevices, parseEndpoints, parseUser, parseUsersPage, type User } from '@/contours/users/lib/users'
import type { UserBodyFields } from '@/contours/users/lib/userBody'
import { OVERVIEW_KEY } from '@/lib/domain/overview'
import { isApiError, NO_ANSWER } from '@/lib/net/errors'
import { request, requestVoid } from '@/lib/net/client'
import { arr, nullable, obj, optional, str } from '@/lib/net/parse'
import { listHosts } from '@/lib/old/hosts'
import { listBindings, listProfiles } from '@/lib/old/profiles'

export const USERS_KEY = ['users'] as const

/** What the estimate for a new user is built from, under the keys the other screens use. */
export function useEstimateSources() {
  const profiles = useQuery({ queryKey: ['profiles'], queryFn: () => listProfiles() })
  const bindings = useQuery({ queryKey: ['bindings', 'all'], queryFn: () => listBindings() })
  const hosts = useQuery({ queryKey: ['hosts', 'all'], queryFn: () => listHosts() })
  return { profiles, bindings, hosts }
}

export type ListParams = Record<string, string | number>

export function useUsersList(params: ListParams) {
  return useQuery({
    queryKey: [...USERS_KEY, 'list', params],
    queryFn: () => request('/api/users', parseUsersPage, { params }),
    placeholderData: keepPreviousData,
    refetchInterval: 30_000,
  })
}

export function useUserTags() {
  return useQuery({ queryKey: [...USERS_KEY, 'tags'], queryFn: () => request('/api/users/tags', obj({ tags: arr(str) })).then((r) => r.tags), staleTime: 60_000 })
}

const parseStatus = obj({ panel: optional(obj({ publicUrl: optional(nullable(str)), subscriptionPathPrefix: optional(nullable(str)) })) })

/** Recheck both authorities just before an operator exports a personal card. */
export async function readCardSnapshot(id: string, protocol: string | null) {
  const opts = { cache: 'no-store', timeoutMs: 8000 } as const
  const base = '/api/users/' + encodeURIComponent(id)
  const [user, status, endpoints] = await Promise.all([
    request(base, parseUser, opts),
    request('/api/auth/status', parseStatus, opts),
    protocol === null ? null : request(base + '/endpoints', parseEndpoints, opts),
  ])
  return { user, panel: status.panel, endpoints: endpoints?.endpoints }
}

export function usePanelAddress() {
  return useQuery({ queryKey: ['auth', 'status', 'panel'], queryFn: () => request('/api/auth/status', parseStatus).then((r) => r.panel), staleTime: 300_000 })
}

export function useDelivery(id: string) {
  return useQuery({ queryKey: [...USERS_KEY, id, 'delivery'], queryFn: () => request(`/api/users/${id}/delivery`, parseDelivery).then((r) => r.routing ?? null) })
}

export function useEndpoints(id: string) {
  return useQuery({ queryKey: [...USERS_KEY, id, 'endpoints'], queryFn: () => request(`/api/users/${id}/endpoints`, parseEndpoints).then((r) => r.endpoints) })
}

export function useDevices(id: string) {
  return useQuery({
    queryKey: [...USERS_KEY, id, 'devices'],
    queryFn: () => request(`/api/users/${id}/hwid-devices`, parseDevices).then((r) => r.devices),
    refetchInterval: 30_000,
    refetchIntervalInBackground: false,
  })
}

/** After a write the list, the status chips and the open window read again. */
function useRefresh() {
  const client = useQueryClient()
  return () => {
    void client.invalidateQueries({ queryKey: USERS_KEY })
    void client.invalidateQueries({ queryKey: OVERVIEW_KEY })
  }
}

export function useUpdateUser(id: string) {
  const refresh = useRefresh()
  return useMutation({
    mutationFn: (body: UserBodyFields & { routingPreset?: null; customRoutingPresetId?: null }) => request(`/api/users/${id}`, parseUser, { method: 'PUT', body }),
    onSuccess: refresh,
  })
}

export function useCreateUser() {
  const refresh = useRefresh()
  return useMutation({
    mutationFn: (body: object) => request('/api/users', parseUser, { method: 'POST', body }),
    onSuccess: refresh,
  })
}

export type UserAction = 'reset-traffic' | 'revoke' | 'rotate-subscription' | 'reissue-credentials'

// Store IDs only. An unrelated list refresh or closing a dialog cannot
// resolve an unknown write. The operator must read that account again.
const REVIEW_KEY = ['subscription-review'] as const

export function useSubscriptionReview() {
  const { data = [] } = useQuery<string[]>({ queryKey: REVIEW_KEY, queryFn: skipToken, gcTime: Infinity })
  return data
}

export function useReadSubscription() {
  const client = useQueryClient()
  return useMutation({
    retry: false,
    mutationFn: async (id: string) => {
      const current = await request('/api/users/' + encodeURIComponent(id), parseUser, { cache: 'no-store', timeoutMs: 8000 })
      if (current.id !== id || !current.subscriptionToken) throw new Error('User readback failed')
      const lists = { queryKey: [...USERS_KEY, 'list'] }
      await client.cancelQueries(lists)
      client.setQueriesData<ReturnType<typeof parseUsersPage>>(lists, (page) =>
        page && { ...page, users: page.users.map((row) => row.id === id ? current : row) },
      )
      client.setQueryData<string[]>(REVIEW_KEY, (ids) => ids?.filter((value) => value !== id))
      void client.invalidateQueries({ queryKey: [...USERS_KEY, id] })
    },
  })
}

export function useUserAction() {
  const client = useQueryClient()
  const refresh = useRefresh()
  return useMutation({
    retry: false,
    mutationFn: async ({ user, action }: { user: Pick<User, 'id'>; action: UserAction }) => {
      const subscription = action !== 'reset-traffic'
      const result = await request(`/api/users/${user.id}/${action}`, parseUser,
        { method: 'POST', timeoutMs: subscription ? 15000 : undefined })
      if (result.id !== user.id) throw new Error('User mismatch')
      return result
    },
    onError: (error, { user, action }) => {
      if (action === 'reset-traffic') return
      if (isApiError(error) && error.status !== NO_ANSWER && error.status < 500
        && error.status !== 408 && error.code !== 'BAD_RESPONSE') return
      client.setQueryData<string[]>(REVIEW_KEY, (ids = []) => ids.includes(user.id) ? ids : [...ids, user.id])
    },
    onSuccess: refresh,
  })
}

export function useDeleteUser() {
  const refresh = useRefresh()
  return useMutation({
    mutationFn: (id: string) => requestVoid(`/api/users/${id}`, { method: 'DELETE' }),
    onSuccess: refresh,
  })
}

export function useBulkAccess() {
  const refresh = useRefresh()
  return useMutation({
    mutationFn: ({ userIds, action }: { userIds: string[]; action: 'enable' | 'disable' | 'delete' }) => request('/api/users/bulk', parseBulkReport, { method: 'POST', body: { userIds, action } }),
    onSuccess: refresh,
  })
}

export interface DeviceResetResult {
  done: number
  failed: number
}

/**
 * The old server drops devices one at a time: "Reset all" goes through them and tells the
 * real count, until Bk-118 gives one command (screens-map, 6.6).
 */
export function useResetDevices(userId: string) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: async (ids: readonly string[]): Promise<DeviceResetResult> => {
      const answers = await Promise.allSettled(ids.map((id) => requestVoid(`/api/hwid-devices/${id}`, { method: 'DELETE' })))
      const failed = answers.filter((a) => a.status === 'rejected').length
      return { done: answers.length - failed, failed }
    },
    onSettled: () => void client.invalidateQueries({ queryKey: [...USERS_KEY, userId, 'devices'] }),
  })
}
