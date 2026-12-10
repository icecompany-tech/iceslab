import { useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { managedAdapters } from '@/lib/domain/coreCatalog'
import { useLocale } from '@/lib/i18n'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Input } from '@/ui/Field/Field'
import { Segmented } from '@/ui/Segmented/Segmented'
import AddCoreDialog from './AddCoreDialog'
import { MyNodes } from './MyNodes'
import { useInventory } from './hooks/useCatalog'
import { LoadState } from './Primitives'
import { useText, type InventoryRow, type Text } from './api'
import s from './releases.module.css'

function CoreDetails({ core, close }: { core: InventoryRow; close: () => void }) {
  const t = useText()
  return <Dialog title={core.name} closeLabel={t('Закрыть', 'Close')} onClose={close}
    footer={<Button onClick={close}>{t('Закрыть', 'Close')}</Button>}>
    <div className={s.dialogFields}>
      <p>{core.purpose}</p>
      <dl className={s.facts}>
        <div><dt>{t('Установка', 'Installation')}</dt><dd>{core.delivery}</dd></div>
        <div><dt>{t('Версия по умолчанию', 'Default version')}</dt><dd>{core.versions.join(' · ') || '—'}</dd></div>
        <div><dt>{t('Архитектуры', 'Architectures')}</dt><dd>{core.arches.join(' · ') || '—'}</dd></div>
        <div><dt>{t('Источник', 'Source')}</dt><dd>{core.sources.join(' · ') || '—'}</dd></div>
      </dl>
    </div>
  </Dialog>
}

function nodeCount(count: InventoryRow['nodeCount'], t: Text) {
  if (count == null) return '—'
  const form = new Intl.PluralRules('ru').select(count)
  return t(count + (form === 'one' ? ' нода' : form === 'few' ? ' ноды' : ' нод'), count + (count === 1 ? ' node' : ' nodes'))
}

export default function InventoryPage() {
  const { locale } = useLocale()
  const t = useText()
  const query = useInventory(locale)
  const navigate = useNavigate()
  const [params, setParams] = useSearchParams()
  const [search, setSearch] = useState('')
  const [details, setDetails] = useState<InventoryRow | null>(null)
  const [addOpener, setAddOpener] = useState<HTMLButtonElement | null>(null)
  const adapters = managedAdapters.filter(adapter => query.data?.some(core => core.id === adapter && core.capabilities?.versions))
  const term = search.trim().toLocaleLowerCase(locale)
  const rows = query.data?.filter(core => [core.name, core.purpose, ...core.sources].some(v => v.toLocaleLowerCase(locale).includes(term)))
  const headings = [t('Ядро', 'Core'), t('Версия по умолчанию', 'Default version'), t('Источник', 'Source'), t('Используют', 'Used by')]
  const tab = params.get('tab') === 'nodes' ? 'nodes' : 'cores'
  const tabs = <Segmented label={t('Раздел каталога', 'Catalogue section')} value={tab}
    options={[{ value: 'cores', label: t('Ядра', 'Cores') }, { value: 'nodes', label: t('Мои ноды', 'My nodes') }]}
    onChange={value => setParams(value === 'nodes' ? { tab: value } : {})} />
  if (tab === 'nodes' && query.data) return <MyNodes inventory={query.data} tabs={tabs} />
  return <div className={s.page}>
    <header className={s.header}><h1>{t('Каталог ядер', 'Core catalogue')}</h1>
      {adapters.length > 0 && <Button size="md" variant="primary" onClick={event => setAddOpener(event.currentTarget)}>+ {t('Добавить ядро', 'Add core')}</Button>}
    </header>
    <div className={s.catalogToolbar}>{tabs}
      <Input type="search" value={search} onChange={e => setSearch(e.target.value)}
        aria-label={t('Найти ядро или источник', 'Find a core or source')} placeholder={t('Найти ядро или источник', 'Find a core or source')} />
    </div>
    {!rows ? <LoadState error={query.error} retry={() => void query.refetch()} /> :
      <section className={s.inventory} aria-label={t('Ядра в каталоге', 'Catalogue cores')}>
        <h2 className={s.inventoryTitle}>{t('Ядра в каталоге', 'Catalogue cores')}</h2>
        <div className={s.inventoryHead} aria-hidden="true">{headings.map(h => <span key={h}>{h}</span>)}</div>
        {rows.map(core => <article key={core.id} className={s.inventoryRow}>
          <div><h3>{core.name}</h3><p>{core.purpose}</p></div>
          <div><small>{headings[1]}</small>{core.versions.length ? core.versions.map(v => <span key={v}>{v}</span>) : '—'}</div>
          <div><small>{headings[2]}</small>{core.sources.map(source => <code key={source}>{source}</code>)}</div>
          <div><small>{headings[3]}</small>{nodeCount(core.nodeCount, t)}</div>
          <div className={s.rowAction}>{core.id === 'hysteria' || core.capabilities?.versions || core.capabilities?.recipe
            ? <Link className={s.catalogLink} to={'/core-releases/' + encodeURIComponent(core.id)}>{core.capabilities?.recipe ? t('Открыть рецепт', 'Open recipe') : t('Управлять версиями', 'Manage versions')}</Link>
            : <button type="button" className={s.detailsLink} onClick={() => setDetails(core)}>{t('Подробнее', 'Details')}</button>}</div>
        </article>)}
        {rows.length === 0 && <p className={s.noRows} role="status">{t('Ядра не найдены', 'No cores found')}</p>}
      </section>}
    {details && <CoreDetails core={details} close={() => setDetails(null)} />}
    {addOpener && adapters.length > 0 && <AddCoreDialog adapters={adapters} close={() => {
      setAddOpener(null)
      requestAnimationFrame(() => addOpener.focus({ preventScroll: true }))
    }} created={id => navigate('/core-releases/' + encodeURIComponent(id))} />}
  </div>
}
