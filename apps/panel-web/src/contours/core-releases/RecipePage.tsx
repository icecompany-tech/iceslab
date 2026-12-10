import { useState } from 'react'
import type { CoreInstallRecipe } from '@iceslab/shared'
import { Link, useSearchParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { blankRecipe, getRecipe, getSelection, recipeCompatible, recipeFilled, recipeKey, saveSelection, selectionKey, type RecipeEngine, type RecipeSelection } from '@/lib/domain/coreRecipes'
import { isApiError } from '@/lib/net/errors'
import { Button } from '@/ui/Button/Button'
import { CoreRecipeFields } from '@/ui/CoreRecipeFields'
import { useText, errorText, type InventoryRow } from './api'
import { Box, Choice, LoadState } from './Primitives'
import { useCatalogNodes } from './hooks/useCatalog'
import s from './releases.module.css'

function Assignment({ engine, id, saved, defaults }: {
  engine: RecipeEngine; id: string; saved: RecipeSelection; defaults: CoreInstallRecipe | null
}) {
  const t = useText()
  const client = useQueryClient()
  const [base, setBase] = useState(saved)
  const [custom, setCustom] = useState(Boolean(saved.recipe))
  const [draft, setDraft] = useState(saved.recipe ?? defaults ?? blankRecipe(engine))
  const restore = (data: RecipeSelection) => {
    setBase(data)
    setCustom(Boolean(data.recipe))
    setDraft(data.recipe ?? defaults ?? blankRecipe(engine))
    client.setQueryData(selectionKey(id, engine), data)
  }
  const save = useMutation({ mutationFn: () => saveSelection(id, engine, custom ? draft : null, base.revision), onSuccess: restore })
  const reload = useMutation({ mutationFn: () => getSelection(id, engine), onSuccess: data => { restore(data); save.reset() } })
  const stale = isApiError(save.error) && save.error.code === 'RECIPE_CHANGED'
  const changed = JSON.stringify(custom ? draft : null) !== JSON.stringify(base.recipe)
  const busy = save.isPending || reload.isPending
  return <>
    <Choice label={t('Выбор для ноды', 'Node selection')} value={custom ? 'pin' : 'none'} disabled={busy}
      values={[[ 'none', t('Без отдельного назначения', 'No node assignment') ], [ 'pin', t('Закрепить компоненты', 'Pin components') ]]}
      change={value => setCustom(value === 'pin')} />
    {custom && <CoreRecipeFields recipe={draft} change={setDraft} disabled={busy} />}
    <p>{t('Назначение сохраняет выбор для следующей установки. Запустить установку можно в карточке ноды.',
      'The assignment saves the selection for the next installation. Start an installation from the node page.')}</p>
    {save.error && <p className={s.error} role="alert">{errorText(save.error, t)}</p>}
    {reload.error && <p className={s.error} role="alert">{errorText(reload.error, t)}</p>}
    {save.isSuccess && !changed && <small role="status">{t('Выбор сохранён', 'Selection saved')}</small>}
    <div className={s.actions}>
      {stale && <Button disabled={busy} onClick={() => reload.mutate()}>{t('Загрузить сохранённый выбор', 'Load saved selection')}</Button>}
      <Button loading={save.isPending} disabled={busy || stale || !changed || (custom && !recipeFilled(draft))}
        onClick={() => save.mutate()}>{t('Сохранить назначение', 'Save assignment')}</Button>
      <Link className={s.link} to={'/nodes/' + encodeURIComponent(id)}>{t('Открыть ноду', 'Open node')}</Link>
    </div>
  </>
}

export default function RecipePage({ engine, core }: { engine: RecipeEngine; core: InventoryRow }) {
  const t = useText()
  const [params] = useSearchParams()
  const [id, setId] = useState(() => params.get('node') ?? '')
  const spec = useQuery({ queryKey: recipeKey(engine), queryFn: () => getRecipe(engine), retry: false })
  const nodes = useCatalogNodes()
  const selection = useQuery({ queryKey: selectionKey(id, engine), queryFn: () => getSelection(id, engine), enabled: Boolean(id), retry: false })
  return <div className={s.page}>
    <div className={s.breadcrumb}><Link className={s.link} to="/core-releases">‹ {t('Каталог ядер', 'Core catalogue')}</Link></div>
    <header className={s.header}><h1>{core.name}</h1></header>
    {!spec.data ? <LoadState error={spec.error} retry={() => void spec.refetch()} /> : <div className={s.grid}>
      <Box title={t('Компоненты рецепта', 'Recipe components')}>
        <p>{core.delivery}</p>
        <small>{engine === 'naive' ? 'Linux · amd64 / arm64' : engine === 'tproxy-server' ? 'Linux · amd64'
          : t('Для сборки AmneziaWG нужны заголовки ядра Linux на ноде.', 'Building AmneziaWG requires Linux kernel headers on the node.')}</small>
        <dl className={s.facts}>{spec.data.sources.map(source => <div key={source.component + source.repository}>
          <dt>{source.component}</dt><dd><code>{source.repository}</code>{source.version && <> · <wbr /><code>{source.version}</code></>}</dd>
        </div>)}</dl>
        {spec.data.default ? <CoreRecipeFields recipe={spec.data.default} /> : <small>{t('Версия по умолчанию не задана', 'No default revision is configured')}</small>}
        {engine === 'tproxy-server' && <p>{t('Рецепт устанавливает комплект Telegram WEB. Домен, TLS и публикация сайта настраиваются отдельно.',
          'The recipe installs the Telegram WEB package. Domain, TLS and site activation are configured separately.')}</p>}
      </Box>
      <Box title={t('Назначение на ноду', 'Node assignment')}>
        {nodes.data ? <Choice label={t('Нода', 'Node')} value={id} change={setId}
          values={[[ '', t('Выберите ноду', 'Choose a node') ], ...nodes.data.nodes.filter(n => n.id === id || recipeCompatible(engine, n.cores?.arch)).map((n): [string, string] => [n.id, n.name])]} />
          : <LoadState error={nodes.error} retry={() => void nodes.refetch()} />}
        {id && (selection.data ? <Assignment key={id} id={id} engine={engine} saved={selection.data} defaults={spec.data.default} />
          : <LoadState error={selection.error} retry={() => void selection.refetch()} />)}
      </Box>
    </div>}
  </div>
}
