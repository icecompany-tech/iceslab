import { CORE_ARCHES, type CoreArch, type CoreInstallRecipe } from '@iceslab/shared'
import { request } from '@/lib/net/client'
import { arr, bool, maybe, nullable, obj, oneOf, str } from '@/lib/net/parse'
import { isApiError } from '@/lib/net/errors'
import { readRecipe } from '@/lib/domain/coreRecipes'
import { getCoreChoices } from '@/lib/domain/coreCatalog'
import type { Locale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'

export type InstallTarget = { engine: string; release: string; recipe?: never } | { engine: string; recipe: CoreInstallRecipe; release?: never }
export function installRequestId(): string {
  if (typeof crypto.randomUUID === 'function') return crypto.randomUUID()
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = ((bytes[6] ?? 0) & 15) | 64
  bytes[8] = ((bytes[8] ?? 0) & 63) | 128
  const hex = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}
const operation = obj({
  id: str, engine: str, status: oneOf(['queued', 'running', 'succeeded', 'failed', 'interrupted']),
  release: maybe(str), recipe: maybe(readRecipe), version: nullable(str), toolsVersion: maybe(str), code: nullable(str),
  createdAt: str, updatedAt: str, confirmedByAgent: maybe(bool), agentReachable: nullable(bool),
})
export type CoreInstallOperation = ReturnType<typeof operation>
const startResponse = obj({ operation })
export const activeInstall = (op: CoreInstallOperation) => op.status === 'queued' || op.status === 'running'
export const targetOf = (op: CoreInstallOperation): InstallTarget | undefined => {
  if (op.recipe) return { engine: op.engine, recipe: op.recipe }
  if (op.release) return { engine: op.engine, release: op.release }
}
export const operationsKey = (nodeId: string) => ['node-core-installations', nodeId] as const
const path = (id: string) => '/api/nodes/' + encodeURIComponent(id) + '/core-installations'
export const getOperations = (id: string) => request(path(id), obj({ operations: arr(operation) }))
export const getOperation = (id: string, operationId: string) => request(path(id) + '/' + encodeURIComponent(operationId), operation)
export const startInstall = async (id: string, requestId: string, target: InstallTarget) =>
  (await request(path(id), startResponse, { method: 'POST', body: { ...target, requestId, confirmed: true } })).operation

const features = obj({ id: str, name: str, capabilities: maybe(obj({ versions: bool, recipe: maybe(bool) })) })
export const installInventoryKey = (locale: Locale) => ['core-inventory', locale, 'installation'] as const
export const getInstallCores = (locale: Locale) => request('/api/core-releases', arr(features), { params: { lang: locale } })
const hysteriaCatalog = obj({ releases: arr(obj({
  label: str, published: bool, assets: arr(obj({ arch: oneOf(CORE_ARCHES), verified: bool })),
})) })
export async function installReleases(engine: string, arch: CoreArch) {
  if (engine === 'hysteria') {
    const data = await request('/api/core-releases/hysteria', hysteriaCatalog)
    return data.releases.filter(row => row.published && row.assets.some(asset => asset.arch === arch && asset.verified))
      .map(row => ({ label: row.label, name: row.label }))
  }
  const options = await getCoreChoices(engine, arch, true)
  return options.releases.map(row => {
    const [source] = row.label.split('@')
    const name = options.sources?.find(entry => entry.id === source)?.name ?? source
    return { label: row.label, name: row.label.includes('@') ? name + ' · ' + row.version : row.version }
  })
}

const messages: Record<string, [string, string]> = {
  INSTALLER_UNAVAILABLE: ['Агент не поддерживает установку или установщик не готов.', 'The agent does not support installation or its installer is unavailable.'],
  NODE_UNREACHABLE: ['Агент не отвечает панели.', 'The panel could not reach the agent.'],
  NODE_DISABLED: ['Нода отключена.', 'The node is disabled.'],
  UNSUPPORTED_ARCH: ['Установка недоступна для этой архитектуры.', 'This architecture is unsupported.'],
  AWG_DOWNGRADE_UNSAFE: ['Текущая версия модуля не допускает этот переход на AmneziaWG 1.0.', 'The reported module version does not support this transition to AmneziaWG 1.0.'],
  UNTRUSTED_RELEASE: [
    'Нода не смогла подтвердить доверие к этой версии. Для собственного файла администратор ноды заранее одобряет его SHA-256. Для рецепта требуется одобрение всего набора компонентов и их версий.',
    'The node could not establish trust in this version. For a custom file, the node administrator must approve its SHA-256 in advance. For a recipe, approval must cover the full set of components and their versions.',
  ],
  INSTALL_TICKET_EXPIRED: ['Срок действия запроса истёк. Подтвердите новую установку.', 'The request expired. Confirm a new installation.'],
  INSTALL_INTERRUPTED: ['Установка прервана.', 'The installation was interrupted.'],
  INSTALL_FAILED: ['Агент сообщил об ошибке установки.', 'The agent reported an installation failure.'],
  VERSION_NOT_CONFIRMED: ['Версия после установки не подтверждена.', 'The installed version could not be confirmed.'],
  INVALID_TICKET: ['Агент отклонил установочный запрос.', 'The agent rejected the installation request.'],
  INSTALL_STATUS_UNKNOWN: ['Агент пока не подтвердил состояние установки.', 'The agent has not yet confirmed the installation status.'],
  INSTALL_STATUS_LOST: ['Агент потерял запись о состоянии установки.', 'The agent lost the installation status record.'],
  INVALID_INSTALL_TICKET: ['Агент отклонил установочный запрос.', 'The agent rejected the installation request.'],
  SOURCE_UNAVAILABLE: ['Источник файла недоступен.', 'The file source is unavailable.'],
  CHECKSUM_MISMATCH: ['Контрольная сумма файла не совпала.', 'The file checksum did not match.'],
  RECIPE_INVALID: ['Проверьте версии и совместимость компонентов рецепта.', 'Check the recipe component versions and compatibility.'],
  NODE_ARCH_UNKNOWN: ['Агент не сообщил поддерживаемую архитектуру.', 'The agent has not reported a supported architecture.'],
  NODE_INSTALL_BUSY: ['На ноде уже выполняется установка.', 'Another installation is active on this node.'],
  INSTALL_ID_CONFLICT: ['Этот запрос уже использован для другого выбора.', 'This request was already used for a different selection.'],
  RELEASE_UNAVAILABLE: ['Релиз недоступен для установки.', 'The release is unavailable for installation.'],
  RECIPE_CHANGED: ['Назначение изменилось. Перечитайте сохранённый выбор.', 'The assignment changed. Reload the saved selection.'],
}
export function installError(error: unknown, locale: Locale): string {
  const code = typeof error === 'string' ? error : isApiError(error) ? error.code : null
  return (code && (messages[code]?.[locale === 'ru' ? 0 : 1] ?? code)) || failureText(error, locale)
}
