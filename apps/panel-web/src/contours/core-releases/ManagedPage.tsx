import { useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { Button } from '@/ui/Button/Button'
import { Icon } from '@/ui/Icon/Icon'
import { useLocale } from '@/lib/i18n'
import { fmtDateTime } from '@/lib/format'
import { errorText, inventoryKey, useText, type InventoryRow } from './api'
import { choicesQueryKey } from '@/lib/domain/coreCatalog'
import { getManagedCatalog, managedKey, updateManaged, type Architecture } from './hooks/catalogApi'
import { useInventory } from './hooks/useCatalog'
import { Box, Choice, LoadState } from './Primitives'
import { ReleaseVersions } from './ReleaseVersions'
import { DownloadDialog, UploadDialog } from './ManagedDialogs'
import { LastCheck, SourceForm } from './ManagedSource'
import AddCoreDialog from './AddCoreDialog'
import s from './releases.module.css'

type Operation = { path: string; method: 'PUT' | 'POST'; body: unknown }
type View = 'versions' | 'source'
type Modal = 'download' | 'upload' | 'add'

function ManagedCatalogue({ core }: { core: InventoryRow }) {
  const t = useText()
  const { locale } = useLocale()
  const navigate = useNavigate()
  const client = useQueryClient()
  const { id } = core
  const query = useQuery({ queryKey: managedKey(id), queryFn: () => getManagedCatalog(id), retry: false })
  const [view, setView] = useState<View>('versions')
  const [modal, setModal] = useState<Modal>()
  const opener = useRef<HTMLButtonElement>(null)
  const dismiss = () => {
    const button = opener.current
    setModal(undefined)
    requestAnimationFrame(() => button?.focus({ preventScroll: true }))
  }
  const [arch, setArch] = useState<Architecture>('amd64')
  const mutation = useMutation({
    mutationFn: (op: Operation) => updateManaged(id, op.path, op.method, op.body),
    onSuccess: data => {
      client.setQueryData(managedKey(id), data)
      void client.invalidateQueries({ queryKey: inventoryKey })
      void client.invalidateQueries({ queryKey: [...choicesQueryKey, id] })
      if (modal === 'download' || modal === 'upload') dismiss()
    },
  })
  const run = (path: string, method: Operation['method'], body: unknown) => mutation.mutate({ path, method, body })
  const open = (value: Modal, button: HTMLButtonElement) => { mutation.reset(); opener.current = button; setModal(value) }
  const close = () => { if (!mutation.isPending) { mutation.reset(); dismiss() } }
  const data = query.data
  const repository = data?.settings.repository ?? core.sources[0]
  const github = core.capabilities?.github === true
  const upload = core.capabilities?.upload === true
  const originLabels = {
    builtin: t('Встроенная', 'Built-in'), manual: t('Загружена вручную', 'Manual import'),
    auto: t('Автоимпорт', 'Auto-import'), discovered: t('Найдена на GitHub', 'Discovered on GitHub'), custom: t('Своя сборка', 'Custom build'),
  }
  const rows = data?.releases.map(release => ({
    ...release, id: release.version, label: release.version, origin: originLabels[release.origin],
    recommended: release.version === data.recommended, visible: release.visibleArches.length > 0,
    canRecommend: release.compatible && release.visibleArches.length > 0,
    canShow: release.compatible && release.assets.some(asset => asset.verified),
  })) ?? []
  return <div className={s.page}>
    <div className={s.breadcrumb}><Link className={s.link} to="/core-releases">‹ {t('Каталог ядер', 'Core catalogue')}</Link></div>
    <header className={s.header}>
      <div className={s.actions}><h1>{core.name}</h1>{repository && <code className={s.muted}>{repository}</code>}</div>
      <div className={s.actions}>
        {(upload || id === 'xray') && <Button size="md" disabled={mutation.isPending}
          onClick={event => open(upload && id !== 'xray' ? 'upload' : 'add', event.currentTarget)}>{t('Своя сборка', 'Custom build')}</Button>}
        {github && <Button variant="primary" size="md" icon={<Icon name="arrowDown" />} disabled={!data || !repository || mutation.isPending}
          onClick={event => open('download', event.currentTarget)}>{t('Скачать с GitHub', 'Download from GitHub')}</Button>}
      </div>
    </header>
    {github && <div className={s.detailTabs} aria-label={t('Раздел каталога', 'Catalogue section')}>
      <button type="button" aria-pressed={view === 'versions'} onClick={() => setView('versions')}>{t('Версии', 'Versions')}</button>
      <button type="button" aria-pressed={view === 'source'} onClick={() => setView('source')}>{t('Автоимпорт', 'Auto-import')}</button>
    </div>}
    {mutation.isError && !modal && <p role="alert" className={s.error}>{errorText(mutation.error, t)}</p>}
    {!data ? <LoadState error={query.error} retry={() => void query.refetch()} /> :
      view === 'source' && github ? <div className={s.grid + ' ' + s.sourceGrid}>
        <SourceForm key={JSON.stringify(data.settings)} initial={data.settings} pending={mutation.isPending}
          save={form => run('/source', 'PUT', form)} scan={() => run('/scan', 'POST', {})} />
        <LastCheck data={data} pending={mutation.isPending} retry={(version, architecture) => run('/retry', 'POST', { version, arch: architecture })} />
      </div> : <>
        <ReleaseVersions rows={rows} pending={mutation.isPending}
          setVisibility={(row, visibility) => run('/visibility', 'PUT', { version: row.id, visibility })}
          recommend={row => run('/recommendation', 'PUT', { version: row.id })} />
        <div className={s.summaryGrid}>
          <Box title={t('В мастере установки', 'In the installation wizard')}>
            <Choice label={t('Архитектура', 'Architecture')} value={arch} change={v => setArch(v as Architecture)}
              values={['amd64', 'arm64', 'armv7'].map(value => [value, 'Linux · ' + value])} />
            <ul className={s.previewList}>{data.releases.filter(row => row.visibleArches.includes(arch)).map(row =>
              <li key={row.version}><code>{row.version}</code>{row.version === data.recommended && <small>{t('По умолчанию', 'Default')}</small>}</li>)}</ul>
            {!data.releases.some(row => row.visibleArches.includes(arch)) && <p>{t('Для этой архитектуры нет доступных версий.', 'No version is available for this architecture.')}</p>}
            <small>{t('Чтобы скрыть версию по умолчанию, сначала выберите другую.', 'To hide the default release, select a different default first.')}</small>
          </Box>
          {github && <Box title={t('Автоимпорт', 'Auto-import')} extra={<small>{data.settings.enabled ? t('Включён', 'Enabled') : t('Выключен', 'Disabled')}</small>}>
            <p>{t('Интервал проверки', 'Check interval')} · {data.settings.intervalHours} {t('ч', 'h')} · {data.settings.prereleases ? t('включая предварительные', 'including prereleases') : t('стабильные релизы', 'stable releases')}</p>
            {data.nextCheckAt && <small>{t('Следующая проверка', 'Next check')} · {fmtDateTime(data.nextCheckAt, locale)}</small>}
            {data.lastError && <p className={s.warn}>{t('Последняя проверка требует внимания', 'The last check needs attention')}</p>}
            <div><Button onClick={() => setView('source')}>{t('Настроить', 'Configure')}</Button></div>
          </Box>}
        </div>
      </>}
    {modal === 'download' && repository && <DownloadDialog id={id} repository={repository}
      action={{ pending: mutation.isPending, error: mutation.error, close }} submit={input => run('/download', 'POST', input)} />}
    {modal === 'upload' && <UploadDialog action={{ pending: mutation.isPending, error: mutation.error, close }}
      submit={body => run('/custom', 'POST', body)} />}
    {modal === 'add' && <AddCoreDialog initialSource="custom" close={close} created={created => navigate('/core-releases/' + encodeURIComponent(created))} />}
  </div>
}

export default function ManagedPage() {
  const { catalogId } = useParams()
  const { locale } = useLocale()
  const t = useText()
  const inventory = useInventory(locale)
  if (!inventory.data) return <LoadState error={inventory.error} retry={() => void inventory.refetch()} />
  const core = inventory.data.find(item => item.id === catalogId)
  if (!core?.capabilities?.versions) return <Box title={t('Управление версиями недоступно', 'Version management unavailable')}>
    <Link className={s.link} to="/core-releases">{t('К каталогу ядер', 'Back to core catalogue')}</Link>
  </Box>
  return <ManagedCatalogue key={core.id} core={core} />
}
