import { useState, type ReactNode } from 'react'
import { catalogAdapters, isManagedAdapter, type ManagedAdapter } from '@/lib/domain/coreCatalog'
import { componentsOfEngine } from '@iceslab/shared'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useCatalogNodes, useCatalogRegions } from './hooks/useCatalog'
import { updateNode, type Node } from '@/lib/old/nodes'
import { Button } from '@/ui/Button/Button'
import { Input } from '@/ui/Field/Field'
import { AssignDialog, CatalogueNodes, type CatalogueNode, type AssignmentCore } from './CatalogueNodes'
import { arches, inventoryKey, useText, type InventoryRow } from './api'
import { LoadState } from './Primitives'
import s from './releases.module.css'

function releasePlan(node: Node, inventory: InventoryRow[], location: string | null): CatalogueNode {
  const installed = (node.cores?.cores ?? []).filter(core => core.installed === true || (core.installed !== false && (core.version || core.toolsVersion)))
  const arch = arches.find(arch => arch === node.cores?.arch) ?? null
  const intended = node.intendedEngines ?? []
  return {
    id: node.id, name: node.name, location, arch,
    assignable: arch && node.coreVersions != null ? intended.filter(isManagedAdapter).filter(adapter =>
      catalogAdapters[adapter].arches.includes(arch) && inventory.some(row => row.id === adapter && row.capabilities?.versions)) : [],
    installed: installed.map(core => {
      const adapter = core.engine ?? core.name
      return { name: inventory.find(row => row.id === adapter)?.name ?? adapter,
        version: [core.version, core.toolsVersion].filter(Boolean).join(' · ') || null }
    }),
    selected: intended.flatMap(adapter => {
      const pin = componentsOfEngine(adapter).map(component => node.coreVersions?.[component]).filter(Boolean).join(' · ')
      const [catalogId, version] = pin?.includes('@') ? pin.split('@', 2) : [adapter, pin]
      const core = inventory.find(row => row.id === catalogId)
      const unsupported = Boolean(arch && isManagedAdapter(adapter) && !catalogAdapters[adapter].arches.includes(arch))
      if (!pin && unsupported) return []
      const selected = version || core?.versions.join(' · ')
      if (!selected) return []
      return [{ catalogId: catalogId ?? adapter, name: core?.name ?? adapter, version: selected, unsupported,
        matches: catalogId === adapter && installed.some(item => (item.engine ?? item.name) === adapter && item.version === selected) }]
    }),
  }
}

export function MyNodes({ inventory, tabs }: { inventory: InventoryRow[]; tabs: ReactNode }) {
  const t = useText()
  const query = useCatalogNodes()
  const regions = useCatalogRegions()
  const client = useQueryClient()
  const [search, setSearch] = useState('')
  const [selected, select] = useState('')
  const [dialog, open] = useState<{ node: CatalogueNode; opener: HTMLButtonElement } | null>(null)
  const close = () => {
    open(null)
    requestAnimationFrame(() => dialog?.opener.focus({ preventScroll: true }))
  }
  const plans = query.data?.nodes.map(node => releasePlan(node, inventory,
    regions.data?.regions.find(region => region.id === node.regionId)?.name ?? node.countryCode))
  const term = search.trim().toLocaleLowerCase()
  const found = plans?.filter(node => [node.name, node.location ?? '', ...node.installed.map(core => core.name),
    ...node.selected.map(core => core.name)].some(value => value.toLocaleLowerCase().includes(term)))
  const active = found?.find(node => node.id === selected)
  const target = dialog?.node ?? active
  const cores: AssignmentCore[] = inventory.flatMap(({ id, name, adapter, capabilities }) =>
    isManagedAdapter(adapter) && capabilities?.versions && target?.assignable.includes(adapter) ? [{ id, name, adapter }] : [])
  const mutation = useMutation({
    mutationFn: ({ id, adapter, label }: { id: string; adapter: ManagedAdapter; label: string }) => updateNode(id, { coreVersions: { [catalogAdapters[adapter].component]: label } }),
    onSuccess: async (_, args) => {
      await Promise.all([client.invalidateQueries({ queryKey: ['fleet'] }), client.invalidateQueries({ queryKey: ['node', args.id] }),
        client.invalidateQueries({ queryKey: inventoryKey })])
      close()
    },
  })
  return <div className={s.page}>
    <header className={s.header}><h1>{t('Каталог ядер', 'Core catalogue')}</h1>
      <Button size="md" variant="primary" disabled={!active || !cores.length} onClick={event => {
        if (active && cores.length) { mutation.reset(); open({ node: active, opener: event.currentTarget }) }
      }}>{t('Назначить релиз', 'Assign release')}</Button>
    </header>
    <div className={s.catalogToolbar}>{tabs}
      <Input type="search" aria-label={t('Найти ноду или ядро', 'Find a node or core')} placeholder={t('Найти ноду или ядро', 'Find a node or core')}
        value={search} onChange={event => setSearch(event.target.value)} />
    </div>
    {active && !active.assignable.length && <p className={s.muted}>{t('Для назначения выберите ядро, для которого каталог поддерживает архитектуру этой ноды.',
      'Assignment requires a selected core with catalogue support for the node’s reported architecture.')}</p>}
    {found ? <CatalogueNodes nodes={found} selected={selected} choose={node => select(node.id)} />
      : <LoadState error={query.error} retry={() => void query.refetch()} />}
    {dialog && <AssignDialog node={dialog.node} cores={cores} pending={mutation.isPending} error={mutation.error}
      close={() => { if (!mutation.isPending) close() }} save={(adapter, label) => mutation.mutate({ id: dialog.node.id, adapter, label })} />}
  </div>
}
