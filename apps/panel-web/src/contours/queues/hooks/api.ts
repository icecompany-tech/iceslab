import { request, requestVoid } from '@/lib/net/client'
import { arr, bool, nullable, num, obj, oneOf, str } from '@/lib/net/parse'

export const states = ['failed', 'waiting', 'active', 'delayed', 'completed'] as const
export type State = typeof states[number]
const managed = ['inbound-sync', 'node-users', 'geo-sets', 'cron-tasks'] as const
const summary = {
  paused: bool,
  failed: num, waiting: num, active: num, delayed: num, completed: num, completed24h: nullable(num),
}
const job = obj({ ref: str, id: str, operation: str, attempts: num, maxAttempts: num,
  createdAt: num, startedAt: nullable(num), finishedAt: nullable(num), target: nullable(oneOf(['user', 'node', 'geo-set'])), reason: nullable(oneOf(['timeout', 'refused', 'tls', 'nodes', 'failed', 'delivery_unknown'])) })
export type Job = ReturnType<typeof job>
export const registry = () => request('/api/queues', obj({ queues: arr(obj({ ...summary, name: oneOf([...managed]) })) }))
const path = (name: string) => '/api/queues/' + encodeURIComponent(name)
export const jobs = (name: string, state: State, offset: number) =>
  request(path(name) + '/jobs', obj({ queue: obj({ ...summary, name: oneOf([...managed, 'notifications']) }), rows: arr(job), pageSize: num }), { params: { state, offset } })
export const pause = (name: string, paused: boolean) =>
  requestVoid(path(name) + (paused ? '/pause' : '/resume'), { method: 'POST' })
export const change = (name: string, action: 'retry' | 'clear', refs: string[], offset: number) =>
  request(path(name) + '/' + action, obj({ affected: num, requested: num }), { method: 'POST', body: { refs, offset } })
