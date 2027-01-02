import { useState } from 'react'
import type { CoreArch, CoreInstallRecipe } from '@iceslab/shared'
import { useQuery } from '@tanstack/react-query'
import { blankRecipe, getRecipe, getSelection, isRecipeEngine, recipeCompatible, recipeFilled, recipeKey, selectionKey, type RecipeEngine } from '@/lib/domain/coreRecipes'
import { isManagedAdapter, catalogAdapters } from '@/lib/domain/coreCatalog'
import { getInstallCores, installError, installInventoryKey, installReleases, type InstallTarget } from '@/lib/domain/nodeCoreInstall'
import { useLocale } from '@/lib/i18n'
import { CoreRecipeFields } from '@/ui/CoreRecipeFields'
import { Button } from '@/ui/Button/Button'
import { Field } from '@/ui/Field/Field'
import { Select } from '@/ui/Select/Select'
import styles from './nodes.module.css'

function ChoiceFailure({ error, retry }: { error: unknown; retry: () => void }) {
  const { locale } = useLocale()
  return <div role="alert">{installError(error, locale)} <Button onClick={retry}>{locale === 'ru' ? 'Повторить' : 'Retry'}</Button></div>
}

function Revisions({ initial, saved, review }: {
  initial: CoreInstallRecipe; saved: CoreInstallRecipe | null; review: (target: InstallTarget) => void
}) {
  const { locale } = useLocale()
  const ru = locale === 'ru'
  const [draft, setDraft] = useState(saved ?? initial)
  return <>
    <CoreRecipeFields recipe={draft} change={setDraft} />
    <div className={styles.installChoices}>
      <Button onClick={() => setDraft(initial)}>{ru ? 'По умолчанию' : 'Use defaults'}</Button>
      {saved && <Button onClick={() => setDraft(saved)}>{ru ? 'Выбор ноды' : 'Use node selection'}</Button>}
    </div>
    {draft.engine === 'tproxy-server' && <p>{ru ? 'Устанавливается комплект Telegram WEB для amd64. Домен и TLS настраиваются отдельно.' :
      'Installs the Telegram WEB package for amd64. Configure the domain and TLS separately.'}</p>}
    <Button variant="primary" disabled={!recipeFilled(draft)} onClick={() => review({ engine: draft.engine, recipe: draft })}>
      {ru ? 'Перейти к подтверждению' : 'Review installation'}</Button>
  </>
}

function RecipeTarget({ engine, nodeId, review }: { engine: RecipeEngine; nodeId: string; review: (target: InstallTarget) => void }) {
  const { locale } = useLocale()
  const spec = useQuery({ queryKey: recipeKey(engine), queryFn: () => getRecipe(engine), retry: false })
  const saved = useQuery({ queryKey: selectionKey(nodeId, engine), queryFn: () => getSelection(nodeId, engine), retry: false })
  if (spec.isError) return <ChoiceFailure error={spec.error} retry={() => void spec.refetch()} />
  if (saved.isError) return <ChoiceFailure error={saved.error} retry={() => void saved.refetch()} />
  if (!spec.data || !saved.data) return <p role="status">{locale === 'ru' ? 'Загружаем рецепт…' : 'Loading recipe…'}</p>
  return <Revisions initial={spec.data.default ?? blankRecipe(engine)} saved={saved.data.recipe} review={review} />
}

function ReleaseTarget({ engine, arch, review }: { engine: string; arch: CoreArch; review: (target: InstallTarget) => void }) {
  const { locale } = useLocale()
  const [label, choose] = useState('')
  const options = useQuery({ queryKey: engine === 'hysteria' ? ['core-release-choices', engine, 'installation', arch] : ['core-catalog-choices', engine, 'installation', arch], queryFn: () => installReleases(engine, arch), retry: false })
  if (options.isError) return <ChoiceFailure error={options.error} retry={() => void options.refetch()} />
  if (!options.data) return <p role="status">{locale === 'ru' ? 'Загружаем версии…' : 'Loading releases…'}</p>
  if (!options.data.length) return <p role="status">{locale === 'ru' ? 'Для этой архитектуры нет доступных релизов.' : 'No releases are available for this architecture.'}</p>
  return <>
    <Field label={locale === 'ru' ? 'Релиз' : 'Release'}>{props => <Select {...props} value={label} onChange={event => choose(event.target.value)}
      options={[{ value: '', label: locale === 'ru' ? 'Выберите версию' : 'Choose a version' }, ...options.data.map(row => ({ value: row.label, label: row.name }))]} />}</Field>
    <Button variant="primary" disabled={!options.data.some(row => row.label === label)} onClick={() => review({ engine, release: label })}>
      {locale === 'ru' ? 'Перейти к подтверждению' : 'Review installation'}</Button>
  </>
}

export function InstallTargetPicker({ nodeId, arch, review }: { nodeId: string; arch?: CoreArch; review: (target: InstallTarget) => void }) {
  const { locale } = useLocale()
  const ru = locale === 'ru'
  const [engine, setEngine] = useState('')
  const inventory = useQuery({ queryKey: installInventoryKey(locale), queryFn: () => getInstallCores(locale), retry: false })
  if (inventory.isError) return <ChoiceFailure error={inventory.error} retry={() => void inventory.refetch()} />
  if (!inventory.data) return <p role="status">{ru ? 'Загружаем каталог…' : 'Loading catalogue…'}</p>
  const cores = inventory.data.filter(row => row.capabilities?.recipe || (row.id === 'hysteria' && row.capabilities?.versions) ||
    (isManagedAdapter(row.id) && row.capabilities?.versions && (!arch || catalogAdapters[row.id].arches.includes(arch))))
    .filter(row => recipeCompatible(row.id, arch))
  return <div className={styles.installForm}>
    <Field label={ru ? 'Ядро или комплект' : 'Core or package'}>{props =>
      <Select {...props} value={engine} onChange={event => setEngine(event.target.value)} options={[
        { value: '', label: ru ? 'Выберите ядро' : 'Choose a core' }, ...cores.map(row => ({ value: row.id, label: row.name })),
      ]} />}</Field>
    {!arch && <p>{ru ? 'Архитектура ноды пока неизвестна.' : 'The node architecture has not been reported yet.'}</p>}
    {arch && cores.some(row => row.id === engine) && (isRecipeEngine(engine)
      ? <RecipeTarget key={engine} engine={engine} nodeId={nodeId} review={review} />
      : <ReleaseTarget key={engine} engine={engine} arch={arch} review={review} />)}
  </div>
}
