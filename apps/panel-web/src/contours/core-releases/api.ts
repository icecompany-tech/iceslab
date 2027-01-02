import { useLocale } from '@/lib/i18n'
import { ApiError } from '@/lib/net/errors'
import { arr, bool, maybe, nullable, num, obj, oneOf, optional, str } from '@/lib/net/parse'

export function githubAssetName(value: string): string {
  const input = value.trim()
  const asset = /^https:\/\/github\.com\/[^/?#]+\/[^/?#]+\/releases\/download\/[^?#]+\/([^/?#]+)$/i.exec(input)
  if (!asset || input.length > 2048 || /[\s\\]/.test(input)) return ''
  try {
    const name = decodeURIComponent(asset[1]!)
    return /^[a-z0-9][a-z0-9._+-]{0,127}$/i.test(name) ? name : ''
  } catch {
    return ''
  }
}

export const base = '/api/core-releases/hysteria'
export const arches = ['amd64', 'arm64', 'armv7'] as const
const settings = obj({ repository: str, enabled: bool, prereleases: bool, autoPublish: bool, intervalHours: num })
const release = obj({
  id: str, label: str, version: str, origin: oneOf(['builtin', 'github', 'custom']), tag: nullable(str),
  repository: nullable(str), published: bool, issue: nullable(str), requiresRelink: optional(bool), revision: num,
  assets: arr(obj({ arch: oneOf(arches), file: str, sha256: nullable(str), url: maybe(str), verified: bool })),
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
  capabilities: optional(obj({ versions: bool, github: bool, upload: bool, recipe: optional(bool) })),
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
  INVALID_TAR_GZ: ['Архив tar.gz повреждён или содержит неподдерживаемые записи', 'Invalid or unsupported tar.gz archive'],
  SINGBOX_BINARY_MISSING: ['В архиве не найден исполняемый файл sing-box', 'The archive has no sing-box executable'],
  SINGBOX_STATS_UNAVAILABLE: ['Для учёта трафика нужна сборка sing-box с тегом with_v2ray_api', 'This sing-box build lacks the with_v2ray_api tag required for traffic accounting'],
  ARCHIVE_TOO_LARGE: ['Размер распакованного архива превышает лимит', 'The unpacked archive exceeds the size limit'],
  WRONG_BINARY_ARCH: ['Формат файла не соответствует выбранной архитектуре Linux', 'File does not match the selected Linux architecture'],
  MISSING_CHECKSUM: ['У источника нет SHA-256', 'Source checksum missing'],
  CHECKSUM_MISMATCH: ['Файл отличается от ожидаемой SHA-256', 'File checksum differs'],
  UPSTREAM_CHANGED: ['Файлы источника изменились после публикации', 'Upstream files changed after publication'],
  NO_FILES: ['Нет файлов для поддерживаемых архитектур', 'No matching architecture files'],
  VERSION_BLOCKED: ['Версия запрещена правилами совместимости', 'Version blocked by compatibility policy'],
  SOURCE_UNAVAILABLE: ['Не удалось получить сведения о релизе', 'Could not retrieve release information'],
  LABEL_EXISTS: ['Метка сборки уже занята', 'Build label already exists'],
  DRAFT_CHANGED: ['Черновик уже изменился. Откройте его заново.', 'Draft changed. Reopen it to continue.'],
  SCAN_RUNNING: ['Проверка уже идёт', 'A check is in progress'],
  IMPORT_FAILED: ['Проверка источника завершилась ошибкой', 'Source check failed'],
  CATALOG_REQUIRES_HTTPS: ['Для установки из каталога укажите публичный HTTPS-адрес панели.', 'Set a public HTTPS panel URL for catalogue installations.'],
  FILE_REQUIRED: ['Укажите прямую ссылку на файл GitHub Release', 'Enter the GitHub release asset URL'],
  ARTIFACT_URL_REQUIRED: ['Добавьте прямую ссылку на файл GitHub Release', 'Add the GitHub release asset URL'],
  ARTIFACT_URL_INVALID: ['Нужна прямая HTTPS-ссылка на файл в GitHub Release', 'Enter a direct HTTPS URL to a GitHub release asset'],
  ARTIFACT_IDENTITY_CHANGED: ['Сохраните исходные метку, версию, архитектуры и суммы SHA-256.', 'Keep the original build label, version, architectures and SHA-256 digests.'],
  FILE_SIZE: ['Размер файла должен быть от 1 байта до 64 МиБ', 'File size must be 1 byte to 64 MiB'],
  ADMIN_SESSION_REQUIRED: ['Нужен вход администратора', 'Administrator sign-in required'],
  CATALOG_NAME_EXISTS: ['Такое имя уже есть в каталоге', 'This catalogue name already exists'],
  CATALOG_NOT_FOUND: ['Каталог не найден', 'Catalogue not found'],
  RELEASE_NOT_FOUND: ['Релиз не найден', 'Release not found'],
  RELEASE_LINK_INVALID: ['Вставьте ссылку на репозиторий GitHub, релиз или файл для Linux.', 'Enter a GitHub repository, release or Linux asset URL.'],
  INVALID_ARCH: ['Архитектура недоступна для этого ядра', 'This core does not support this architecture'],
  RELEASE_REPOSITORY_MISMATCH: ['Ссылка ведёт в другой репозиторий. Используйте источник этого каталога.', 'The link points to a different repository. Use this catalogue’s source.'],
  INVALID_RELEASE: ['Проверьте репозиторий, версию и параметры релиза.', 'Check the repository, version and release settings.'],
  VALIDATION_ERROR: ['Проверьте введённые данные.', 'Check the details you entered.'],
  RELEASE_UNAVAILABLE: ['Версия недоступна для выбора', 'This release is unavailable'],
  DEFAULT_CANNOT_BE_HIDDEN: ['Сначала выберите другую версию по умолчанию', 'Select a different default release first'],
  IMMUTABLE_ARTIFACT: ['Для этой архитектуры уже сохранён другой файл. Используйте новую версию для изменённой сборки.', 'Another asset is registered for this architecture. Use a new version for a changed build.'],
  NOT_FILE_SOURCE: ['Выберите в каталоге источник «Своя сборка».', 'Select a custom build source in the catalogue.'],
  RECIPE_CHANGED: ['Выбор ноды изменился. Перечитайте сохранённую версию.', 'The node selection has changed. Reload it before saving.'],
  RELEASE_NOT_READY: ['Для публикации нужны совместимая версия, ссылка на файл и SHA-256.', 'Publishing requires a compatible version, an asset URL and SHA-256.'],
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
