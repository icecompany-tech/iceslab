import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import { HostToolbarIcon } from '@/contours/hosts/components/HostToolbarIcon'
import { HostColumnsPanel } from '@/contours/hosts/components/HostColumnsPanel'
import { FreshnessCell } from '@/contours/hosts/components/FreshnessCell'
import styles from '@/contours/hosts/components/hosts.module.css'
import { DICT } from '@/contours/hosts/dict'
import { useBindingsList, useFleet, useHostsList, useOldSquads, useProfilesList, useReorderHosts } from '@/contours/hosts/hooks/useHosts'
import { hiddenByOperator } from '@/contours/hosts/lib/hostVisibility'
import { HOST_COLUMN_KEY, loadHostColumnView, type HostColumnId, type HostColumnView, type HostDensity } from '@/contours/hosts/lib/columns'
import { autoHostPageSize } from '@/contours/hosts/lib/hostsView'
import { nodeHealth } from '@/lib/domain/overview'
import { fmtNumber } from '@/lib/format'
import { useNow } from '@/lib/clock'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { writeStored } from '@/lib/storage'
import type { Host } from '@/lib/old/hosts'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Flag } from '@/ui/Flag/Flag'
import { Icon } from '@/ui/Icon/Icon'
import { EmptyRegistry, QueryFailed, QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { Popover } from '@/ui/Popover/Popover'
import { hostEndpoint, hostProtocol, statusAge } from '@/contours/hosts/lib/hostDisplay'
import { profileTransport } from '@/lib/old/profileTransport'
import { Select } from '@/ui/Select/Select'
import { Switch } from '@/ui/Switch/Switch'

// PUT /api/hosts/reorder takes at most this many ids (hosts.routes.ts:162).
const REORDER_LIMIT = 64

type Chips = 'all' | 'alive' | 'down' | 'hidden' | 'off'
type View = 'cards' | 'list'

export default function HostsPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const now = useNow()
  const navigate = useNavigate()
  const hosts = useHostsList()
  const bindings = useBindingsList()
  const nodes = useFleet()
  const profiles = useProfilesList()
  const squads = useOldSquads()
  const reorder = useReorderHosts()
  const [chip, setChip] = useState<Chips>('all')
  const [view, setView] = useState<View>('list')
  const [search, setSearch] = useState('')
  const [country, setCountry] = useState('')
  const [showStale, setShowStale] = useState(false)
  const [dragged, setDragged] = useState<string | null>(null)
  const [draggedColumn, setDraggedColumn] = useState<HostColumnId | null>(null)
  const [columnView, setColumnView] = useState<HostColumnView>(loadHostColumnView)

  const [pageIndex, setPageIndex] = useState(0)
  const [columns, setColumns] = useState(3)
  const grid = useRef<HTMLDivElement>(null)
  const tableBox = useRef<HTMLDivElement>(null)
  const previousAutoPageSize = useRef(10)
  const [pageOverride, setPageOverride] = useState<number | null>(null)
  const [autoPageSize, setAutoPageSize] = useState(10)
  const columnOrder = columnView.order
  const visibleColumnOrder = columnOrder.filter((id) => !columnView.hidden.includes(id))
  const pageSize = pageOverride ?? (view === 'cards' ? columns * 3 : autoPageSize)

  const bindingById = useMemo(() => new Map((bindings.data?.bindings ?? []).map((b) => [b.id, b])), [bindings.data])
  const nodeById = useMemo(() => new Map((nodes.data?.nodes ?? []).map((n) => [n.id, n])), [nodes.data])
  const profileById = useMemo(() => new Map((profiles.data?.profiles ?? []).map((p) => [p.id, p])), [profiles.data])
  const all = hosts.data?.hosts ?? []
  const nodeOf = (h: Host) => {
    const b = bindingById.get(h.bindingId)
    return b ? nodeById.get(b.nodeId) : undefined
  }
  const statusKnown = Boolean(nodes.data && bindings.data && !nodes.isError && !bindings.isError)
  const stateOf = (h: Host): Exclude<Chips, 'all'> | 'unknown' => {
    if (!h.enabled) return 'off'
    if (h.hiddenByCascade || hiddenByOperator(h)) return 'hidden'
    const node = statusKnown && nodeOf(h)
    const health = node && nodeHealth(node.status)
    return health === 'ok' ? 'alive' : health === 'problem' ? 'down' : 'unknown'
  }
  const stateWord = (h: Host) => (h.hiddenByCascade ? words.stateHidden : hiddenByOperator(h) ? words.stateOperatorHidden : { alive: words.stateAlive, down: words.stateDown, hidden: words.stateHidden, off: words.stateOff, unknown: words.unknown }[stateOf(h)])
  const squadsOf = (h: Host) => h.reach?.squads
  const count = (state: Exclude<Chips, 'all'>) => all.filter((h) => stateOf(h) === state).length
  const countries = [...new Set((nodes.data?.nodes ?? []).flatMap((n) => (n.countryCode ? [n.countryCode.toUpperCase()] : [])))].sort()
  const needle = search.trim().toLowerCase()
  const shown = all.filter((h) => {
    const binding = bindingById.get(h.bindingId)
    const node = nodeOf(h)
    const profile = binding && profileById.get(binding.profileId)
    const searchable = [h.remark, hostEndpoint(h, node, binding, profile), binding?.port, node?.name, profile?.name].join(' ').toLowerCase()
    return (chip === 'all' || stateOf(h) === chip) && (!country || node?.countryCode?.toUpperCase() === country) && searchable.includes(needle)
  })
  const hasCards = view === 'cards' && shown.length > 0
  useLayoutEffect(() => {
    const el = grid.current
    if (!hasCards || !el) return
    const update = () => setColumns(getComputedStyle(el).gridTemplateColumns.split(' ').length)
    update()
    const observer = new ResizeObserver(update)
    observer.observe(el)
    return () => observer.disconnect()
  }, [hasCards])
  useLayoutEffect(() => {
    if (view !== 'list' || pageOverride !== null) return
    const box = tableBox.current
    const parent = box?.parentElement
    if (!box || !parent) return
    const update = () => {
      const header = box.querySelector<HTMLElement>('thead')?.getBoundingClientRect().height || 32
      const row = box.querySelector<HTMLElement>('tbody tr')?.getBoundingClientRect().height || 46
      const caption = box.querySelector<HTMLElement>('[data-host-table-caption]')?.getBoundingClientRect().height || 0
      const footer = box.querySelector<HTMLElement>('footer')?.getBoundingClientRect().height || 0
      const parentRect = parent.getBoundingClientRect()
      const boxRect = box.getBoundingClientRect()
      const available = parentRect.bottom - boxRect.top - caption - footer
      setAutoPageSize(autoHostPageSize(Math.max(0, available), header, row))
    }
    update()
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', update)
      return () => window.removeEventListener('resize', update)
    }
    const observer = new ResizeObserver(update)
    observer.observe(parent)
    return () => observer.disconnect()
  }, [view, pageOverride, shown.length, showStale, columnView.density, columnView.hidden.length])
  useEffect(() => {
    if (view === 'list' && pageOverride === null && previousAutoPageSize.current !== autoPageSize) {
      const previous = previousAutoPageSize.current
      setPageIndex((current) => Math.floor((current * previous) / autoPageSize))
    }
    previousAutoPageSize.current = autoPageSize
  }, [autoPageSize, pageOverride, view])
  const lastPage = Math.max(0, Math.ceil(shown.length / pageSize) - 1)
  const page = Math.min(pageIndex, lastPage)
  const start = page * pageSize
  const visible = shown.slice(start, start + pageSize)
  const canReorder = all.length <= REORDER_LIMIT && chip === 'all' && needle === '' && country === ''
  const saveColumnView = (next: HostColumnView) => {
    const hidden = next.hidden.filter((id) => id !== 'host')
    const view = { ...next, hidden: [...new Set(hidden)] }
    setColumnView(view)
    writeStored(HOST_COLUMN_KEY, view)
  }
  const moveColumn = (source: HostColumnId, target: HostColumnId) => {
    if (source === target) return
    const next = columnOrder.filter((id) => id !== source)
    const index = next.indexOf(target)
    next.splice(index < 0 ? next.length : index, 0, source)
    saveColumnView({ ...columnView, order: next })
  }

  const cycleDensity = () => {
    const order: readonly HostDensity[] = ['normal', 'compact', 'relaxed']
    const next = order[(order.indexOf(columnView.density) + 1) % order.length] ?? 'normal'
    saveColumnView({ ...columnView, density: next })
  }

  const move = (id: string, to: 'top' | 'bottom' | string) => {
    const others = all.map((h) => h.id).filter((x) => x !== id)
    if (to === 'top') others.unshift(id)
    else if (to === 'bottom') others.push(id)
    else others.splice(others.indexOf(to), 0, id)
    reorder.mutate(others)
  }
  const dragProps = (host: Host) =>
    canReorder
      ? {
          draggable: true,
          onDragStart: () => setDragged(host.id),
          onDragEnd: () => setDragged(null),
          onDragOver: (e: { preventDefault: () => void }) => e.preventDefault(),
          onDrop: () => {
            if (dragged && dragged !== host.id) move(dragged, host.id)
            setDragged(null)
          },
        }
      : {}

  function dropAt(to: 'top' | 'bottom') {
    if (dragged) move(dragged, to)
    setDragged(null)
  }
  const pager = <footer className={styles.pager}>
    <span>{words.range(start + 1, start + visible.length, shown.length)}</span>
    {dragged && <span className={styles.dropTargets}>
      {(['top', 'bottom'] as const).map((to) => <button key={to} type="button" onDragOver={e => e.preventDefault()} onDrop={() => dropAt(to)} onClick={() => dropAt(to)}>{to === 'top' ? words.moveTop : words.moveBottom}</button>)}
    </span>}
    <select aria-label={words.pageSize} value={pageOverride === null ? 'auto' : String(pageOverride)} onChange={e => {setPageOverride(e.target.value === 'auto' ? null : Number(e.target.value)); setPageIndex(0)}}>
      <option value="auto">{words.perPageAuto}</option>
      {[10, 20, 50].map(n => <option key={n} value={n}>{words.perPage(n)}</option>)}
    </select>
    <button type="button" aria-label={words.previous} disabled={page === 0} onClick={() => setPageIndex(page - 1)}><Icon name="chevronLeft" /></button>
    <button type="button" aria-label={words.next} disabled={page >= lastPage} onClick={() => setPageIndex(page + 1)}><Icon name="chevronRight" /></button>
  </footer>
  if (hosts.data && all.length === 0) return <EmptyRegistry icon="hosts" title={words.emptyTitle} body={words.emptyBody} action={words.create} onCreate={() => void navigate('/hosts/new')} />
  return (
    <div className={`${styles.page} ${styles.registry}`}>
      <div className={styles.toolbar}>
        <div className={styles.chips}>
          <Chip label={words.chips.all} count={hosts.data ? all.length : undefined} active={chip === 'all'} onClick={() => { setChip('all'); setPageIndex(0) }} />
          <Chip label={words.chips.alive} count={statusKnown ? count('alive') : undefined} active={chip === 'alive'} onClick={() => { setChip('alive'); setPageIndex(0) }} />
          <Chip label={words.chips.down} count={statusKnown ? count('down') : undefined} dot="danger" active={chip === 'down'} onClick={() => { setChip('down'); setPageIndex(0) }} />
          <Chip label={words.chips.hidden} count={hosts.data ? count('hidden') : undefined} dot="amber" active={chip === 'hidden'} onClick={() => { setChip('hidden'); setPageIndex(0) }} />
          <Chip label={words.chips.off} count={hosts.data ? count('off') : undefined} active={chip === 'off'} onClick={() => { setChip('off'); setPageIndex(0) }} />
        </div>
        <div className={styles.chips}>
          <label className={styles.searchBox}><HostToolbarIcon name="search" /><input className={styles.search} aria-label={words.search} placeholder={words.placeholder} value={search} onChange={e => { setSearch(e.target.value); setPageIndex(0) }} /></label>
          <Popover align="end" trigger={props => <Button {...props} icon={<HostToolbarIcon name="filter" />}>{words.filters}</Button>}>
            <div className={styles.filterMenu}>
              <Select look="filter" aria-label={words.country} value={country} onChange={e => {setCountry(e.target.value); setPageIndex(0)}} options={[{value: '', label: words.anyCountry}, ...countries.map(c => ({value: c, label: c}))]} />
              <Switch label={words.showStale} checked={showStale} onChange={setShowStale} />
            </div>
          </Popover>
          <Popover align="end" look="sheet" fitViewport trigger={props => <Button {...props} icon={<Icon name="columns" />}>{words.columns}</Button>}>
            <HostColumnsPanel view={columnView} onChange={(next) => saveColumnView({ ...columnView, ...next })} />
          </Popover>
          <button type="button" className={styles.densityButton} aria-label={words.density} title={words.density} onClick={cycleDensity}>
            <Icon name="density" size="lg" />
          </button>
          <div role="radiogroup" aria-label={words.viewLabel} className={styles.views}>
            {(['cards', 'list'] as const).map(v => <button key={v} type="button" role="radio" aria-label={words.views[v]} title={words.views[v]} aria-checked={view === v} onClick={() => {setView(v); setPageOverride(null); setPageIndex(0)}}>
              {v === 'cards' ? <HostToolbarIcon name="cards" /> : <Icon name="density" />}
            </button>)}
          </div>
          <Link className={styles.linkPrimary} to="/hosts/new">
            <Icon name="plus" />
            {words.createShort}
          </Link>
        </div>
      </div>
      {all.length > REORDER_LIMIT && <p className={styles.note}>{words.reorderLimit(REORDER_LIMIT)}</p>}
      {reorder.isError && <Banner tone="danger" title={words.reorderFailed}>{failureText(reorder.error, locale)}</Banner>}
      {(nodes.isError || bindings.isError) && (
        <QueryFailedLine retryLabel={words.retry} onRetry={() => { void nodes.refetch(); void bindings.refetch() }}>
          {words.statesFailed}
        </QueryFailedLine>
      )}
      {hosts.isPending && <QueryLoading label={words.loading} />}
      {hosts.isError && <QueryFailed title={words.failedTitle} body={failureText(hosts.error, locale)} retryLabel={words.retry} onRetry={() => void hosts.refetch()} />}
      {hosts.data && all.length > 0 && shown.length === 0 && (statusKnown || chip !== 'alive' && chip !== 'down') && <div className={styles.empty}>{words.emptyFiltered}</div>}
      {shown.length > 0 && view === 'cards' && (
        <div className={styles.cards} ref={grid}>
          {visible.map((host) => {
            const binding = bindingById.get(host.bindingId)
            const node = nodeOf(host)
            const profile = binding && profileById.get(binding.profileId)
            const state = stateOf(host)
            const count = host.reach?.users
            return (
              <button data-state={state} data-dragging={dragged === host.id || undefined} key={host.id} type="button" className={`${styles.card} ${state === 'down' ? styles.cardDown : ''}`} onClick={() => void navigate(`/hosts/${host.id}`)} {...dragProps(host)}>
                <span className={styles.cardHead}>
                  <Flag code={node?.countryCode ?? null} />
                  <b>{host.remark}</b>
                  {(state === 'off' || state === 'unknown' || hiddenByOperator(host)) && <small>{stateWord(host)}</small>}
                  <span className={styles.protocol}>{hostProtocol(profile, true)}</span>
                </span>
                <span className={styles.endpoint}>{hostEndpoint(host, node, binding, profile) || words.unknown}</span>
                <span className={styles.reach}>
                  <span><b>{count === undefined ? '?' : fmtNumber(count, locale)}</b> {words.usersNoun(count ?? 0)}</span>
                  <span>{state === 'down' ? stateWord(host) + statusAge(node, locale, now()) : host.hiddenByCascade ? stateWord(host) + ' ' + host.hiddenByCascade.cascadeName : words.squadTotal(squadsOf(host))}</span>
                </span>
                <span className={styles.metadata}>
                  <span><small>{words.col.profile}</small>{profile?.name ?? '-'}</span>
                  <span><small>{words.col.node}</small>{node?.name ?? '-'}</span>
                  <span><small>{words.port}</small>{binding ? binding.port + '/' + (binding.transport ?? profileTransport(profile)) : '-'}</span>
                </span>
              </button>
            )
          })}
        </div>
      )}
      {shown.length > 0 && view === 'list' && (
        <div className={styles.tableBox} ref={tableBox}>
          <div className={styles.tableCaption} data-host-table-caption>{words.tableHint(visibleColumnOrder.length + (showStale ? 1 : 0))}</div>
          <div className={styles.tableScroll}><table className={`${styles.table} ${styles[columnView.density]}`} data-stale={showStale || undefined} data-hidden={columnView.hidden.join(' ') || undefined}>
            <thead>
              <tr>
                {visibleColumnOrder.map((id) => <th key={id} scope="col" data-column={id} draggable
                  className={styles.columnHeader}
                  onDragStart={(event) => {
                    event.dataTransfer.effectAllowed = 'move'
                    event.dataTransfer.setData('text/plain', id)
                    setDraggedColumn(id)
                  }}
                  onDragOver={(event) => { if (draggedColumn) event.preventDefault() }}
                  onDrop={(event) => {
                    event.preventDefault()
                    if (draggedColumn) moveColumn(draggedColumn, id)
                    setDraggedColumn(null)
                  }}
                  onDragEnd={() => setDraggedColumn(null)}
                >{words.col[id]}</th>)}
                {showStale && <th scope="col" data-column="stale">{words.col.stale}</th>}
                <th scope="col" aria-label={words.moveTop} />
              </tr>
            </thead>
            <tbody>
              {visible.map((host) => {
                const binding = bindingById.get(host.bindingId)
                const profile = binding ? profileById.get(binding.profileId) : undefined
                const node = nodeOf(host)
                const cells: Record<HostColumnId, ReactNode> = {
                  host: <span className={styles.cardHead}><Flag code={node?.countryCode ?? null} /><Link to={`/hosts/${host.id}`} className={styles.rowName} onClick={e => e.stopPropagation()}>{host.remark}</Link></span>,
                  address: <span className={styles.muted}>{hostEndpoint(host, node, binding, profile) || '-'}</span>,
                  profile: <>{profile?.name ?? '-'}</>,
                  protocol: <span className={styles.muted}>{hostProtocol(profile)}</span>,
                  node: <>{node?.name ?? '-'}</>,
                  squads: <>{squads.data ? (squadsOf(host) ?? '?') : '?'}</>,
                  users: <>{host.reach ? fmtNumber(host.reach.users, locale) : '?'}</>,
                  state: <span className={stateOf(host) === 'down' ? styles.danger : styles.muted}>{stateWord(host)}{stateOf(host) === 'down' ? statusAge(node, locale, now()) : ''}</span>,
                }
                return (
                  <tr key={host.id} className={styles.row} onClick={() => void navigate(`/hosts/${host.id}`)} {...dragProps(host)}>
                    {visibleColumnOrder.map((id) => <td key={id} data-column={id}>{cells[id]}</td>)}
                    {showStale && <td data-column="stale"><FreshnessCell id={host.id} name={host.remark} /></td>}
                    <td onClick={(e) => e.stopPropagation()}>
                      {canReorder && (
                        <span className={styles.chips}>
                          <button type="button" className={styles.iconButton} aria-label={words.moveTop} onClick={() => move(host.id, 'top')}>
                            <Icon name="arrowUp" size="sm" />
                          </button>
                          <button type="button" className={styles.iconButton} aria-label={words.moveBottom} onClick={() => move(host.id, 'bottom')}>
                            <Icon name="arrowDown" size="sm" />
                          </button>
                        </span>
                      )}
                    </td>
                  </tr>
                )
              })}
            </tbody>
          </table></div>
          {pager}
        </div>
      )}
      {hasCards && pager}
    </div>
  )
}
