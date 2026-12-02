import { useLocale } from '@/lib/i18n'
import { ApiError } from '@/lib/net/errors'
import { arr, bool, maybe, nullable, num, obj, oneOf, optional, str } from '@/lib/net/parse'

export const base = '/api/core-releases/hysteria'
export const arches = ['amd64', 'arm64', 'armv7'] as const
const settings = obj({ repository: str, enabled: bool, prereleases: bool, autoPublish: bool, intervalHours: num })
const release = obj({
  id: str, label: str, version: str, origin: oneOf(['builtin', 'github', 'custom']), tag: nullable(str),
  repository: nullable(str), published: bool, issue: nullable(str), revision: num,
  assets: arr(obj({ arch: oneOf(arches), file: str, sha256: nullable(str), verified: bool })),
})
export const read = obj({ settings, checkedAt: nullable(str), lastError: nullable(str), recommended: nullable(str), releases: arr(release) })
export type Release = ReturnType<typeof release>
export type Settings = ReturnType<typeof settings>
export const catalogKey = ['core-releases', 'hysteria'] as const
export const inventoryKey = ['core-inventory'] as const
export const inventoryRow = obj({
  id: str, name: str, purpose: str, delivery: str, versions: arr(str), arches: arr(str), sources: arr(str),
  nodeCount: maybe(num),
  adapter: optional(str),
  source: optional(oneOf(['builtin', 'github', 'custom'])),
  capabilities: optional(obj({ versions: bool, github: bool, upload: bool })),
})
export const readInventory = arr(inventoryRow)
export type InventoryRow = ReturnType<typeof inventoryRow>
export const choicesKey = ['core-release-choices', 'hysteria'] as const
export function useText() {
  const { locale } = useLocale()
  return (ru: string, en: string) => locale === 'ru' ? ru : en
}
export type Text = ReturnType<typeof useText>
const issues: Record<string, [string, string]> = {
  WRONG_BINARY_ARCH: ['Формат файла не соответствует выбранной архитектуре Linux', 'File does not match the selected Linux architecture'],
  MISSING_CHECKSUM: ['У источника нет SHA-256', 'Source checksum missing'],
  CHECKSUM_MISMATCH: ['Файл отличается от ожидаемой SHA-256', 'File checksum differs'],
  UPSTREAM_CHANGED: ['Файлы источника изменились после публикации', 'Upstream files changed after publication'],
  NO_FILES: ['Нет файлов для поддерживаемых архитектур', 'No matching architecture files'],
  VERSION_BLOCKED: ['Версия запрещена правилами совместимости', 'Version blocked by compatibility policy'],
  SOURCE_UNAVAILABLE: ['Не удалось скачать файл или ответ источника', 'Source or file download failed'],
  LABEL_EXISTS: ['Метка сборки уже занята', 'Build label already exists'],
  DRAFT_CHANGED: ['Черновик уже изменился. Откройте его заново.', 'Draft changed. Reopen it to continue.'],
  SCAN_RUNNING: ['Проверка уже идёт', 'A check is in progress'],
  IMPORT_FAILED: ['Проверка источника завершилась ошибкой', 'Source check failed'],
  CATALOG_REQUIRES_HTTPS: ['Для установки из каталога укажите публичный HTTPS-адрес панели.', 'Set a public HTTPS panel URL for catalogue installations.'],
  FILE_REQUIRED: ['Выберите файл или укажите ссылку', 'Choose a file or enter a URL'],
  FILE_SIZE: ['Размер файла должен быть от 1 байта до 64 МиБ', 'File size must be 1 byte to 64 MiB'],
  ADMIN_SESSION_REQUIRED: ['Нужен вход администратора', 'Administrator sign-in required'],
  CATALOG_NAME_EXISTS: ['Такое имя уже есть в каталоге', 'This catalogue name already exists'],
  CATALOG_NOT_FOUND: ['Каталог не найден', 'Catalogue not found'],
  RELEASE_NOT_FOUND: ['Релиз не найден', 'Release not found'],
  RELEASE_UNAVAILABLE: ['Версия недоступна для выбора', 'This release is unavailable'],
  DEFAULT_CANNOT_BE_HIDDEN: ['Сначала выберите другую версию по умолчанию', 'Select a different default release first'],
  IMMUTABLE_ARTIFACT: ['Проверенный файл этой версии уже существует', 'A verified file already exists for this version'],
  VERSION_EXISTS: ['Эта версия уже существует', 'This version already exists'],
}
export function reason(code: string, t: Text) {
  const message = issues[code]
  return message ? t(...message) : code
}
export function errorText(error: unknown, t: Text) {
  if (error instanceof ApiError && error.code) return reason(error.code, t)
  return t('Не удалось выполнить запрос', 'Request failed')
}
