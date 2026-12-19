import type { CoreInstallRecipe } from '@iceslab/shared'
import { recipeEntries, recipeFieldKind, recipePairValid, validRecipeValue } from '@/lib/domain/coreRecipes'
import { useLocale } from '@/lib/i18n'
import { Field, Input } from '@/ui/Field/Field'

const labels: Record<string, [string, string]> = {
  caddy: ['Версия Caddy', 'Caddy version'], xcaddy: ['Версия xcaddy', 'xcaddy version'],
  forwardproxy: ['Версия forwardproxy', 'forwardproxy version'],
  moduleTag: ['Тег модуля', 'Module tag'], moduleCommit: ['Коммит модуля', 'Module commit'],
  toolsTag: ['Тег утилит', 'Tools tag'], toolsCommit: ['Коммит утилит', 'Tools commit'],
  commit: ['Коммит tproxy-server', 'tproxy-server commit'],
}
export function CoreRecipeFields({ recipe, change, disabled = false }: {
  recipe: CoreInstallRecipe; change?: (recipe: CoreInstallRecipe) => void; disabled?: boolean
}) {
  const { locale } = useLocale()
  return <>{recipeEntries(recipe).map(([key, value]) => {
    const label = labels[key]?.[locale === 'ru' ? 0 : 1] ?? key
    const hints = {
      tag: locale === 'ru' ? 'Тег версии v3.1.x или v1.0.x' : 'Use a v3.1.x or v1.0.x version tag',
      pseudo: locale === 'ru' ? 'Псевдоверсия Go в формате v0.0.0-YYYYMMDDhhmmss-xxxxxxxxxxxx' : 'Use a Go pseudo-version in the form v0.0.0-YYYYMMDDhhmmss-xxxxxxxxxxxx',
      commit: locale === 'ru' ? 'Полный SHA коммита из 40 строчных шестнадцатеричных символов' : 'Full 40-character lowercase commit SHA',
      version: locale === 'ru' ? 'Версия Go-модуля, например v2.11.7' : 'Go module version, e.g. v2.11.7',
    }
    return <Field key={key} label={label} error={change && value && !validRecipeValue(key, value) ? hints[recipeFieldKind(key)] : undefined}>{props => <Input {...props} mono value={value} required disabled={disabled}
      readOnly={!change} onChange={event => change?.({ ...recipe, [key]: event.target.value.trim() })} />}</Field>
  })}{change && recipe.engine === 'amneziawg' && !recipePairValid(recipe) && <small role="status">{locale === 'ru'
    ? 'Выберите модуль и утилиты одной ветки. Для 1.0 используйте теги и коммиты из каталога.'
    : 'Choose matching module and tools branches. For 1.0, use tags and commits from the catalogue.'}</small>}</>
}
