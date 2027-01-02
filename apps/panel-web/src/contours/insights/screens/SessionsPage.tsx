import { useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import { fmtBytes } from '@/lib/format'
import { useLocale } from '@/lib/i18n'
import { api } from '@/lib/old/api'
import { failureText } from '@/lib/net/messages'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Input } from '@/ui/Field/Field'
import { Icon } from '@/ui/Icon/Icon'
import { Menu } from '@/ui/Menu/Menu'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import styles from './sessions.module.css'

interface Row {
  engine?: string
  startedAt?: string
  bytes?: string
  userId: string | null
  username: string | null
  email: string | null
  address: string | null
  lastSeen: string | null
  observedAt: string
  removed: boolean
  nodeId: string
  nodeName: string
  ticket: string | null
}
interface Snapshot {
  rows: Row[]
  coverage: {nodeName: string; nodeId: string; state: 'live' | 'partial' | 'legacy' | 'unavailable'; sources?: string[]}[]
}
const words = {
  ru: {
    tabs: ['Все', 'Сняты, но на связи', 'Несколько адресов'], search: 'Юзер, нода или адрес',
    loading: 'Загрузка сессий', failed: 'Не удалось загрузить сессии', retry: 'Повторить', refresh: 'Обновить',
    empty: 'Сейчас нет активных адресов Xray', noNodes: 'В панели пока нет нод.', noHits: 'Ничего не найдено',
    partial: 'Неполные данные', unavailable: 'Нет свежих данных ядра', legacy: 'Старый агент: доступны сведения после снятия',
    cols: ['Юзер','Нода','Хост, протокол','Откуда','Время подключения','Трафик','Активность','Действия'],
    live: 'На связи', removed: 'Снят, но на связи', unknown: 'Неизвестно',
    hint: 'Xray показывает активные адреса. Несколько соединений с одного адреса объединены. Хост, протокол и трафик отдельного соединения ядро не сообщает.',
    streams: 'Активных адресов Xray и TCP-потоков Hysteria 2 в выборке нет.', hy2: 'Hysteria 2 показывает начало и трафик TCP-потока. Ядро не поддерживает обрыв выбранного потока.',
    reason: 'После снятия доступа открытое соединение может работать до отключения клиента.',
    actions: 'Действия', restart: 'Перезапустить Xray', cancel: 'Подождать клиента',
    confirm: 'Перезапустить Xray на ноде', scope: 'Все открытые соединения этого ядра прервутся. Клиенты с действующим доступом смогут подключиться снова.',
    restarting: 'Перезапуск…', done: 'Агент подтвердил перезапуск Xray.', stale: 'Обновите сессии перед новым подтверждением.',
  },
  en: {
    tabs: ['All', 'Removed but connected', 'Multiple addresses'], search: 'User, node or address',
    loading: 'Loading sessions', failed: 'Could not load sessions', retry: 'Retry', refresh: 'Refresh',
    empty: 'No active Xray addresses', noNodes: 'There are no nodes in the panel yet.', noHits: 'No matching sessions',
    partial: 'Partial observation', unavailable: 'No fresh core observations', legacy: 'Older agent: post-removal observations only',
    cols: ['User','Node','Host, protocol','Source','Connection time','Traffic','Activity','Actions'],
    live: 'Connected', removed: 'Removed but connected', unknown: 'Unknown',
    hint: 'Xray lists active addresses. Connections from the same address are grouped. The core does not report per-connection hosts, protocols or traffic.',
    streams: 'No active Xray addresses or Hysteria 2 TCP streams were observed.', hy2: 'Hysteria 2 reports TCP stream start times and bytes. The core cannot disconnect a selected stream.',
    reason: 'An open connection may outlive access removal until the client disconnects.',
    actions: 'Actions', restart: 'Restart Xray', cancel: 'Wait for the client',
    confirm: 'Restart Xray on', scope: 'All open connections on this core will close. Clients with access can reconnect.',
    restarting: 'Restarting…', done: 'The agent confirmed the Xray restart.', stale: 'Refresh sessions before confirming again.',
  },
}

export default function SessionsPage() {
  const { locale } = useLocale()
  const w = words[locale]
  const query = useQuery({queryKey:['live-sessions'],queryFn:async()=>(await api.get<Snapshot>('/api/sessions',{timeout:60000})).data, gcTime:0, retry:false})
  const [tab,setTab] = useState(0)
  const [search,setSearch] = useState('')
  const [chosen,setChosen] = useState<Row>()
  const restart = useMutation({
    mutationFn: (row:Row) => api.post('/api/nodes/'+row.nodeId+'/sessions/restart',
      {scope:'all-xray-connections',engine:'xray',ticket:row.ticket,email:row.email,address:row.address},{timeout:25000}),
    onSettled: () => {setChosen(undefined); void query.refetch()},
  })
  if(query.isPending) return <QueryLoading label={w.loading}/>
  if(query.isError) return <QueryFailed fullPage title={w.failed} body={failureText(query.error,locale)} retryLabel={w.retry} onRetry={()=>void query.refetch()}/>
  const {rows,coverage} = query.data
  const addresses = new Map<string,Set<string>>()
  for(const row of rows) {
    const user = row.userId ?? row.email
    if(!user || !row.address) continue
    const distinct = addresses.get(user) ?? new Set<string>()
    distinct.add(row.address)
    addresses.set(user,distinct)
  }
  const groups = [rows,rows.filter(r=>r.removed),rows.filter(r=>(addresses.get(r.userId ?? r.email ?? '')?.size ?? 0)>1)]
  const needle = search.trim().toLocaleLowerCase(locale)
  const shown = (groups[tab] ?? []).filter(row=>[row.username,row.nodeName,row.address].some(s=>s?.toLocaleLowerCase(locale).includes(needle)))
  const incomplete = coverage.filter(n=>n.state!=='live')
  const hasHy2 = coverage.some(n=>n.sources?.includes('hysteria'))
  return <div className={styles.page}>
    {rows.length > 0 && <div className={styles.bar}>
      {w.tabs.map((label,i)=><Chip key={label} label={label} count={groups[i]?.length} dot={i===1?'danger':i===2?'amber':undefined} active={tab===i} onClick={()=>setTab(i)}/>)}
      <Input type="search" fieldSize="sm" value={search} aria-label={w.search} placeholder={w.search} onChange={e=>setSearch(e.target.value)}/>
      <Button size="sm" onClick={()=>void query.refetch()} disabled={query.isFetching}>{w.refresh}</Button>
    </div>}
    {incomplete.length>0 && <div role="status" className={styles.notice}>{incomplete.map(n=>
      <div key={n.nodeId}>{n.nodeName} · {n.state==='legacy'?w.legacy:n.state==='partial'?w.partial:w.unavailable}</div>)}</div>}
    {restart.isError && <p role="alert">{failureText(restart.error,locale)} {w.stale}</p>}
    {restart.isSuccess && <p role="status">{w.done}</p>}
    {tab===1 && shown.length>0 && <p className={styles.warning}><Icon name="warn"/>{w.reason}</p>}
    {shown.length>0 ? <section className={styles.registry} title={w.hint}>
      <table><thead><tr>{w.cols.map(c=><th scope="col" key={c}>{c}</th>)}</tr></thead>
        <tbody>{shown.map((r,index)=><tr key={[r.nodeId,r.email,r.address,r.userId,index].join(':')} className={r.removed?styles.removed:(addresses.get(r.userId ?? r.email ?? '')?.size ?? 0)>1?styles.multiple:undefined}>
          <td>{r.username ?? w.unknown}</td><td>{r.nodeName}</td><td title={r.engine==='hysteria'?w.hy2:w.hint}>{r.engine==='hysteria'?'— · Hysteria 2':'— · Xray'}</td><td>{r.address ?? '—'}</td>
          <td>{new Date(r.startedAt ?? r.lastSeen ?? r.observedAt).toLocaleString(locale)}{!r.lastSeen && (locale==='ru'?' · замер':' · observed')}</td>
          <td title={r.engine==='hysteria'?w.hy2:w.hint}>{r.bytes===undefined?'—':fmtBytes(Number(r.bytes),locale)}</td><td>{r.removed?w.removed:r.engine==='hysteria' && r.lastSeen?new Date(r.lastSeen).toLocaleTimeString(locale):w.live}</td><td><Menu label={w.actions+' · '+(r.username??r.nodeName)} items={[
            {id:'restart',icon:'power',tone:'danger',label:r.engine==='hysteria'?(locale==='ru'?'Оборвать поток':'Disconnect stream'):w.restart,disabledReason:r.ticket?undefined:r.engine==='hysteria'?w.hy2:w.unavailable,
             onSelect:()=>{restart.reset();setChosen(r)}},
          ]}/></td></tr>)}</tbody>
      </table>
    </section> : <section className={styles.empty}><Icon name="fullscreen" size="xl"/><h2>{rows.length?w.noHits:!coverage.length?w.noNodes:incomplete.length?w.unavailable:hasHy2?w.streams:w.empty}</h2><p>{hasHy2?w.hy2:w.hint}</p>{!rows.length && <Button size="sm" disabled={query.isFetching} onClick={()=>void query.refetch()}>{w.refresh}</Button>}</section>}
    {chosen && <Dialog title={w.confirm+' '+chosen.nodeName+'?'} closeLabel={w.cancel} onClose={()=>{if(!restart.isPending)setChosen(undefined)}}
      footer={<><Button disabled={restart.isPending} onClick={()=>setChosen(undefined)}>{w.cancel}</Button>
        <Button variant="danger" disabled={restart.isPending} onClick={()=>restart.mutate(chosen)}>{restart.isPending?w.restarting:w.restart}</Button></>}>
      {w.scope} {locale==='ru' ? 'Точное число соединений неизвестно. Адресов в выборке ноды' : 'The exact connection count is unknown. Observed user–address pairs on this node'} · {rows.filter(r=>r.nodeId===chosen.nodeId && r.address).length}
    </Dialog>}
  </div>
}
