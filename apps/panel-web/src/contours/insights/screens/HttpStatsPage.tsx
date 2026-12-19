import { useQuery } from '@tanstack/react-query'
import { useState } from 'react'
import { useLocale } from '@/lib/i18n'
import { request } from '@/lib/net/client'
import { arr, bool, nullable, num, obj, str } from '@/lib/net/parse'
import { failureText } from '@/lib/net/messages'
import { Chip } from '@/ui/Chip/Chip'
import { Input } from '@/ui/Field/Field'
import { Segmented } from '@/ui/Segmented/Segmented'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import styles from '@/contours/insights/components/http.module.css'

const latency = { p50Ms: nullable(num), p95Ms: nullable(num) }
const response = obj({ startedAt: str, total: num, serverErrors: num, perSecond: num, ...latency,
  rows: arr(obj({ route: str, total: num, ok: num, clientErrors: num, serverErrors: num, ...latency })),
  series: arr(obj({ at: str, observed: bool, total: num, serverErrors: num })),
})
const periods = ['1h', '24h', '7d'] as const
type Period = typeof periods[number]
const labels = {
  ru: { period:'Период', options:['1 ч','24 ч','7 дн'], errors:'Только с ошибками', route:'Маршрут', total:'Запросов', rate:'Запросов в секунду', latency:'95% ответов быстрее', failed:'Ответы 5xx', graph:'Запросы, UTC', all:'Все запросы', load:'Загрузка статистики', empty:'Метрик пока нет', emptyBody:'Счёт начнётся с первого запроса к API панели.', failure:'Не удалось загрузить метрики', retry:'Повторить', none:'Нет подходящих маршрутов', missing:'До запуска панели', ms:'мс', since:'Сбор с' },
  en: { period:'Period', options:['1 h','24 h','7 d'], errors:'Errors only', route:'Route', total:'Requests', rate:'Requests per second', latency:'95% of responses faster than', failed:'5xx responses', graph:'Requests, UTC', all:'All requests', load:'Loading statistics', empty:'No metrics yet', emptyBody:'Counting starts with the first request to the panel API.', failure:'Could not load metrics', retry:'Retry', none:'No matching routes', missing:'Before panel start', ms:'ms', since:'Collecting since' },
}

export default function HttpStatsPage() {
  const {locale} = useLocale()
  const t = labels[locale]
  const [period, setPeriod] = useState<Period>('24h')
  const [search, setSearch] = useState('')
  const [errors, setErrors] = useState(false)
  const q = useQuery({queryKey:['http-stats', period], queryFn:() => request('/api/dashboard/http-stats', response, {params:{period}}), refetchInterval:30_000})
  const data = q.data
  const format = new Intl.NumberFormat(locale, { maximumFractionDigits: 2 })
  const duration = (ms: number | null) => ms === null ? '—' : format.format(ms) + ' ' + t.ms
  const rows = data?.rows.filter(row => (!errors || row.clientErrors + row.serverErrors > 0) && row.route.toLowerCase().includes(search.trim().toLowerCase())) ?? []
  const max = Math.max(1, ...(data?.series.map(s => s.total) ?? []))
  const tick = (iso:string) => new Intl.DateTimeFormat(locale,{timeZone:'UTC', hour:'2-digit', minute:'2-digit', hourCycle:'h23', ...(period === '7d' && {month:'short', day:'numeric'})}).format(new Date(iso))
  return <div className={styles.page}>
    {(!q.isError && (data?.total !== 0 || period !== '24h')) && <div className={styles.toolbar}>
      <Segmented<Period> label={t.period} value={period} onChange={setPeriod} options={periods.map((value,i) => ({value,label:t.options[i]!}))} />
      <Chip label={t.errors} active={errors} count={data?.rows.filter(r => r.clientErrors + r.serverErrors > 0).length} onClick={() => setErrors(!errors)} />
      <Input aria-label={t.route} placeholder={t.route} value={search} onChange={e => setSearch(e.target.value)} />
    </div>}
    {q.isPending && <QueryLoading label={t.load} />}
    {q.isError && <QueryFailed fullPage title={t.failure} body={failureText(q.error,locale)} retryLabel={t.retry} onRetry={() => void q.refetch()} />}
    {data && data.total === 0 && <section className={styles.empty}><h2>{t.empty}</h2><p>{t.emptyBody}</p>{period === '24h' && <Segmented<Period> label={t.period} value={period} onChange={setPeriod} options={periods.map((value,i) => ({value,label:t.options[i]!}))} />}</section>}
    {data && data.total > 0 && <>
      <div className={styles.metrics}>{[[t.total,format.format(data.total)],[t.rate,format.format(data.perSecond)],[t.latency,duration(data.p95Ms)],[t.failed,format.format(data.serverErrors)]].map(([label,value]) =>
        <div key={label}><strong>{value}</strong><span>{label}</span></div>)}</div>
      <section className={styles.plot}><header><h2>{t.graph}</h2><span>{t.all} · <b>{t.failed}</b></span></header>
        <svg role="img" aria-label={t.graph} viewBox={'0 0 '+data.series.length+' 100'} preserveAspectRatio="none">
          {data.series.map((s,i) => <g key={s.at}><title>{tick(s.at)} UTC · {s.observed ? format.format(s.total)+' / 5xx '+format.format(s.serverErrors) : t.missing}</title>
            <rect x={i+0.13} y={100-100*s.total/max} width=".74" height={100*s.total/max} />
            <rect className={styles.error} x={i+0.13} y={100-100*s.serverErrors/max} width=".74" height={100*s.serverErrors/max} /></g>)}
        </svg>
        <div className={styles.ticks}>{[0,.25,.5,.75,1].map(p => {const s=data.series[Math.round(p*(data.series.length-1))]; return s && <span key={p}>{tick(s.at)}</span>})}</div>
      </section>
      <div className={styles.scroll}><table><thead><tr>{[t.route,t.total,'2xx','4xx','5xx','p50','p95'].map(h=><th key={h} scope="col">{h}</th>)}</tr></thead>
        <tbody>{rows.map(r=><tr key={r.route}><th scope="row">{r.route}</th>{[r.total,r.ok,r.clientErrors,r.serverErrors].map((v,i)=><td key={i}>{format.format(v)}</td>)}<td>{duration(r.p50Ms)}</td><td>{duration(r.p95Ms)}</td></tr>)}</tbody></table>
        {!rows.length && <p>{t.none}</p>}</div>
      <small>{t.since} {new Date(data.startedAt).toLocaleString(locale,{timeZone:'UTC'})} UTC</small>
    </>}
  </div>
}
