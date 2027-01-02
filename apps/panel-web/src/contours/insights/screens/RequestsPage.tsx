import { useSearchParams } from 'react-router-dom'
import { getHostFreshness } from '@/lib/old/hosts'
import { useHostsList } from '@/lib/domain/hostInventory'
import { fmtDateTime } from '@/lib/format'
import { Select } from '@/ui/Select/Select'
import { fetches } from '@/contours/insights/lib/details'
import { useQuery } from '@tanstack/react-query'
import { request } from '@/lib/net/client'
import { RegistryRows } from '@/contours/insights/components/RegistryRows'
import { Input } from '@/ui/Field/Field'
import { PAGE_SIZE, oldServer } from '@/contours/insights/lib/details'
import { useState } from 'react'
import { BarRow } from '@/contours/insights/components/BarRow'
import styles from '@/contours/insights/components/insights.module.css'
import { DICT } from '@/contours/insights/dict'
import { useInsights } from '@/contours/insights/hooks/useInsights'
import { perUserPerDay, shareOf, unknownClients } from '@/contours/insights/lib/requests'
import { fmtNumber } from '@/lib/format'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { HourBars } from '@/ui/HourBars/HourBars'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import { Segmented } from '@/ui/Segmented/Segmented'

type Window = '7' | '30' | '90'
const WINDOWS: readonly Window[] = ['7', '30', '90']
const CLIENTS_SHOWN = 8
const PER_DAY_DIGITS = 1

export default function RequestsPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const [windowDays, setWindowDays] = useState<Window>('7')
  const days = Number(windowDays)
  const [params,setParams] = useSearchParams()
  const [search,setSearch] = useState('')
  const [offset,setOffset] = useState(0)
  const client = params.get('client') ?? ''
  const hostId = params.get('hostId') ?? ''
  const filter = (key:string,value:string) => {
    const next = new URLSearchParams(params)
    if (value) next.set(key,value)
    else next.delete(key)
    setOffset(0)
    setParams(next, {replace:true})
  }
  const list = useQuery({queryKey:['request-registry',days,search,client,hostId,offset], retry:false,
    queryFn:() => request('/api/dashboard/subscription-requests', fetches, {params:{search,days,client:client || undefined,hostId:hostId || undefined,offset,limit:PAGE_SIZE}})})
  const legacy = oldServer(list.error)
  const aggregate = useInsights(days,legacy)
  const query = legacy ? aggregate : list
  const hosts = useHostsList()
  const freshness = useQuery({queryKey:['host-freshness',hostId], enabled:Boolean(hostId) && !legacy,
    queryFn:() => getHostFreshness(hostId)})
  const fresh = freshness.data
  const percent = fresh && fresh.total > 0 ? Math.round(shareOf(fresh.current, fresh.total)) : null
  const registry = list.data
  const data = registry ? {total:registry.total,uniqueUsers:registry.users,byClient:registry.clients,byHourUtc:registry.byHourUtc} : legacy ? aggregate.data?.subRequests : undefined
  const ru = locale === 'ru'
  const searchLabel = ru ? 'Юзер, клиент или адрес' : 'User, client or address'
  const clients = new Set([client, ...(registry?.clients.map(c => c.client) ?? [])].filter(Boolean))
  const leader = data?.byClient[0]?.count ?? 0
  const perDay = data ? perUserPerDay(data.total, data.uniqueUsers, days) : null
  return (
    <div className={`${styles.page} ${styles.requests}`}>
      <div className={styles.registryToolbar} role="group" aria-label={words.requestsTitle}>
        <Segmented<Window> label={words.periodLabel} value={windowDays} onChange={value => { setWindowDays(value); setOffset(0) }} options={WINDOWS.map((w) => ({ value: w, label: words.days(Number(w)) }))} />
        {!legacy && <>
        <Select look="filter" className={styles.registrySelect} aria-label={ru ? 'Клиент' : 'Client'} value={client} onChange={e => filter('client',e.target.value)}
          options={[{value:'',label:ru ? 'Все клиенты' : 'All clients'}, ...[...clients].map(c => ({value:c,label:c}))]} />
        <Select look="filter" className={styles.registrySelect} aria-label={ru ? 'Хост' : 'Host'} value={hostId} onChange={e => filter('hostId',e.target.value)}
          options={[{value:'',label:ru ? 'Все хосты' : 'All hosts'}, ...(hostId && !hosts.data?.hosts.some(h => h.id === hostId) ? [{value:hostId,label:hostId}] : []),
            ...(hosts.data?.hosts ?? []).map(h => ({value:h.id,label:h.remark || h.addressOverride || h.id}))]} />
          <Input className={styles.registrySearch} fieldSize="sm" type="search" aria-label={searchLabel} placeholder={searchLabel} maxLength={160} value={search} onChange={e => {setSearch(e.target.value); setOffset(0)}} />
        </>}
      </div>
      {!legacy && hosts.isError && <button type="button" onClick={() => void hosts.refetch()}>{ru ? 'Повторить загрузку хостов' : 'Retry loading hosts'}</button>}
      {query.isPending && <QueryLoading label={words.loading} />}
      {query.isError && <QueryFailed fullPage title={words.failedTitle} body={failureText(query.error, locale)} retryLabel={words.retry} onRetry={() => void query.refetch()} />}
      {data && <dl className={`${styles.stats} ${styles.requestStats}`}>
        {[
          [words.statRequests, fmtNumber(data.total, locale)],
          [words.statUsers, fmtNumber(data.uniqueUsers, locale)],
          [words.statPerDay, perDay === null ? '—' : perDay.toFixed(PER_DAY_DIGITS)],
          hostId && !legacy ? [ru ? 'Ещё не обновили' : 'No newer fetch', fresh ? fmtNumber(fresh.stale, locale) : '—']
            : [words.statUnknown, fmtNumber(unknownClients(data.byClient), locale)],
        ].map(([label, value]) => <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}
      </dl>}
      {hostId && !legacy && <section className={`${styles.panel} ${styles.freshness}`}>
        <div className={styles.toolbar}>
          <h2 className={styles.panelTitle}>{ru ? 'Версия подписки по хосту' : 'Host subscription freshness'}</h2>
          {fresh && <span className={styles.note}>{ru ? 'Последнее изменение' : 'Last changed'} · {fmtDateTime(fresh.configChangedAt, locale)}</span>}
        </div>
        {freshness.isPending && <QueryLoading label={words.loading} />}
        {freshness.isError && <QueryFailed title={words.failedTitle} body={failureText(freshness.error,locale)} retryLabel={words.retry} onRetry={() => void freshness.refetch()} />}
        {fresh && <>
          <BarRow label={ru ? 'Забрали подписку после изменения' : 'Fetched since the last change'}
            value={`${fmtNumber(fresh.current, locale)} / ${fmtNumber(fresh.total, locale)}${percent === null ? '' : ` · ${percent}%`}`}
            percent={percent ?? 0} />
          <p className={fresh.stale ? styles.amber : styles.note}>{ru ? 'Ещё не обновили' : 'No newer fetch'} · {fmtNumber(fresh.stale, locale)}</p>
          <p className={styles.note}>{ru ? 'Из них без запроса за период хранения' : 'Of these, no fetch within the retention window'} ({words.days(fresh.retentionDays)}) · {fmtNumber(fresh.neverFetched, locale)}</p>
        </>}
      </section>}
      {data && data.total === 0 && (
        <div className={styles.empty}>
          <h2 className={styles.emptyTitle}>{words.noRequests}</h2>
          <p>{words.noRequestsBody}</p>
        </div>
      )}
      {data && data.total > 0 && (
        <div className={styles.columns}>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.byClient}</h2>
            {data.byClient.slice(0, CLIENTS_SHOWN).map((c) => (
              <BarRow key={c.client} label={c.client} value={fmtNumber(c.count, locale)} percent={shareOf(c.count, leader)} />
            ))}
          </section>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.byHour}</h2>
            <HourBars label={words.byHour} values={data.byHourUtc} title={words.hourTitle} />
          </section>
        </div>
      )}
      {registry && (registry.total > 0 || offset > 0) && <RegistryRows columns={[
        ...(ru ? ['Когда','Юзер','Клиент','User-Agent','Формат','Адрес'] : ['When','User','Client','User-Agent','Format','Address']),
        ...(hostId ? [ru ? 'Версия подписки' : 'Subscription version'] : [])]}
        total={registry.total} limit={PAGE_SIZE} offset={offset} move={setOffset}>
        {registry.rows.map(row => <tr key={row.id}><th scope="row">{fmtDateTime(row.at,locale)}</th><td>{row.username}</td><td>{row.client}</td>
          <td>{row.userAgent || '—'}</td><td>{row.format || '—'}</td><td>{row.address || '—'}</td>
          {hostId && <td>{!registry.hostChangedAt ? '—' : new Date(row.at) > new Date(registry.hostChangedAt)
            ? (ru ? 'После изменения' : 'Since change') : (ru ? 'До изменения' : 'Before change')}</td>}
        </tr>)}
      </RegistryRows>}
    </div>
  )
}
