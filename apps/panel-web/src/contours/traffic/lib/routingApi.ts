import type { operations } from '@/lib/net/operator'
import { api } from '@/lib/old/api'
import { listAllNodes, type Node, type NodeSyncStatus } from '@/lib/old/nodes'

export type RuleSetKind = 'domain' | 'ip'
export type RuleSetSource = 'manual' | 'url'
export interface RuleSetInput {
  name: string
  kind: RuleSetKind
  source: RuleSetSource
  entries: string[]
  url: string | null
  refreshHours: number
  expectedRevision?: number
}
export interface RuleSetUse { kind: string; id: string; name: string }
export interface RuleSet extends RuleSetInput {
  id: string
  reference: string
  uses: RuleSetUse[]
  lastCheckedAt: string | null
  lastError: string | null
  count?: number
  revision?: number
}
const ruleSetPath = '/api/rule-sets'
const ruleSetUrl = (id: string) => ruleSetPath + '/' + encodeURIComponent(id)
export const listRuleSets = async () => (await api.get<{ ruleSets: RuleSet[] }>(ruleSetPath)).data.ruleSets
export const saveRuleSet = async (id: string | undefined, input: RuleSetInput) =>
  (id ? await api.put<RuleSet>(ruleSetUrl(id), input) : await api.post<RuleSet>(ruleSetPath, input)).data
export const eraseRuleSet = async (id: string) => { await api.delete(ruleSetUrl(id)) }
export const refreshRuleSet = async (id: string) => (await api.post<RuleSet>(ruleSetUrl(id) + '/refresh')).data

export const DNS_STRATEGIES = ['', 'UseIP', 'UseIPv4', 'UseIPv6'] as const
type DnsBody = operations['updateNodeDNS']['requestBody']['content']['application/json']
export type NodeDns = NonNullable<DnsBody['dns']>
export type DnsResolver = NodeDns['servers'][number]
export type DnsStrategy = NonNullable<NodeDns['queryStrategy']>
export type DnsNode = Node & { dns?: NodeDns | null; configSync?: NodeSyncStatus }
const nodePath = (id: string) => '/api/nodes/' + encodeURIComponent(id)
export const listDnsNodes = async () => (await listAllNodes()).nodes as DnsNode[]
export const readDnsNode = async (id: string) => (await api.get<DnsNode>(nodePath(id))).data
export const saveDnsNode = async (id: string, dns: NodeDns | null) => (await api.put<DnsNode>(nodePath(id) + '/dns', { dns } satisfies DnsBody)).data
export const readDnsSync = async (id: string) => (await api.get<NodeSyncStatus>(nodePath(id) + '/sync-status')).data

export type TorrentPeriod = '24h' | '7d' | '30d'
export type TorrentAction = 'record' | 'notify' | 'disable'
export interface TorrentSettings {
  recording: boolean
  retentionDays: number
  threshold: number
  windowHours: 1 | 24
  action: TorrentAction
  supportedActions?: TorrentAction[]
}
export interface TorrentAttempt {
  userId: string
  username: string
  nodeId: string
  nodeName: string
  engine: string
  lastAttemptAt: string
  count: number
  action: TorrentAction
  disabled: boolean
  thresholdReached?: boolean
  actionDetails?: { at: string; threshold: number; windowHours: 1 | 24; attempts: number } | null
}
interface TorrentAttempts {
  rows: TorrentAttempt[]
  total: number
  counts: { all: number; disabled: number }
  coverage: { reportingNodes: number; totalNodes: number; partialNodes?: number }
}
const torrentPath = '/api/torrents'
export const readTorrentSettings = async () => (await api.get<TorrentSettings>(torrentPath + '/settings')).data
export const saveTorrentSettings = async ({ recording, retentionDays, threshold, windowHours, action }: TorrentSettings, confirmed: boolean) =>
  (await api.put<TorrentSettings>(torrentPath + '/settings', { recording, retentionDays, threshold, windowHours, action,
    ...(confirmed ? { confirmAutoDisable: true } : {}) })).data
export const listTorrentAttempts = async (input: { period: TorrentPeriod; search: string; disabled: boolean; offset: number; limit: number }) => {
  const params = { ...input, disabled: input.disabled || undefined, search: input.search || undefined }
  return (await api.get<TorrentAttempts>(torrentPath + '/attempts', { params })).data
}
