import type { operations } from '@/lib/net/operator';
import type { EngineName, NodeCoreInfo, NodeCores, NodeCoreVersions } from '@iceslab/shared';
import type { AwgProtocol } from '@/lib/old/awg';
import type { NodeGeoFact, NodeGeoIntended } from '@/lib/old/geoSets';
import { api } from '@/lib/old/api';
import { requestLooseWithHeaders } from '@/lib/net/client';

export type NodeProtocol =
  | 'xray'
  | 'hysteria'
  | 'amneziawg'
  | 'naive'
  | 'shadowsocks'
  | 'mtproto'
  | 'mieru'
  | 'tuic'
  | 'anytls'
  | 'shadowtls';

/**
 * `Node.protocol` как его отдаёт сервер с 93ad747: метка, выведенная из ядер
 * (xray, если есть, иначе первое по ENGINE_NAMES). У ноды только с sing-box
 * это `singbox`, которого среди протоколов установки нет; у ноды без ядер
 * (решение владельца 25.09, стоит один агент) это `none`. Ничего по метке не
 * решается: ядра ноды это `intendedEngines`.
 */
export type NodeLabel = NodeProtocol | 'singbox' | 'none';

// G (Zashchita / hardening) - probe-resistance toggles persisted to
// nodes.hardening. Each maps 1:1 to an install-iceslab-node.sh flag. NULL on a
// node = no hardening (install command is unchanged).
export interface NodeHardening {
  ufwLockdown?: boolean;
  fail2ban?: boolean;
  realisticFallback?: boolean;
  sshAllowlist?: string[];
}

/**
 * How often the node's xray core came back up, and how close it runs to the
 * ceiling that makes the agent restart it (2026-08-04).
 *
 * A restart drops every live connection, so this is the one number that turns
 * "users complain, panel is green" into something an operator can see.
 *
 * ⚠ The whole object is null on a node that never reported it - a pre-2026-08
 * agent, or one that has not checked in yet. That is NOT the same as zero
 * restarts, and the card must not print it as one. Same rule one level down:
 * `memoryLimitBytes` absent means the watchdog is off, not that it is zero.
 */
export interface CoreRestarts {
  /** crash + memory. */
  total: number;
  /** Core died on its own - growth here is a bug to chase, not maintenance. */
  crash: number;
  /** Watchdog acted before the kernel would have. */
  memory: number;
  /** Absent until something has actually restarted. */
  lastAt?: string;
  /** `crash` | `memory` - kept as a plain string, the panel treats anything
   *  that is not `memory` as a crash rather than rejecting it. */
  lastReason?: string;
  /** Armed ceiling in bytes; absent = watchdog off on that node. */
  memoryLimitBytes?: number;
  /** Latest resident-size sample of the core process. */
  rssBytes?: number;
  /**
   * When the panel last WROTE this tally, not when it last polled the node.
   * The status cron ticks every 30s but only persists when a counter moved or
   * RSS drifted >10%, so a steady core legitimately carries an old stamp. Show
   * it as a fact, never colour it as staleness - see NodeCard.
   */
  observedAt: string;
}

export interface Node {
  id: string;
  name: string;
  address: string;
  protocol: NodeLabel;
  countryCode: string | null;
  status: string;
  lastStatusChange: string | null;
  lastStatusMessage: string | null;
  /** See CoreRestarts. null = never reported, not zero. */
  coreRestarts: CoreRestarts | null;
  // T7 - proxy-core version (e.g. xray "26.3.27"), null until a versioned agent
  // reports in. Shown on the node card; cascade form warns on an old balancer entry.
  coreVersion: string | null;
  /** A-143: a number from 0 to 100, one decimal; a server older than the
   *  numeric DTO sends it as a string. Read through multiplierBadge and
   *  multiplierInput (contours/nodes/lib/nodeLimits.ts), never compared raw. */
  consumptionMultiplier: number | string;
  // Slice 27.5
  regionId: string | null;
  maxUsers: number | null;
  // B3/G - FQDN for REALITY self-steal serverName + future ACME.
  domain: string | null;
  // G - Zashchita hardening blob.
  hardening?: NodeHardening | null;
  // WARP egress on/off (per-node). Creds are never sent to the client.
  warpEnabled: boolean;
  // Engine-choice: sing-box engine installed alongside the native core. Since
  // 64d7078 read off `intendedEngines` by the server ("singbox" in the list).
  singboxEngine: boolean;
  /**
   * Which engines the node is SET UP to carry (64d7078), a set: since 25.09 no
   * engine is the primary and the order means nothing. An intent: the installer and the node card read
   * it, no gate does; what the node RUNS is `engines` below. Absent = a server
   * older than the field, and the screens then keep protocol + sing-box switch.
   */
  intendedEngines?: EngineName[];
  /**
   * Which engines of this node the cascades it stands in need (core-lifecycle
   * §8): sing-box for a chain, xray for an entry. Disabled cascades come too,
   * with `enabled: false`: a core taken off would break them when switched
   * on. Empty = the node is in no cascade. Absent = a server older than the
   * field, which is not "no cascades": the screen then says it cannot tell.
   * Read through `readCascadeNeeds`, which checks the shape first.
   */
  cascadeNeedsEngines?: CascadeEngineNeed[];
  /**
   * Э3 layer B: the node-level routing policy this node runs, null = none.
   * Only the id: the rules live behind /api/node-policies and are shared, so a
   * node never carries a copy of them.
   */
  policyId: string | null;
  /**
   * Поколение AmneziaWG, которое говорит модуль ядра на этой ноде (227054e):
   * ФАКТ из отчёта, не выбор, в PUT не уходит. См. `lib/domain/awg.ts`.
   *
   * ⚠ Три значения: `undefined` сервер поля не отдаёт; `null` нода не
   * сообщила (как 1 НЕ читается); `1 | 3` модуль 1.x или 3.1.
   */
  awgProtocol?: AwgProtocol | null;
  /**
   * Самоподписанная пара нативной hysteria, которую выпустила панель (E30a,
   * 7fd101a): намерение, не факт. `null` у ноды с FQDN (ACME) или до первого
   * пуша; `undefined` у сервера старше поля. Что нода отдаёт на деле, говорит
   * `cores[].tls` строки hysteria.
   */
  hysteriaTls?: NodeHysteriaTls | null;
  /**
   * End of the node's mTLS certificate as the agent reports it (A-124,
   * 92572130). `null` = the agent never said (older than rotation), which is
   * «unknown», not «expired»; `undefined` = a server older than the field.
   * Read through `certTerm` (contours/nodes/lib/nodeCert.ts).
   */
  certNotAfter?: string | null;
  /**
   * Whether the agent can renew that certificate in place (A-221, 2b725c64).
   * `false`: an agent older than rotation, the end read off a handshake; the
   * panel cannot renew it, update the agent before the end. `null`: nothing
   * known (no end yet); `undefined`: a server older than the field. Only
   * `false` is a «no» (certPageView, certAlarm).
   */
  agentCanRotate?: boolean | null;
  /**
   * The cores this machine reported, with the panel's freshness stamp.
   *
   * ⚠ `null` means no reporting agent has ever checked in, which is NOT a node
   * with no cores. Nothing here may be derived from `protocol` or
   * `singboxEngine`: rendering a policy is a property of the ADAPTER, and which
   * adapters a node registers is decided in the agent's own main.go.
   */
  cores?: NodeCores | null;
  /**
   * The distinct engines those cores run: the answer to «can this node render
   * that profile», already deduped by the server.
   *
   * ⚠ ABSENT means the node has never reported, EMPTY means it reported and
   * runs nothing. The absence is the signal, with no boolean beside it that
   * could contradict the list. Never substitute `protocol` here: that field is
   * a label for which adapter is primary, and reading it as a capability list
   * refused 23 legitimate pairs when the backend tried it on 2026-09-11.
   */
  engines?: EngineName[];
  /**
   * Почему последний пуш конфига НЕ лёг, словами самого ядра.
   *
   * ⚠ `null` это «последний пуш прошёл» ИЛИ «ни одного не было», и различает их
   * `lastInboundSyncAt`, а не это поле. Состояние снимается само: удачный пуш
   * стирает его, поэтому «исправлено» рисовать нечем и не нужно.
   *
   * ⚠ Из `lastInboundSyncAt` отказ не выводится. Старый стамп это «ещё в пути»,
   * а не ошибка, и принять одно за другое значит показать красную строку там,
   * где ничего не сломалось.
   *
   * `message` приходит целиком, с префиксом агента и баннером ядра, до 2000
   * символов. Резать его можно только на показе: это чужой вывод, и урезанное
   * хранимое лишает оператора того самого куска, ради которого он смотрит.
   */
  lastInboundSyncError?: { at: string; message: string } | null;
  /**
   * Когда нода в последний раз ПРИНЯЛА конфиг. Ставится только при удачном
   * пуше, поэтому рядом с `lastInboundSyncError.at` читается как пара: что
   * позже, то и было последним.
   *
   * ⚠ Само по себе это не «когда пробовали»: отвергнутый пуш его не двигает.
   */
  lastInboundSyncAt?: string | null;
  /**
   * Что сказала нода про процесс цепи, и `null`, если не говорила ничего.
   *
   * ⚠ Читается только в паре с `chainSentAt`: см. `lib/domain/chainStatus.ts`.
   * `null` это обычное состояние ноды вне каскадов, а не поломка.
   */
  chainStatus?: { running: boolean; version?: string; error?: string } | null;
  /** Когда панель последний раз послала этой ноде блок цепи. */
  chainSentAt?: string | null;
  /**
   * Гео-файлы, которые лежат НА ЭТОЙ МАШИНЕ, с heartbeat (фаза 9,
   * geo-contract §4). Три значения: ключа нет = сервер его не отдаёт (смотреть
   * `fields`), `null` = нода не сообщила, объект = факт с диска. См.
   * `nodeGeoFacts`.
   */
  geo?: NodeGeoFact | null;
  /** Какие гео-файлы нода ДОЛЖНА нести по пинам и правилам; `null` = правила
   *  ни на один набор не ссылаются. */
  geoIntended?: NodeGeoIntended | null;
  /**
   * Нода стоит в каскаде не входом: хост на ней подписка не выдаёт, пока каскад
   * включён. Те же три значения, что у хоста: ключа нет (бэкенд старше поля или
   * ответ не из GET /api/nodes и /api/nodes/:id), `null` не скрыта, объект
   * скрыта этим каскадом. См. `hostHiddenFacts`.
   */
  hiddenByCascade?: { cascadeId: string; cascadeName: string } | null;
  /**
   * Какие версии ядер оператор хочет на этой ноде. Отсутствие компонента это
   * пин манифеста. Ключа нет вовсе: сервер старше поля, выбор версии молчит и
   * в запрос не уходит.
   */
  coreVersions?: NodeCoreVersions;
  createdAt: string;
  updatedAt: string;
}

export type AddressInventoryStatus = 'ready' | 'stale' | 'unsupported' | 'unknown'
export type AddressInventoryState = 'confirmed' | 'unverified' | 'conflict' | 'excluded'

export interface NodeAddressInventory {
  nodeId: string
  status: AddressInventoryStatus
  observedAt?: string
  generation?: string
  revision?: string
  expectationVersion?: string
  addresses: Array<{
    id: string
    interface: string
    localIp: string
    prefixLength: number
    up: boolean
    kind: 'host' | 'internal' | 'tunnel' | 'container' | 'unknown'
    publicIp: string
    expectedIp: string
    state: AddressInventoryState
    reason: string
  }>
}

export async function getNodeAddressInventory(id: string): Promise<NodeAddressInventory> {
  const { data, headers } = await requestLooseWithHeaders(`/api/nodes/${encodeURIComponent(id)}/address-inventory`)
  return {
    ...(data as NodeAddressInventory),
    generation: headers.get('X-Iceslab-Inventory-Generation') ?? undefined,
    revision: headers.get('X-Iceslab-Inventory-Revision') ?? undefined,
    expectationVersion: headers.get('X-Iceslab-Expectation-Version') ?? undefined,
  }
}

export interface NodeAddressExpectationInput {
  generation: string
  revision: string
  expectationVersion: string
  expectedIp: string
}

export async function setNodeAddressExpectation(nodeId: string, addressId: string, input: NodeAddressExpectationInput): Promise<NodeAddressInventory> {
  const origin = typeof window === 'undefined' ? undefined : window.location.origin
  const { data, headers } = await requestLooseWithHeaders(`/api/nodes/${encodeURIComponent(nodeId)}/address-inventory/${encodeURIComponent(addressId)}/expectation`, {
    method: 'PUT', body: input, headers: origin ? { Origin: origin } : undefined,
  })
  return {
    ...(data as NodeAddressInventory),
    generation: headers.get('X-Iceslab-Inventory-Generation') ?? undefined,
    revision: headers.get('X-Iceslab-Inventory-Revision') ?? undefined,
    expectationVersion: headers.get('X-Iceslab-Expectation-Version') ?? undefined,
  }
}

export const NODE_ADDRESS_CHECKS = ['e4.country.v1', 'e4.nat_ip.v1', 'e4.gemini.v1'] as const
export type NodeAddressCheck = typeof NODE_ADDRESS_CHECKS[number]

export interface NodeAddressCheckVersion {
  version: number
  timeoutMs: number
  ttlSeconds: number
  country?: string
  lastRun?: {
    status: 'pass' | 'fail' | 'unknown' | 'stale'
    observedAt: string
    expiresAt: string
    durationMs: number
  }
}

export interface NodeAddressCheckSnapshot {
  check: NodeAddressCheck
  mode: 'observe'
  versions: NodeAddressCheckVersion[]
}

export interface NodeAddressCheckInput {
  expectedVersion: number
  generation: string
  revision: string
  expectationVersion: string
  timeoutMs: number
  ttlSeconds: number
  country?: string
}

function isAddressCheck(value: unknown): value is NodeAddressCheck {
  return typeof value === 'string' && (NODE_ADDRESS_CHECKS as readonly string[]).includes(value)
}

function parseAddressCheck(data: unknown, expectedCheck: NodeAddressCheck): NodeAddressCheckSnapshot {
  if (!data || typeof data !== 'object') throw new Error('IP_CHECK_BAD_RESPONSE')
  const record = data as Record<string, unknown>
  if (record.check !== expectedCheck || record.mode !== 'observe' || !Array.isArray(record.versions)) throw new Error('IP_CHECK_BAD_RESPONSE')
  const versions = record.versions.filter((item): item is Record<string, unknown> => Boolean(item) && typeof item === 'object').map((item) => {
    if (!Number.isSafeInteger(item.version) || (item.version as number) < 1 || !Number.isSafeInteger(item.timeoutMs) || !Number.isSafeInteger(item.ttlSeconds)) throw new Error('IP_CHECK_BAD_RESPONSE')
    if (item.country !== undefined && typeof item.country !== 'string') throw new Error('IP_CHECK_BAD_RESPONSE')
    let lastRun: NodeAddressCheckVersion['lastRun']
    if (item.lastRun !== undefined) {
      if (!item.lastRun || typeof item.lastRun !== 'object') throw new Error('IP_CHECK_BAD_RESPONSE')
      const run = item.lastRun as Record<string, unknown>
      if (typeof run.status !== 'string' || !(['pass', 'fail', 'unknown', 'stale'] as const).includes(run.status as 'pass' | 'fail' | 'unknown' | 'stale') || typeof run.observedAt !== 'string' || typeof run.expiresAt !== 'string' || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/.test(run.observedAt) || !/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?Z$/.test(run.expiresAt) || Number.isNaN(Date.parse(run.observedAt)) || Number.isNaN(Date.parse(run.expiresAt)) || !Number.isSafeInteger(run.durationMs) || (run.durationMs as number) < 0) throw new Error('IP_CHECK_BAD_RESPONSE')
      lastRun = { status: run.status as 'pass' | 'fail' | 'unknown' | 'stale', observedAt: run.observedAt, expiresAt: run.expiresAt, durationMs: run.durationMs as number }
    }
    return { version: item.version as number, timeoutMs: item.timeoutMs as number, ttlSeconds: item.ttlSeconds as number, ...(item.country === undefined ? {} : { country: item.country }), ...(lastRun === undefined ? {} : { lastRun }) }
  }).slice(0, 20)
  if (versions.length !== record.versions.length) throw new Error('IP_CHECK_BAD_RESPONSE')
  return { check: expectedCheck, mode: 'observe', versions }
}

function validateAddressCheckInput(check: NodeAddressCheck, input: NodeAddressCheckInput) {
  if (!Number.isSafeInteger(input.expectedVersion) || input.expectedVersion < 0 || !input.generation || !input.revision || !input.expectationVersion || !Number.isInteger(input.timeoutMs) || input.timeoutMs < 1000 || input.timeoutMs > 30000 || !Number.isInteger(input.ttlSeconds) || input.ttlSeconds < 60 || input.ttlSeconds > 86400) throw new Error('INVALID_IP_CHECK')
  if (check === 'e4.country.v1' && !/^[A-Z]{2}$/.test(input.country ?? '')) throw new Error('INVALID_IP_CHECK')
}

export async function getNodeAddressChecks(nodeId: string, addressId: string, check: NodeAddressCheck): Promise<NodeAddressCheckSnapshot> {
  if (!isAddressCheck(check)) throw new Error('INVALID_IP_CHECK')
  const { data } = await requestLooseWithHeaders(`/api/nodes/${encodeURIComponent(nodeId)}/addresses/${encodeURIComponent(addressId)}/checks/${encodeURIComponent(check)}`)
  return parseAddressCheck(data, check)
}

export async function putNodeAddressCheck(nodeId: string, addressId: string, check: NodeAddressCheck, input: NodeAddressCheckInput): Promise<NodeAddressCheckSnapshot> {
  if (!isAddressCheck(check)) throw new Error('INVALID_IP_CHECK')
  validateAddressCheckInput(check, input)
  const origin = typeof window === 'undefined' ? undefined : window.location.origin
  const { data } = await requestLooseWithHeaders(`/api/nodes/${encodeURIComponent(nodeId)}/addresses/${encodeURIComponent(addressId)}/checks/${encodeURIComponent(check)}`, {
    method: 'PUT', body: input, headers: origin ? { Origin: origin } : undefined,
  })
  return parseAddressCheck(data, check)
}

/**
 * One core as the panel keeps it, re-exported so screens do not each reach into
 * the transport package for it.
 *
 * ⚠ `rendersPolicy` and `rendersDns` are OPTIONAL, and the absence is a third
 * answer: an agent older than the field reports neither, and that is unknown,
 * not false. Saying «the policy is ignored here» about a core that applies it
 * is worse than silence.
 */
export type NodeCore = NodeCoreInfo;

/** One engine of a node that cascades need, with those cascades (core-lifecycle §8). */
export interface CascadeEngineNeed {
  engine: EngineName;
  cascades: { id: string; name: string; enabled: boolean }[];
}

export interface Region {
  id: string;
  name: string;
  code: string;
  nodeCount?: number;
  createdAt: string;
  updatedAt: string;
}

export interface BootstrapInfo {
  /** Single-use token (URL-safe, ~32 chars). Survives the 4 KB TTY paste limit. */
  token: string;
  /** ISO timestamp when the token stops being redeemable. */
  expiresAt: string;
  /** Pre-rendered single-line install command, ready to copy-paste on the node. */
  command: string;
  /**
   * A-295: the panel URL is not https, and the installer redeems a token over
   * https only. `command` is then the --payload-file one, and the node is
   * installed from the payload handed out only in the answer to node create.
   * Absent on an older server: read as false (`isPayloadOnly`).
   */
  payloadOnly?: boolean;
  payloadDownloadAvailable?: boolean;
}

/** The create response carries the one-time payload + a bootstrap token. */
export interface NodeWithPayload extends Node {
  payload: string;
  bootstrap: BootstrapInfo;
}

/**
 * Register a free Cloudflare WARP device for this node and enable per-node WARP
 * egress (the node's xray inbound starts routing out through WARP on next push).
 * The Cloudflare call happens server-side; creds stay in the panel DB.
 */
export async function registerNodeWarp(id: string): Promise<Node> {
  const { data } = await api.post<Node>(`/api/nodes/${id}/warp/register`);
  return data;
}

/** Turn off WARP egress for this node (keeps creds for instant re-enable). */
export async function disableNodeWarp(id: string): Promise<Node> {
  const { data } = await api.delete<Node>(`/api/nodes/${id}/warp`);
  return data;
}

/** Публичная часть пары hysteria (ключ панель не отдаёт никогда). */
export interface NodeHysteriaTls {
  /** sha256 DER, hex в нижнем регистре, 64 символа: что пинят клиенты. */
  certSha256: string;
  /** Хост в SAN: адрес ноды на момент выпуска. */
  host: string;
  createdAt: string;
}

/**
 * Выпустить новую самоподписанную пару hysteria и сразу разослать её на ноду.
 * 200 { hysteriaTls }; 409 HYSTERIA_TLS_NOT_SELF_SIGNED у ноды с FQDN; 404.
 * Все выданные hy2-ссылки перестанут подключаться, пока клиенты не обновят
 * подписку: в ней пин старого сертификата.
 */
export async function rotateHysteriaTls(id: string): Promise<{ hysteriaTls: NodeHysteriaTls }> {
  const { data } = await api.post<{ hysteriaTls: NodeHysteriaTls }>(`/api/nodes/${id}/hysteria-tls/rotate`);
  return data;
}

/**
 * Renew the node's mTLS certificate now (A-124): 200 { fingerprint, notAfter }.
 * Refusals are read by `certRotateRefusal`; on any of them the node keeps or
 * goes back to its old pair.
 */
export async function rotateNodeCert(id: string): Promise<{ fingerprint: string; notAfter: string }> {
  const { data } = await api.post<{ fingerprint: string; notAfter: string }>(`/api/nodes/${id}/cert/rotate`);
  return data;
}

export async function refreshNodeBootstrap(id: string): Promise<BootstrapInfo> {
  const { data } = await api.post<BootstrapInfo>(`/api/nodes/${id}/bootstrap`);
  return data;
}

export interface NodesListResponse {
  nodes: Node[];
  total: number;
  page: number;
  limit: number;
  /**
   * Имена необязательных ключей DTO ноды, которые этот сервер отдаёт (E29).
   * Отвечает на «знает ли сервер поле» и на пустом парке. Нет ключа: сервер
   * старше, и знание выводится по нодам (`nodeFieldKnown`).
   */
  fields?: string[];
}

export type CreateNodeInput = operations['createNode']['requestBody']['content']['application/json'];
export type UpdateNodeInput = operations['updateNode']['requestBody']['content']['application/json'];

/**
 * Did the last save actually reach this machine?
 *
 * A node's config is assembled from the bindings, profiles, hosts and cascades
 * behind it, so "saved" and "running" are two different moments and the gap
 * between them is an async push. Four aggregates per node, which is why the
 * answer is per-node and deliberately NOT on the list DTO.
 */
export interface NodeSyncStatus {
  /** Last acknowledged push, ISO. null = this node has never taken a config. */
  lastInboundSyncAt: string | null;
  /** When the config this node should be running was last edited, ISO. */
  configChangedAt: string;
  applied: boolean;
  /**
   * Travels with `applied` on purpose. An unapplied config on an OFFLINE node
   * is waiting, not stuck: the cron re-pushes when it comes back. The two
   * deserve different words, and without this flag the card cannot tell them
   * apart.
   */
  online: boolean;
  /**
   * A-195 (BACK cbc08d4f): bindings that share a single-inbound adapter on
   * this node, and the one the node serves. Raw: `nodeAdapterFacts` reads it
   * with the input checked first. No key: a server older than the field.
   */
  slotConflicts?: unknown;
  /**
   * A-204 part 2 (BACK-2): bindings where a squad's limit on a user does not
   * hold on this node (`NodeUserScopeGap`). Raw, read the same way; no key: a
   * server older than the field.
   */
  userScopeGaps?: unknown;
}

export async function getNodeSyncStatus(id: string): Promise<NodeSyncStatus> {
  const { data } = await api.get<NodeSyncStatus>(`/api/nodes/${id}/sync-status`);
  return data;
}

export async function listNodes(params?: {
  page?: number;
  limit?: number;
  status?: string;
  regionId?: string;
}): Promise<NodesListResponse> {
  const { data } = await api.get<NodesListResponse>('/api/nodes', { params });
  return data;
}

/** Largest page the list endpoint accepts; asking for more is a 400. */
export const NODES_PAGE_MAX = 100;

/**
 * Every page of the node list as one response (A-138).
 *
 * The endpoint answers 50 by default and 100 at most, and fifteen screens
 * asked once: on a fleet past that, nodes dropped out of every picker and
 * hosts on them read as orphans. The walk stops on the page that reaches
 * `total` or on a page that brings nothing new, and a node seen twice (the
 * list shifted under the walk) is kept once. `fields` is the first page's: it describes the
 * server, not the page.
 */
export async function collectNodePages(
  fetchPage: (page: number) => Promise<NodesListResponse>,
): Promise<NodesListResponse> {
  const seen = new Map<string, Node>();
  let first: NodesListResponse | null = null;
  for (let page = 1; ; page++) {
    const res = await fetchPage(page);
    first ??= res;
    const before = seen.size;
    for (const n of res.nodes) if (!seen.has(n.id)) seen.set(n.id, n);
    // A page with nothing new ends the walk too: a server that ignored `page`
    // would otherwise be asked forever.
    if (seen.size === before || page * NODES_PAGE_MAX >= res.total) break;
  }
  const nodes = [...seen.values()];
  return { ...first, nodes, total: nodes.length, page: 1, limit: nodes.length };
}

/** The whole fleet, for pickers and lookups. Same filters as listNodes. */
export function listAllNodes(params?: { status?: string; regionId?: string }): Promise<NodesListResponse> {
  return collectNodePages((page) => listNodes({ ...params, page, limit: NODES_PAGE_MAX }));
}

/**
 * One node by id. There is no single-node GET, so this walks the list a page
 * at a time and stops at the first match. Cheap for any fleet that fits one
 * page, and correct for the ones that do not.
 */
export async function findNode(id: string): Promise<Node | null> {
  for (let page = 1; ; page++) {
    const res = await listNodes({ page, limit: NODES_PAGE_MAX });
    const hit = res.nodes.find((n) => n.id === id);
    if (hit) return hit;
    if (page * NODES_PAGE_MAX >= res.total || res.nodes.length === 0) return null;
  }
}

// ───── Regions (slice 27.5) ─────

export async function listRegions(): Promise<{ regions: Region[] }> {
  const { data } = await api.get<{ regions: Region[] }>('/api/regions');
  return data;
}

export async function createRegion(input: { name: string; code: string }): Promise<Region> {
  const { data } = await api.post<Region>('/api/regions', input);
  return data;
}

export async function updateRegion(
  id: string,
  input: { name?: string; code?: string },
): Promise<Region> {
  const { data } = await api.put<Region>(`/api/regions/${id}`, input);
  return data;
}

export async function deleteRegion(id: string): Promise<void> {
  await api.delete(`/api/regions/${id}`);
}

export async function createNode(input: CreateNodeInput): Promise<NodeWithPayload> {
  const { data } = await api.post<NodeWithPayload>('/api/nodes', input);
  return data;
}

export async function updateNode(id: string, input: UpdateNodeInput): Promise<Node> {
  const { data } = await api.put<Node>(`/api/nodes/${id}`, input);
  return data;
}

export async function deleteNode(id: string): Promise<void> {
  await api.delete(`/api/nodes/${id}`);
}

// ───── G4: node probe-exposure ─────

export interface PortExposureResult {
  /** false when the check could not run (ufw-less host, old/unreachable agent). */
  checked: boolean;
  managed?: boolean;
  expected?: string[];
  extras?: string[];
  note?: string;
}

export async function getNodeExposure(id: string): Promise<PortExposureResult> {
  const { data } = await api.get<PortExposureResult>(`/api/nodes/${id}/exposure`);
  return data;
}
