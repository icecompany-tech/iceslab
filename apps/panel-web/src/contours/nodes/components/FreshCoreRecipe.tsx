import type { CoreInstallRecipe } from '@iceslab/shared'
import { useQuery } from '@tanstack/react-query'
import { blankRecipe, getRecipe, recipeKey, type RecipeEngine } from '@/lib/domain/coreRecipes'
import { installError } from '@/lib/domain/nodeCoreInstall'
import { useLocale } from '@/lib/i18n'
import { Button } from '@/ui/Button/Button'
import { CoreRecipeFields } from '@/ui/CoreRecipeFields'
import styles from './nodes.module.css'

export function FreshCoreRecipe({ engine, value, change }: {
  engine: RecipeEngine; value?: CoreInstallRecipe; change: (recipe: CoreInstallRecipe | undefined) => void
}) {
  const { locale } = useLocale()
  const spec = useQuery({ queryKey: recipeKey(engine), queryFn: () => getRecipe(engine), retry: false })
  if (spec.isError) return <p role="alert">{installError(spec.error, locale)} <Button onClick={() => void spec.refetch()}>{locale === 'ru' ? 'Повторить' : 'Retry'}</Button></p>
  if (!spec.data) return <p role="status">{locale === 'ru' ? 'Загружаем рецепт…' : 'Loading recipe…'}</p>
  return <div className={styles.installForm}>
    <CoreRecipeFields recipe={value ?? spec.data.default ?? blankRecipe(engine)} change={change} />
    {value && spec.data.default && <Button onClick={() => change(undefined)}>{locale === 'ru' ? 'Вернуть выбор по умолчанию' : 'Use catalogue defaults'}</Button>}
    {engine === 'tproxy-server' && <small>{locale === 'ru' ? 'Комплект для amd64. Домен и TLS настраиваются отдельно.' :
      'Package for amd64. Configure the domain and TLS separately.'}</small>}
  </div>
}
