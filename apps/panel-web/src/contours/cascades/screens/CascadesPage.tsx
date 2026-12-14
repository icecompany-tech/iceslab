import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { CascadeCard } from '@/contours/cascades/components/CascadeCard'
import { CascadeColumnsPanel } from '@/contours/cascades/components/CascadeColumnsPanel'
import styles from '@/contours/cascades/components/cascades.module.css'
import { DICT } from '@/contours/cascades/dict'
import { useBindingsAll, useCascadeStatuses, useCascadesList, useFleet, useOldSquads, useOutbounds, useRoutePolicies } from '@/contours/cascades/hooks/useCascades'
import { MAX_POSITIONS } from '@/contours/cascades/lib/cascadeForm'
import { cascadeRow, type CascadeRow } from '@/contours/cascades/lib/rows'
import { CASCADE_COLUMNS, loadCascadeColumnView, visibleCascadeColumns, type CascadeColumnId, type CascadeColumnView } from '@/contours/cascades/lib/columns'
import { useOverview } from '@/lib/domain/overview'
import { fmtBytes } from '@/lib/format'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { readStored, writeStored } from '@/lib/storage'
import type { CascadeStatus } from '@/lib/old/cascades'
import { Chip } from '@/ui/Chip/Chip'
import { Field } from '@/ui/Field/Field'
import { HopMeter } from '@/ui/HopMeter/HopMeter'
import { Icon } from '@/ui/Icon/Icon'
import { Popover } from '@/ui/Popover/Popover'
import { QueryFailed, QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { RegistryIcon } from '@/ui/Icon/RegistryIcon'
import { Segmented } from '@/ui/Segmented/Segmented'
import { Select } from '@/ui/Select/Select'
import { Button } from '@/ui/Button/Button'

type View = 'cards' | 'list'
type Density = 'compact' | 'normal' | 'relaxed'
type ChipValue = 'all' | 'on' | 'off' | 'broken'
interface Filters {
  entry: string
  exit: string
  protocol: string
  squad: string
}
const NO_FILTERS: Filters = { entry: '', exit: '', protocol: '', squad: '' }
const NO_POLICIES: never[] = []

const unique = (list: readonly string[]) => [...new Set(list.filter(Boolean))].sort()

export default function CascadesPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const navigate = useNavigate()
  const cascades = useCascadesList()
  const fleet = useFleet()
  const overview = useOverview()
  const bindings = useBindingsAll()
  const squads = useOldSquads()
  const policies = useRoutePolicies()
  const outbounds = useOutbounds()
  const list = useMemo(() => cascades.data?.cascades ?? [], [cascades.data])
  const onIds = useMemo(() => list.filter((c) => c.enabled).map((c) => c.id), [list])
  const statuses = useCascadeStatuses(onIds)
  const [view, setView] = useState<View>('cards')
  const [density, setDensityState] = useState<Density>(() => readStored('iceslab:cascade-density:v1', (value) => value === 'compact' || value === 'normal' || value === 'relaxed' ? value : 'normal') ?? 'normal')
  const [columnView, setColumnView] = useState<CascadeColumnView>(loadCascadeColumnView)
  const [draggedColumn, setDraggedColumn] = useState<CascadeColumnId | null>(null)
  const [page, setPage] = useState(0)
  const [pageOverride, setPageOverride] = useState<number | null>(null)
  const [autoPageSize, setAutoPageSize] = useState(10)
  const previousAutoPageSize = useRef(10)
  const pageRef = useRef(0)
  const pageRoot = useRef<HTMLDivElement>(null)
  const toolbar = useRef<HTMLDivElement>(null)
  const tableBox = useRef<HTMLElement>(null)
  const [chip, setChip] = useState<ChipValue>('all')
  const [search, setSearch] = useState('')
  const [filters, setFilters] = useState<Filters>(NO_FILTERS)

  useEffect(() => { pageRef.current = page }, [page])
  const saveColumnView = (next: CascadeColumnView) => {
    setColumnView(next)
    writeStored('iceslab:cascade-columns:v1', next)
  }
  const setDensity = (next: Density) => {
    setDensityState(next)
    writeStored('iceslab:cascade-density:v1', next)
  }

  const nodeById = new Map((fleet.data?.nodes ?? []).map((n) => [n.id, n]))
  const todayById = new Map((overview.data?.nodes ?? []).map((n) => [n.id, n.todayBytes]))
  const statusById = new Map<string, CascadeStatus | undefined>(onIds.map((id, i) => [id, statuses[i]?.data]))
  const sideFailed = bindings.isError || squads.isError || policies.isError
  const rows: CascadeRow[] = list.map((c) =>
    cascadeRow(
      c,
      {
        nodeById,
        outboundById: outbounds.data ? new Map(outbounds.data.outbounds.map((o) => [o.id, o])) : null,
        statusOf: (id) => statusById.get(id),
        todayOf: (id) => todayById.get(id),
        bindings: bindings.data?.bindings,
        squads: squads.data?.squads,
        policies: policies.data?.policies ?? (policies.isError ? NO_POLICIES : undefined),
      },
      words,
    ),
  )
  const countryOf = (id: string) => nodeById.get(id)?.countryCode ?? ''
  const needle = search.trim().toLowerCase()
  const filtered = rows.filter((r) => {
    if (needle && !`${r.cascade.name} ${r.nodeNames.map((n) => n.name).join(' ')}`.toLowerCase().includes(needle)) return false
    if (filters.entry && !r.shape.entryNodeIds.some((id) => countryOf(id) === filters.entry)) return false
    if (filters.exit && !r.shape.countries.includes(filters.exit)) return false
    if (filters.protocol && r.shape.entryProtocol !== filters.protocol) return false
    if (filters.squad && !r.reach?.squads.some((s) => s.name === filters.squad)) return false
    return true
  })
  const count = (value: ChipValue) => {
    switch (value) {
      case 'all':
        return filtered.length
      case 'on':
        return filtered.filter((r) => r.cascade.enabled).length
      case 'off':
        return filtered.filter((r) => !r.cascade.enabled).length
      case 'broken':
        return filtered.filter((r) => r.problem).length
    }
  }
  const shown = filtered.filter((r) => {
    switch (chip) {
      case 'all':
        return true
      case 'on':
        return r.cascade.enabled
      case 'off':
        return !r.cascade.enabled
      case 'broken':
        return r.problem
    }
  })
  const active = Object.values(filters).filter(Boolean).length
  const columns = visibleCascadeColumns(columnView)
  const perPage = pageOverride ?? autoPageSize
  const lastPage = Math.max(0, Math.ceil(shown.length / perPage) - 1)
  const currentPage = Math.min(page, lastPage)
  const start = currentPage * perPage
  const visible = shown.slice(start, start + perPage)
  const columnLabels: Record<CascadeColumnId, string> = {
    cascade: words.colCascade,
    hops: words.colHops,
    path: words.colPath,
    reach: words.colReach,
    today: words.colToday,
    push: words.colPush,
  }
  const hasTable = view === 'list' && shown.length > 0
  useLayoutEffect(() => {
    if (!hasTable || pageOverride !== null) return
    const box = tableBox.current
    if (!box) return
    const measure = () => {
      const row = box.querySelector('tbody tr')
      const rowHeight = row?.getBoundingClientRect().height ?? 0
      const headHeight = box.querySelector('thead')?.getBoundingClientRect().height ?? 0
      const toolsHeight = box.querySelector('[data-cascade-tools]')?.getBoundingClientRect().height ?? 0
      const pagerHeight = box.querySelector('footer')?.getBoundingClientRect().height ?? 0
      const rootHeight = pageRoot.current?.getBoundingClientRect().height ?? box.getBoundingClientRect().height
      const toolbarHeight = toolbar.current?.getBoundingClientRect().height ?? 0
      const available = rootHeight - toolbarHeight - headHeight - toolsHeight - pagerHeight - 32
      if (rowHeight <= 0 || available <= 0) return
      const next = Math.max(1, Math.floor(available / rowHeight))
      if (previousAutoPageSize.current !== next) {
        setPage(Math.floor((pageRef.current * previousAutoPageSize.current) / next))
        previousAutoPageSize.current = next
      }
      setAutoPageSize((current) => current === next ? current : next)
    }
    measure()
    window.addEventListener('resize', measure)
    return () => window.removeEventListener('resize', measure)
  }, [hasTable, pageOverride, shown.length, columns.length, density])
  useEffect(() => {
    if (view === 'list' && pageOverride === null && previousAutoPageSize.current !== autoPageSize) {
      setPage(Math.floor((pageRef.current * previousAutoPageSize.current) / autoPageSize))
      previousAutoPageSize.current = autoPageSize
    }
  }, [autoPageSize, pageOverride, view])
  const changeFilter = (next: Filters) => { setFilters(next); setPage(0) }
  const moveColumn = (source: CascadeColumnId, target: CascadeColumnId) => {
    if (source === target) return
    const order = columnView.order.filter((id) => id !== source)
    const index = order.indexOf(target)
    order.splice(index < 0 ? order.length : index, 0, source)
    saveColumnView({ ...columnView, order })
  }
  const renderCell = (r: CascadeRow, id: CascadeColumnId) => {
    switch (id) {
      case 'cascade':
        return <Link className={styles.tableName} title={r.cascade.enabled ? words.stateOn : words.stateOff} to={`/cascades/${r.cascade.id}`}>{r.cascade.name}</Link>
      case 'hops':
        return <span className={styles.tableMeter} aria-label={words.hopMeter(r.hops, MAX_POSITIONS)}><HopMeter count={r.hops} max={MAX_POSITIONS} label="" /></span>
      case 'path':
        return r.path
      case 'reach':
        return r.reach === null ? '?' : r.reach.squads.length === 0 ? words.reachNobody : r.reach.squads.map((s) => s.name).join(', ')
      case 'today':
        return r.today === null ? '-' : fmtBytes(r.today, locale)
      case 'push':
        return !r.cascade.enabled ? words.offPush : r.push.kind === 'broken' ? r.push.broken : r.push.kind === 'done' ? words.pushDone : r.push.kind === 'pending' ? words.pushPending(r.push.waiting.join(', ')) : '-'
    }
  }
  const pick = (name: string, value: string, options: readonly string[], onChange: (next: string) => void) => (
    <Field label={name}>{(a11y) => <Select {...a11y} look="filter" value={value} onChange={(e) => onChange(e.target.value)} options={[{ value: '', label: words.filterAny }, ...options.map((o) => ({ value: o, label: o }))]} />}</Field>
  )

  return (
    <div ref={pageRoot} className={`${styles.page} ${styles.registry}`}>
      <div ref={toolbar} className={styles.toolbar}>
        <div className={styles.chips}>
          <Segmented<'nodes' | 'cascades'> label={words.segmentLabel} value="cascades" onChange={(v) => v === 'nodes' && void navigate('/nodes')} options={[{ value: 'nodes', label: words.segmentNodes }, { value: 'cascades', label: words.segmentCascades }]} />
          <Chip label={words.chipAll} count={cascades.data ? count('all') : undefined} active={chip === 'all'} onClick={() => { setChip('all'); setPage(0) }} />
          <Chip label={words.chipOn} count={cascades.data ? count('on') : undefined} active={chip === 'on'} onClick={() => { setChip('on'); setPage(0) }} />
          <Chip label={words.chipBroken} count={cascades.data ? count('broken') : undefined} dot="danger" active={chip === 'broken'} onClick={() => { setChip('broken'); setPage(0) }} />
          <Chip label={words.chipOff} count={cascades.data ? count('off') : undefined} dot="unknown" active={chip === 'off'} onClick={() => { setChip('off'); setPage(0) }} />
        </div>
        <div className={styles.chips}>
          <label className={styles.registrySearch}><RegistryIcon name="search" /><input className={styles.search} aria-label={words.search} placeholder={words.search} value={search} onChange={(e) => { setSearch(e.target.value); setPage(0) }} /></label>
        <Popover
          align="end"
          trigger={(props) => (
            <Button {...props} size="sm" icon={<RegistryIcon name="filter" />}>
              {active > 0 ? `${words.filters}: ${active}` : words.filters}
            </Button>
          )}
        >
          <div className={styles.filters}>
            {pick(words.filterCountIn, filters.entry, unique(rows.flatMap((r) => r.shape.entryNodeIds.map(countryOf))), (entry) => changeFilter({ ...filters, entry }))}
            {pick(words.filterCountOut, filters.exit, unique(rows.flatMap((r) => r.shape.countries)), (exit) => changeFilter({ ...filters, exit }))}
            {pick(words.filterProtocol, filters.protocol, unique(rows.flatMap((r) => r.shape.entryProtocol ?? '')), (protocol) => changeFilter({ ...filters, protocol }))}
            {pick(words.filterSquad, filters.squad, unique((squads.data?.squads ?? []).map((s) => s.name)), (squad) => changeFilter({ ...filters, squad }))}
            <Button size="sm" onClick={() => changeFilter(NO_FILTERS)}>
              {words.filterReset}
            </Button>
          </div>
        </Popover>
          <div className={styles.viewButtons} role="radiogroup" aria-label={words.viewLabel}>
            <button type="button" title={words.viewCards} aria-label={words.viewCards} role="radio" aria-checked={view === 'cards'} onClick={() => setView('cards')}><RegistryIcon name="cards" /></button>
            <button type="button" title={words.viewList} aria-label={words.viewList} role="radio" aria-checked={view === 'list'} onClick={() => { setView('list'); setPage(0); setPageOverride(null) }}><Icon name="density" /></button>
          </div>
          {view === 'list' && <Popover align="end" look="sheet" fitViewport trigger={(props) => <Button {...props} size="sm" icon={<Icon name="columns" />}>{words.columns}</Button>}>
            <CascadeColumnsPanel view={columnView} labels={columnLabels} onChange={saveColumnView} />
          </Popover>}
          <Link className={styles.linkPrimary} to="/cascades/new"><Icon name="plus" size="md" />{words.create}</Link>
        </div>
      </div>
      {sideFailed && (
        <QueryFailedLine
          retryLabel={words.retry}
          onRetry={() => {
            void bindings.refetch()
            void squads.refetch()
            void policies.refetch()
          }}
        >
          {words.sideFailed}
        </QueryFailedLine>
      )}
      {(cascades.isPending || fleet.isPending) && <QueryLoading label={words.loading} />}
      {cascades.isError && <QueryFailed title={words.failedTitle} body={failureText(cascades.error, locale)} retryLabel={words.retry} onRetry={() => void cascades.refetch()} />}
      {fleet.isError && <QueryFailed title={words.nodesFailedTitle} body={failureText(fleet.error, locale)} retryLabel={words.retry} onRetry={() => void fleet.refetch()} />}
      {cascades.data && fleet.data && list.length === 0 && (
        <div className={`${styles.empty} ${styles.firstCascade}`}>
          <span className={styles.cascadeIcon}><Icon name="routes" size="lg" /></span>
          <h2 className={styles.emptyTitle}>{words.emptyTitle}</h2>
          <p>{words.emptyBody}</p>
          <Button size="md" variant="primary" icon={<Icon name="plus" />} onClick={() => void navigate('/cascades/new')}>
            {words.saveNew}
          </Button>
        </div>
      )}
      {cascades.data && fleet.data && list.length > 0 && shown.length === 0 && <div className={styles.empty}>{words.emptyFiltered}</div>}
      {fleet.data && shown.length > 0 && view === 'cards' && (
        <div className={styles.cards}>
          {shown.map((row) => (
            <CascadeCard key={row.cascade.id} row={row} />
          ))}
        </div>
      )}
      {fleet.data && shown.length > 0 && view === 'list' && (
        <section ref={tableBox} className={styles.tableBox}>
          <div data-cascade-tools className={styles.tableTools}>
            <span>{words.range(start + 1, start + visible.length, shown.length)} · {words.columns}: {columns.length}/{CASCADE_COLUMNS.length}</span>
            <button type="button" className={styles.toolButton} aria-label={words.density} onClick={() => setDensity(density === 'normal' ? 'compact' : density === 'compact' ? 'relaxed' : 'normal')}>
              <Icon name="density" />
            </button>
            <span className={styles.densityLabel}>{density === 'compact' ? words.densityCompact : density === 'relaxed' ? words.densityRelaxed : words.densityNormal}</span>
          </div>
          <div className={styles.tableScroll}>
          <table className={`${styles.table} ${styles[density]}`}>
            <thead>
              <tr>
                {columns.map((id) => (
                  <th
                    key={id}
                    scope="col"
                    data-col={id}
                    draggable
                    onDragStart={() => setDraggedColumn(id)}
                    onDragEnd={() => setDraggedColumn(null)}
                    onDragOver={(event) => { if (draggedColumn) event.preventDefault() }}
                    onDrop={(event) => { event.preventDefault(); if (draggedColumn) moveColumn(draggedColumn, id); setDraggedColumn(null) }}
                  >
                    <button type="button" className={styles.columnHeader} aria-label={words.moveColumn(columnLabels[id])}>{columnLabels[id]}</button>
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {visible.map((r) => (
                <tr key={r.cascade.id} data-enabled={r.cascade.enabled}>
                  {columns.map((id) => <td key={id} className={id === 'push' && r.push.kind === 'broken' ? styles.danger : id === 'path' ? styles.pathShort : undefined}>{renderCell(r, id)}</td>)}
                </tr>
              ))}
            </tbody>
          </table>
          </div>
          <footer className={styles.registryPager}>
            <span>{words.range(start + 1, start + visible.length, shown.length)}</span>
            <select aria-label={words.perPageAuto} value={pageOverride === null ? 'auto' : String(pageOverride)} onChange={(event) => { setPageOverride(event.target.value === 'auto' ? null : Number(event.target.value)); setPage(0) }}>
              <option value="auto">{words.perPageAuto}</option>
              {[10, 20, 50].map((size) => <option key={size} value={size}>{words.perPage(size)}</option>)}
            </select>
            <button type="button" aria-label={words.previousPage} disabled={currentPage === 0} onClick={() => setPage(currentPage - 1)}><Icon name="chevronLeft" /></button>
            <button type="button" aria-label={words.nextPage} disabled={currentPage === lastPage} onClick={() => setPage(currentPage + 1)}><Icon name="chevronRight" /></button>
          </footer>
        </section>
      )}
    </div>
  )
}
