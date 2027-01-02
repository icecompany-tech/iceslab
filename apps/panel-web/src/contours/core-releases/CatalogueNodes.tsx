import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Choice, LoadState } from './Primitives'
import { errorText, useText } from './api'
import { choicesQueryKey, getCoreChoices, type ManagedAdapter } from '@/lib/domain/coreCatalog'
import type { Architecture } from './hooks/catalogApi'
import s from './releases.module.css'

export interface NodeRelease {
  catalogId: string
  name: string
  version: string
  matches: boolean
  unsupported: boolean
}
export interface CatalogueNode {
  id: string
  name: string
  location: string | null
  arch: Architecture | null
  assignable: ManagedAdapter[]
  installed: { name: string; version: string | null }[]
  selected: NodeRelease[]
}
export interface AssignmentCore { id: string; name: string; adapter: ManagedAdapter }

export function CatalogueNodes({ nodes, selected, choose }: {
  nodes: CatalogueNode[]; selected: string; choose: (node: CatalogueNode) => void
}) {
  const t = useText()
  const headings = [t('Нода', 'Node'), t('Архитектура', 'Architecture'), t('Установлено', 'Installed'),
    t('Выбрано для установки', 'Selected for installation'), t('Состояние', 'Status')]
  return <section className={s.inventory}>
    <h2 className={s.inventoryTitle}>{t('Мои ноды', 'My nodes')}</h2>
    <div className={s.nodesHead} aria-hidden="true">{headings.map(title => <span key={title}>{title}</span>)}</div>
    {nodes.map(node => <article key={node.id} className={s.nodesRow}>
      <div className={s.nodeName}>
        <input type="radio" name="core-catalogue-node" aria-label={node.name} checked={selected === node.id} onChange={() => choose(node)} />
        <div><h3>{node.name}</h3>{node.location && <p>{node.location}</p>}</div>
      </div>
      <div><small>{headings[1]}</small><code>{node.arch ?? '—'}</code></div>
      <div><small>{headings[2]}</small>{node.installed.length ? node.installed.map((core, i) =>
        <span key={core.name + ':' + i}>{core.name} {core.version && <code>{core.version}</code>}</span>) : '—'}</div>
      <div><small>{headings[3]}</small>{node.selected.length ? node.selected.map(core =>
        <span key={core.catalogId}>{core.name} · <code>{core.version}</code></span>) : '—'}</div>
      <div><small>{headings[4]}</small>{!node.selected.length ? '—' : node.selected.some(plan => plan.unsupported)
        ? t('Нет пакета для архитектуры', 'No package for this architecture') : node.selected.every(plan => plan.matches)
        ? t('Совпадает', 'Matches') : t('При новой установке', 'On next installation')}</div>
    </article>)}
    {!nodes.length && <p className={s.noRows} role="status">{t('Ноды не найдены', 'No nodes found')}</p>}
  </section>
}

export function AssignDialog({ node, cores, pending, error, close, save }: {
  node: CatalogueNode; cores: AssignmentCore[]; pending: boolean; error: unknown
  close: () => void; save: (adapter: ManagedAdapter, label: string) => void
}) {
  const t = useText()
  const current = node.selected.find(selection => cores.some(item => item.id === selection.catalogId))
  const [coreId, selectCore] = useState(current?.catalogId ?? '')
  const [version, selectVersion] = useState(current?.version ?? '')
  const core = cores.find(item => item.id === coreId) ?? cores[0]
  const query = useQuery({ queryKey: [...choicesQueryKey, core?.id, node.arch], retry: false,
    enabled: Boolean(core && node.arch), queryFn: () => getCoreChoices(core!.id, node.arch!) })
  const versions = query.data?.releases ?? []
  const preferred = version || query.data?.recommended
  const selected = versions.find(item => item.label === preferred || item.version === preferred) ?? (version ? undefined : versions[0])
  const options: [string, string][] = versions.map(item => [item.label, item.version])
  if (version && !selected) options.unshift([version, version + ' · ' + t('недоступна для назначения', 'unavailable for assignment')])
  return <Dialog size="window" title={t('Назначить релиз', 'Assign release')} closeLabel={t('Закрыть', 'Close')} onClose={close}
    footer={<><Button disabled={pending} onClick={close}>{t('Отмена', 'Cancel')}</Button>
      <Button variant="primary" loading={pending} disabled={!core || !selected || query.isError}
        onClick={() => { if (core && selected) save(core.adapter, selected.label) }}>{t('Сохранить назначение', 'Save assignment')}</Button></>}>
    <div className={s.catalogDialog}>
      <div><small>{t('Нода', 'Node')}</small><p><code>{node.name}{node.arch && ' · Linux ' + node.arch}</code></p></div>
      {node.arch && core ? <>
        <Choice label={t('Ядро', 'Core')} value={core.id} values={cores.map(item => [item.id, item.name])} disabled={pending}
          change={id => { selectCore(id); selectVersion(node.selected.find(item => item.catalogId === id)?.version ?? '') }} />
        {!query.data && <LoadState error={query.error} retry={() => void query.refetch()} />}
        {query.data && !versions.length && <p role="status">{t('Нет доступных релизов для этой архитектуры.', 'No releases are available for this architecture.')}</p>}
        {query.data && options.length > 0 && <Choice label={t('Релиз', 'Release')} value={selected?.label ?? version} values={options} change={selectVersion} disabled={pending} />}
        <div className={s.dialogNote}>
          <span>{t('Сейчас на ноде', 'Currently on the node')} · {node.installed.map(item => [item.name, item.version].filter(Boolean).join(' ')).join(' · ') || '—'}</span>
          {selected && <strong>{t('При следующей установке', 'On the next installation')} · {core.name} {selected.version}</strong>}
        </div>
        <p className={s.muted}>{t('Текущий процесс продолжит работу до переустановки.',
          'The current process continues running until reinstallation.')}</p>
      </> : <p role="status">{t('Архитектура ноды или каталог недоступны.', 'The node architecture or catalogue is unavailable.')}</p>}
      {error != null && <p role="alert" className={s.error}>{errorText(error, t)}</p>}
    </div>
  </Dialog>
}
