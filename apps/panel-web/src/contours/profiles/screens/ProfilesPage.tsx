import { useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { Link, useNavigate } from 'react-router-dom'
import styles from '@/contours/profiles/components/profiles.module.css'
import { profileFacts } from '@/contours/profiles/lib/profileFacts'
import { profileBindings } from '@/contours/profiles/lib/profileList'
import { isPlainSubprotocol } from '@/contours/profiles/lib/plainSubprotocol'
import { PROTOCOL_TILE_LABEL } from '@/contours/profiles/lib/protocolTiles'
import { DEFAULT_PROFILE_COLUMN_VIEW, PROFILE_COLUMNS, loadProfileColumnView, saveProfileColumnView, type ProfileColumn, type ProfileColumnView, type ProfileDensity } from '@/contours/profiles/lib/columns'
import { RegistryIcon } from '@/ui/Icon/RegistryIcon'
import { DICT } from '@/contours/profiles/dict'
import { useAllBindings, useAllHosts, useProfilesList } from '@/contours/profiles/hooks/useProfiles'
import { engineLabel } from '@/lib/domain/engines'
import { fmtNumber } from '@/lib/format'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Icon } from '@/ui/Icon/Icon'
import { EmptyRegistry, QueryFailed, QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { Popover } from '@/ui/Popover/Popover'
import { Segmented } from '@/ui/Segmented/Segmented'
import { Select } from '@/ui/Select/Select'

type View = 'cards' | 'list'
const allColumns = PROFILE_COLUMNS
type Column = ProfileColumn

export default function ProfilesPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const navigate = useNavigate()
  const profiles = useProfilesList()
  const bindings = useAllBindings()
  const hosts = useAllHosts()
  const [view, setView] = useState<View>('cards')
  const [search, setSearch] = useState('')
  const [protocol, setProtocol] = useState('')
  const [noHostsOnly, setNoHostsOnly] = useState(false)
  const [layout, setLayout] = useState<ProfileColumnView>(loadProfileColumnView)
  const columns = layout.order.filter((column) => !layout.hidden.includes(column))
  const [sort, setSort] = useState<{ key: Column; desc: boolean }>({ key: 'name', desc: false })
  const [page, setPage] = useState(0)
  const [limit, setLimit] = useState(0)
  const [autoLimit, setAutoLimit] = useState(10)
  const [tracks, setTracks] = useState(3)
  const density = layout.density
  const [full, setFull] = useState(false)
  const [fullscreenFailed, setFullscreenFailed] = useState(false)
  const registry = useRef<HTMLDivElement>(null)
  const table = useRef<HTMLElement>(null)
  const tableTools = useRef<HTMLDivElement>(null)
  const pagerRef = useRef<HTMLElement>(null)
  const previousAutoLimit = useRef(10)
  const pageRef = useRef(page)
  useLayoutEffect(() => {
    pageRef.current = page
  }, [page])
  useEffect(() => {
    const update = () => setFull(document.fullscreenElement === table.current && table.current !== null)
    document.addEventListener('fullscreenchange',update)
    return () => document.removeEventListener('fullscreenchange',update)
  },[])
  const grid = useRef<HTMLDivElement>(null)

  useEffect(() => saveProfileColumnView(layout), [layout])
  const setColumns = (next: readonly Column[]) => setLayout((current) => {
    return { ...current, hidden: allColumns.filter((column) => !next.includes(column)) }
  })
  const setDensity = (next: ProfileDensity) => setLayout((current) => ({ ...current, density: next }))
  const cycleDensity = () => setDensity(density === 'normal' ? 'compact' : density === 'compact' ? 'relaxed' : 'normal')
  const moveColumn = (source: Column, target: Column) => setLayout((current) => {
    if (source === target) return current
    const order = current.order.filter((column) => column !== source)
    const targetIndex = order.indexOf(target)
    order.splice(targetIndex < 0 ? order.length : targetIndex, 0, source)
    return { ...current, order }
  })
  const resetColumns = () => setLayout(DEFAULT_PROFILE_COLUMN_VIEW)


  // Hosts of a profile through its bindings. Unknown until both lists came: not "no hosts".
  const hostCount = useMemo(() => {
    if (bindings.isError || hosts.isError || !bindings.data || !hosts.data) return null
    const profileOf = new Map(bindings.data.bindings.map((b) => [b.id, b.profileId]))
    const counts = new Map<string, number>()
    for (const host of hosts.data.hosts) {
      const id = profileOf.get(host.bindingId)
      if (id) counts.set(id, (counts.get(id) ?? 0) + 1)
    }
    return counts
  }, [bindings.data, bindings.isError, hosts.data, hosts.isError])

  const all = profiles.data?.profiles ?? []
  const countOf = (id: string) => (hostCount ? (hostCount.get(id) ?? 0) : null)
  const without = hostCount ? all.filter((p) => countOf(p.id) === 0).length : undefined
  const needle = search.trim().toLowerCase()
  const shown = all.filter((p) => (protocol === '' || p.protocol === protocol) && (!noHostsOnly || countOf(p.id) === 0) && (needle === '' || `${p.name} ${p.description ?? ''}`.toLowerCase().includes(needle)))
  const checkingHostFilter = noHostsOnly && hostCount === null
  const failedHostFilter = checkingHostFilter && (bindings.isError || hosts.isError)
  const retryHostFilter = () => {
    if (bindings.isError) void bindings.refetch()
    if (hosts.isError) void hosts.refetch()
  }
  const protocols = [...new Set(all.map((p) => p.protocol))]
  const nodesByProfile = useMemo(() => {
    const grouped = new Map<string,Set<string>>()
    for (const binding of bindings.data?.bindings ?? []) {
      const nodes = grouped.get(binding.profileId) ?? new Set<string>()
      nodes.add(binding.nodeId)
      grouped.set(binding.profileId,nodes)
    }
    return new Map([...grouped].map(([id,nodes])=>[id,nodes.size]))
  },[bindings.data])
  const profileValues = (p: typeof all[number]) => {
    const raw = p.config && 'subprotocol' in p.config ? p.config.subprotocol : undefined
    const plain = p.protocol === 'xray' && isPlainSubprotocol(raw)
    const protocolName = p.protocol === 'xray'
      ? ({ socks: 'SOCKS5', http: 'HTTP', vmess: 'VMess', trojan: 'Trojan' } as Record<string, string>)[String(raw)] ?? 'VLESS'
      : PROTOCOL_TILE_LABEL[p.protocol] ?? p.protocol
    return { name: p.name, protocol: protocolName, engine: engineLabel(p.effectiveEngine ?? p.engine ?? p.protocol), hosts: countOf(p.id),
      nodes: profileBindings(p,nodesByProfile,!!bindings.data && !bindings.isError), users: p.userCount ?? 0, enabled: p.enabled ? words.enabled : words.disabled,
      id: p.id, created: p.createdAt, updated: p.updatedAt, plain }
  }
  const rows = shown.map(profile => ({profile, values: profileValues(profile)}))
  if (view === 'list') rows.sort((a,b) => {
    const first = a.values[sort.key], second = b.values[sort.key]
    if (first == null || second == null) return Number(first == null) - Number(second == null)
    const delta = typeof first === 'number' && typeof second === 'number'
      ? first - second : String(first).localeCompare(String(second),locale)
    return sort.desc ? -delta : delta
  })
  const hasGrid = view === 'cards' && rows.length > 0
  useLayoutEffect(() => {
    const root = grid.current
    if (!root) return
    const resize = () => setTracks(getComputedStyle(root).gridTemplateColumns.split(' ').length)
    resize()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(resize)
    observer.observe(root)
    return () => observer.disconnect()
  },[hasGrid])
  const normalLimit = view === 'cards' ? tracks * 3 : autoLimit
  const perPage = limit || normalLimit
  const lastPage = Math.max(0, Math.ceil(rows.length / perPage) - 1)
  const currentPage = Math.min(page,lastPage)
  const start = currentPage * perPage
  const visible = rows.slice(start,start + perPage)
  useLayoutEffect(() => {
    if (view !== 'list' || limit !== 0) return
    const box = table.current
    const parent = registry.current
    if (!box || !parent) return
    const measure = () => {
      const row = box.querySelector('tbody tr')
      const rowHeight = row?.getBoundingClientRect().height ?? 0
      const headHeight = box.querySelector('thead')?.getBoundingClientRect().height ?? 0
      const toolsHeight = tableTools.current?.getBoundingClientRect().height ?? 0
      const pagerHeight = pagerRef.current?.getBoundingClientRect().height ?? 0
      const parentHeight = parent.getBoundingClientRect().height
      const boxRect = box.getBoundingClientRect()
      // Use the registry's available height, not the table's content height: changing
      // the row count must never resize the thing that is being measured.
      const availableHeight = parentHeight > boxRect.height ? parentHeight : boxRect.height
      const available = availableHeight - toolsHeight - pagerHeight - headHeight
      if (rowHeight <= 0 || available <= 0) return
      const next = Math.max(1, Math.floor(available / rowHeight))
      if (previousAutoLimit.current !== next) {
        const anchor = pageRef.current * previousAutoLimit.current
        setPage(Math.floor(anchor / next))
        previousAutoLimit.current = next
      }
      setAutoLimit(previous => previous === next ? previous : next)
    }
    measure()
    window.addEventListener('resize', measure)
    if (typeof ResizeObserver === 'undefined') return () => window.removeEventListener('resize', measure)
    const observer = new ResizeObserver(measure)
    observer.observe(parent)
    return () => {
      observer.disconnect()
      window.removeEventListener('resize', measure)
    }
  }, [view, limit, density, full, rows.length, columns.length])
  const names = {...words.columns, id:'ID', created:words.createdColumn, updated:words.updatedColumn, enabled:words.statusColumn}
  const toggleFullscreen = () => {
    setFullscreenFailed(false)
    const action = full ? document.exitFullscreen() : table.current?.requestFullscreen()
    void action?.catch(() => setFullscreenFailed(true))
  }
  const pager = <footer ref={pagerRef} className={styles.registryPager}>
    <span>{start+1}-{start+visible.length} {words.of} {rows.length}</span>
    <select aria-label={words.perPage} value={view === 'list' && limit === 0 ? 'auto' : String(perPage)} onChange={e=>{setLimit(e.target.value === 'auto' ? 0 : Number(e.target.value));setPage(0)}}>
      {view === 'list' ? <>
        <option value="auto">{words.auto}</option>
        {[10,20,50].map(n=><option key={n} value={n}>{n} {words.perPage}</option>)}
      </> : [...new Set([normalLimit,20,50,perPage])].map(n=><option key={n} value={n}>{n} {words.perPage}</option>)}
    </select>
    <Button aria-label={words.prevPage} disabled={currentPage===0} onClick={()=>setPage(currentPage-1)}><Icon name="chevronLeft" /></Button>
    <Button aria-label={words.nextPage} disabled={currentPage===lastPage} onClick={()=>setPage(currentPage+1)}><Icon name="chevronRight" /></Button>
  </footer>

  if (profiles.data && all.length === 0) return <EmptyRegistry icon="profiles" title={words.emptyTitle} body={words.emptyBody} action={words.emptyCreate} onCreate={() => void navigate('/profiles/new')} />
  return (
    <div ref={registry} className={styles.page + ' ' + styles.registry}>
      <div className={styles.toolbar}>
        <div className={styles.chips}>
          <Chip label={words.all} count={profiles.data ? all.length : undefined} active={!noHostsOnly} onClick={() => {setPage(0);setNoHostsOnly(false)}} />
          <Chip label={words.noHosts} count={without} dot="amber" active={noHostsOnly} onClick={() => {setPage(0);setNoHostsOnly(true)}} />
        </div>
        <div className={styles.chips}>
          <label className={styles.searchBox}><RegistryIcon name="search"/><input className={styles.search} aria-label={words.search} placeholder={words.search} value={search} onChange={e=>{setPage(0);setSearch(e.target.value)}} /></label>
          <Popover align="end" trigger={(props) => <Button {...props}><RegistryIcon name="filter"/>{words.filters}{protocol && ` · ${protocol}`}</Button>}>
            <label className={styles.protocolFilter}>{words.protocolFilter}
              <Select look="filter" aria-label={words.protocolFilter} value={protocol} onChange={e=>{setPage(0);setProtocol(e.target.value)}} options={[{ value: '', label: words.anyProtocol }, ...protocols.map(p=>({value:p,label:PROTOCOL_TILE_LABEL[p]??p}))]} />
            </label>
          </Popover>
          <div className={styles.viewIcons}><Segmented<View> label={words.viewLabel} value={view} onChange={next=>{setView(next);setPage(0);setLimit(0)}} options={[{ value: 'cards', label: words.views.cards, icon:<RegistryIcon name="cards"/> }, { value: 'list', label: words.views.list, icon:<Icon name="density"/> }]} /></div>
          <Link className={styles.linkPrimary} to="/profiles/new">
            <Icon name="plus" size="md" />
            {words.create}
          </Link>
        </div>
      </div>
      {profiles.isPending && <QueryLoading label={words.loading} />}
      {profiles.isError && <QueryFailed title={words.failedTitle} body={failureText(profiles.error, locale)} retryLabel={words.retry} onRetry={() => void profiles.refetch()} />}
      {failedHostFilter && <QueryFailedLine retryLabel={words.retry} onRetry={retryHostFilter}>{words.noHostsFailed}</QueryFailedLine>}
      {checkingHostFilter && !failedHostFilter && <QueryLoading label={words.loading} />}
      {profiles.data && !checkingHostFilter && all.length > 0 && shown.length === 0 && <div className={styles.empty}>{words.emptyFiltered}</div>}
      {visible.length > 0 && (view === 'cards' ? <>
        <div ref={grid} className={styles.cards}>
          {visible.map(({profile:p,values:v}) => <button key={p.id} type="button" className={v.hosts===0 ? styles.card+' '+styles.noHostCard : styles.card} onClick={()=>void navigate('/profiles/'+p.id)}>
            <span className={styles.cardHeading}><b className={styles.cardName}>{p.name}</b><small className={styles.protocolBadge}>{v.protocol}{p.protocol==='xray' || v.engine==='sing-box' ? ' · '+v.engine : ''}</small></span>
            <small className={styles.cardDescription}>{p.description}{!p.enabled && (p.description?' · ':'')+words.disabled}</small>
            <span className={styles.cardTotals}><b>{fmtNumber(v.users,locale)}</b> <small>{words.userUnit(v.users)}</small>
              <small>{v.hosts===0 ? words.noHostsBadge : <>{words.hostsCount(v.hosts)} · {words.nodesCount(v.nodes)}</>}</small>
            </span>
            <span className={styles.cardFacts}>{profileFacts(p.protocol,p.config,v.plain).map(({label,value})=><span key={label}>
              <small>{words.factLabels[label] ?? label}</small><span>{label==='security' && value==='reality'?'REALITY':value}</span>
            </span>)}</span>
          </button>)}
        </div>{pager}
      </> : <section ref={table} className={styles.tableBox}>
        <div ref={tableTools} className={styles.tableTools}><span>{words.columnCount(columns.length,allColumns.length)} · {words.sortedBy} {names[sort.key]}</span>
          <Button aria-label={words.density} aria-pressed={density !== 'normal'} onClick={cycleDensity}><Icon name="density"/></Button>
          <Button aria-label={full ? words.exitFull : words.full} aria-pressed={full} disabled={typeof document === 'undefined' || !document.fullscreenEnabled} onClick={toggleFullscreen}><Icon name="fullscreen"/></Button>
          <Popover align="end" trigger={props=><Button {...props} aria-label={words.chooseColumns}><Icon name="columns" /></Button>}>
            <div className={styles.columnMenu}>
              <div className={styles.columnActions}>
                <button type="button" onClick={resetColumns}>{words.defaultView}</button>
                <button type="button" onClick={() => setColumns(['name'])}>{words.hideAll}</button>
                <button type="button" onClick={() => setColumns(allColumns)}>{words.showAll}</button>
              </div>
              {layout.order.map((key) => <div key={key} className={styles.columnOption}
                onDragOver={(e) => e.preventDefault()}
                onDrop={(e) => {
                  e.preventDefault()
                  const source = e.dataTransfer.getData('text/plain')
                  if ((allColumns as readonly string[]).includes(source)) moveColumn(source as Column, key)
                }}
              >
                <button type="button" className={styles.columnGrip} title={words.moveColumn(names[key])} aria-label={words.moveColumn(names[key])} aria-keyshortcuts="ArrowUp ArrowDown" draggable
                  onDragStart={(e) => { e.dataTransfer.effectAllowed = 'move'; e.dataTransfer.setData('text/plain', key) }}
                  onKeyDown={(e) => {
                    if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return
                    e.preventDefault()
                    const index = layout.order.indexOf(key)
                    const target = layout.order[index + (e.key === 'ArrowUp' ? -1 : 1)]
                    if (target) moveColumn(key, target)
                    const handle = e.currentTarget
                    requestAnimationFrame(() => handle.focus({ preventScroll: true }))
                  }}
                ><Icon name="grip" size="md" /></button>
                <label><input type="checkbox" checked={columns.includes(key)} disabled={key==='name'} onChange={e=>setColumns(e.target.checked ? [...columns, key] : columns.filter(col=>col!==key))}/>{names[key]}</label>
              </div>)}
            </div>
          </Popover>
        </div>
        {fullscreenFailed && <p role="status" className={styles.note}>{words.fullFailed}</p>}
        <div className={styles.tableScroll}><table className={`${styles.table} ${density !== 'normal' ? styles[density] : ''}`}>
          <thead><tr>{columns.map(key=><th key={key} scope="col" data-col={key} draggable
            onDragOver={(e) => e.preventDefault()}
            onDrop={(e) => {
              e.preventDefault()
              const source = e.dataTransfer.getData('text/plain')
              if ((allColumns as readonly string[]).includes(source)) moveColumn(source as Column, key)
            }}
            onDragStart={(e) => { e.dataTransfer.effectAllowed = 'move'; e.dataTransfer.setData('text/plain', key) }}
            aria-sort={sort.key===key?(sort.desc?'descending':'ascending'):undefined}>
            <button type="button" onClick={()=>{setSort({key,desc:sort.key===key&&!sort.desc});setPage(0)}}>
              {names[key]}{sort.key===key && <Icon name={sort.desc?'sortDown':'sortUp'} size="sm"/>}
            </button>
          </th>)}</tr></thead>
          <tbody>{visible.map(({profile:p,values:v})=><tr key={p.id} className={styles.row} onClick={()=>void navigate('/profiles/'+p.id)}>
            {columns.map(key=><td key={key} className={key==='hosts'&&v.hosts===0?styles.noHostValue:undefined}>{key==='name'?<Link className={styles.link} to={'/profiles/'+p.id} onClick={e=>e.stopPropagation()}>{p.name}<small>{p.description}</small></Link>:key==='protocol' && p.config && 'security' in p.config && p.config.security==='reality' ? v.protocol+' REALITY' : typeof v[key]==='number'?fmtNumber(v[key],locale):v[key]??'?'}</td>)}
          </tr>)}</tbody>
        </table></div>{pager}
      </section>)}
    </div>
  )
}
