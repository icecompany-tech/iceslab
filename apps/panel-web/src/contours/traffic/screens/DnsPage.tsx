import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useDict, useLocale } from '@/lib/i18n'
import { guardedLeave } from '@/lib/leaveGuard'
import { failureText } from '@/lib/net/messages'
import { isApiError } from '@/lib/net/errors'
import { isRecord } from '@/lib/net/parse'
import type { NodeSyncStatus } from '@/lib/old/nodes'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Check } from '@/ui/Check/Check'
import { Dialog } from '@/ui/Dialog/Dialog'
import { useDraftLeave } from '@/ui/Dialog/useDraftLeave'
import { Field, Input } from '@/ui/Field/Field'
import { QueryLoading } from '@/ui/QueryState/QueryState'
import { Select } from '@/ui/Select/Select'
import { useToast } from '@/ui/Toast/useToast'
import { RoutingState } from '@/contours/traffic/components/RoutingState'
import styles from '@/contours/traffic/components/routingScreens.module.css'
import { DNS_STRATEGIES, listDnsNodes, readDnsNode, readDnsSync, saveDnsNode, type DnsNode, type DnsResolver, type DnsStrategy, type NodeDns } from '@/contours/traffic/lib/routingApi'
import { routingWords } from '@/contours/traffic/routingWords'

const nodesKey = ['nodes', 'dns']
const detailKey = (id:string) => ['node-dns',id]
const syncKey = (id:string) => ['node-sync-status',id]
const blank: NodeDns = { servers:[] }
const serverLabel = (node:DnsNode) => node.dns?.servers.map(server=>server.address).join(', ')
const copySettings = (settings:NodeDns | null | undefined) => structuredClone(settings ?? blank)
const lines = (text:string) => text.split(/\r?\n/).map(line=>line.trim()).filter(Boolean)

function addressValid(address:string) {
  if (/^\d{1,3}(?:\.\d{1,3}){3}$/.test(address)) return address.split('.').every(part=>Number(part)<=255 && String(Number(part))===part)
  try {
    if (/^https:\/\//i.test(address) && !/\s/.test(address)) {
      const url = new URL(address)
      return !!url.hostname && !url.username && !url.password && !url.hash && url.port!=='0'
    }
    if (address.includes(':')) return !!new URL('http://['+address+']/').hostname
  } catch { return false }
  return false
}

function applyState(node: DnsNode, sync: NodeSyncStatus | undefined) {
  const cores = node.cores?.cores
  if (cores?.every(core => core.rendersDns === false)) return 'unsupported'
  if (!sync) return 'unknown'
  if (sync.applied) return cores?.some(core => core.rendersDns === true) ? 'applied' : 'configApplied'
  if (!sync.online) return 'offline'
  const failure = node.lastInboundSyncError
  return failure && Date.parse(failure.at) >= Date.parse(sync.configChangedAt) ? 'refused' : 'pending'
}

type ResolverIssue = { field:string; message:string }

function ResolverWindow({ existing, adding, accept, close, addresses, initialIssue }: {
  existing:DnsResolver; adding:boolean; accept:(server:DnsResolver)=>void; close:()=>void; addresses:string[]; initialIssue?:ResolverIssue
}) {
  const words = useDict(routingWords)
  const w = words.dns
  const [address,setAddress] = useState(existing.address)
  const [domains,setDomains] = useState((existing.domains ?? []).join('\n'))
  const [ips,setIps] = useState((existing.expectIps ?? []).join('\n'))
  const [stop,setStop] = useState(!!existing.skipFallback)
  const [issue,setIssue] = useState(initialIssue)
  function submit() {
    const normalized=address.trim()
    if (!addressValid(normalized)) { setIssue({field:'address',message:w.invalid}); return }
    if (addresses.includes(normalized)) { setIssue({field:'address',message:w.duplicate}); return }
    accept({ address:normalized, domains:lines(domains), expectIps:lines(ips), skipFallback:stop })
  }
  return <Dialog title={adding ? w.resolver : w.edit} closeLabel={words.close} onClose={close}
    footer={<><Button onClick={close}>{words.cancel}</Button><Button variant="primary" onClick={submit}>{adding ? w.add : words.save}</Button></>}>
    <div className={styles.window}>
      <Field label={w.address} error={issue?.field==='address' ? issue.message : undefined}>{props=><Input {...props} autoFocus value={address} onChange={e=>{setAddress(e.target.value);setIssue(undefined)}}/>}</Field>
      <Field label={w.domains} error={issue?.field==='domains' ? issue.message : undefined}>{props=><textarea {...props} className={styles.area} rows={3} value={domains} onChange={e=>{setDomains(e.target.value);setIssue(undefined)}}/>}</Field>
      <Field label={w.ips} error={issue?.field==='expectIps' ? issue.message : undefined}>{props=><textarea {...props} className={styles.area} rows={2} value={ips} onChange={e=>{setIps(e.target.value);setIssue(undefined)}}/>}</Field>
      <label className={styles.check}><Check label={w.stop} checked={stop} onChange={setStop}/>{w.stop}</label>
    </div>
  </Dialog>
}

function DnsEditor({ node, nodes }: { node:DnsNode; nodes:DnsNode[] }) {
  const words = useDict(routingWords)
  const w = words.dns
  const { locale } = useLocale()
  const client = useQueryClient()
  const navigate = useNavigate()
  const toast = useToast()
  const [stored,setStored] = useState(node)
  const [draft,setDraft] = useState(()=>copySettings(node.dns))
  const [resolver,setResolver] = useState<number | null>(null)
  const [resolverIssue,setResolverIssue] = useState<ResolverIssue>()
  const [copy,setCopy] = useState<string | null>(null)
  const [issue,setIssue] = useState('')
  const status = useQuery({ queryKey:syncKey(node.id), queryFn:async()=>{
    const [sync, latest] = await Promise.all([readDnsSync(node.id),readDnsNode(node.id)])
    return { sync, latest }
  }, retry:false, refetchInterval:row=>row.state.data?.sync.applied === false ? 5000 : false })
  const changed = JSON.stringify(draft) !== JSON.stringify(stored.dns ?? blank)
  const save = useMutation({ mutationFn:()=>saveDnsNode(node.id, draft.servers.length || draft.queryStrategy || draft.disableCache ? draft : null),
    onError:error=>{
      const body = isApiError(error) && isRecord(error.body) ? error.body : undefined
      const problem = Array.isArray(body?.issues) ? body.issues.find(issue=>isRecord(issue) && Array.isArray(issue.path) && issue.path[1]==='servers') : undefined
      if (problem?.path && typeof problem.path[2]==='number' && problem.path[2]<draft.servers.length && typeof problem.path[3]==='string' && typeof problem.message==='string') {
        setResolverIssue({field:problem.path[3],message:problem.message})
        setResolver(problem.path[2])
      } else setIssue(failureText(error,locale))
    }, onSuccess:next=>{
      setStored(next); setDraft(copySettings(next.dns)); setIssue(''); toast.show(words.saved)
      client.setQueryData(detailKey(node.id),next)
      void client.invalidateQueries({queryKey:['nodes']}); void client.resetQueries({queryKey:syncKey(node.id)})
    },
  })
  const leave = useDraftLeave(changed,save.isPending)
  const latest = status.data?.latest ?? stored
  const state = applyState(latest, status.isError ? latest.configSync : status.data?.sync ?? latest.configSync)
  const sources = nodes.filter(row=>row.id!==node.id && row.dns!==undefined)
  function setServers(servers:DnsResolver[]) { setDraft(value=>({...value,servers})); setIssue('') }
  function move(from:number,to:number) {
    const servers=[...draft.servers]
    const [entry]=servers.splice(from,1)
    if (entry) { servers.splice(to,0,entry);setServers(servers) }
  }
  return <div className={styles.page}>
    {leave}
    <div className={styles.toolbar}><div><h2>{node.name}</h2><Button onClick={()=>guardedLeave(()=>navigate('/dns'))}>{w.back}</Button></div>
      <div className={styles.actions}><Button disabled={!changed || save.isPending} onClick={()=>{setDraft(copySettings(stored.dns));setIssue('')}}>{words.cancel}</Button>
        <Button variant="primary" loading={save.isPending} disabled={!changed} onClick={()=>{setIssue('');save.mutate()}}>{words.save}</Button></div></div>
    {issue && <p role="alert" className={styles.error}>{issue}</p>}
    <div className={styles.summary}>
      <div className={styles.stack}>
        <section className={styles.card}>
          <div className={styles.toolbar}><h2>{w.servers}</h2><Button disabled={!sources.length || save.isPending} onClick={()=>setCopy(sources[0]?.id ?? '')}>{w.copy}</Button></div>
          {!draft.servers.length && <p className={styles.muted}>{w.defaultList}</p>}
          {draft.servers.map((server,index)=><div className={styles.toolbar} key={server.address+index}>
            <div><code>{server.address}</code>{server.domains?.length ? <p className={styles.muted}>{server.domains.join(', ')}</p> : null}</div>
            <div className={styles.actions}><Button disabled={index===0 || save.isPending} onClick={()=>move(index,index-1)}>{w.earlier}</Button>
              <Button disabled={index===draft.servers.length-1 || save.isPending} onClick={()=>move(index,index+1)}>{w.later}</Button>
              <Button disabled={save.isPending} onClick={()=>setResolver(index)}>{w.edit}</Button>
              <Button disabled={save.isPending} onClick={()=>setServers(draft.servers.filter((_,i)=>i!==index))}>{words.remove}</Button></div>
          </div>)}
          <div><Button disabled={save.isPending} onClick={()=>setResolver(draft.servers.length)}>{w.add}</Button></div>
        </section>
        <section className={styles.card}>
          <Field label={w.strategy}>{props=><Select {...props} disabled={save.isPending} value={draft.queryStrategy ?? ''} options={DNS_STRATEGIES.map(value=>({value,label:w.strategies[value]}))}
            onChange={e=>{const value=e.target.value as DnsStrategy | ''; setDraft(prev=>({...prev,queryStrategy:value || undefined}));setIssue('')}}/>}</Field>
          <label className={styles.check}><Check label={w.disableCache} checked={!!draft.disableCache} disabled={save.isPending} onChange={disableCache=>{setDraft(prev=>({...prev,disableCache:disableCache || undefined}));setIssue('')}}/>{w.disableCache}</label>
        </section>
      </div>
      <aside className={styles.card}><h2>{w.summary}</h2><p>{w.status} · {w[state]}</p>
        {state === 'refused' && <p className={styles.error}>{latest.lastInboundSyncError?.message}</p>}{status.isError && <div><Button onClick={()=>void status.refetch()}>{words.retry}</Button></div>}
        <p>{w.servers} · {draft.servers.length}</p><p>{w.strategy} · {w.strategies[draft.queryStrategy ?? '']}</p><p>{w.cache} · {draft.disableCache ? w.no : w.yes}</p>
      </aside>
    </div>
    {resolver !== null && <ResolverWindow existing={draft.servers[resolver] ?? {address:''}} adding={resolver===draft.servers.length}
      initialIssue={resolverIssue} addresses={draft.servers.filter((_,i)=>i!==resolver).map(server=>server.address)}
      close={()=>{setResolverIssue(undefined);setResolver(null)}}
      accept={server=>{const next=[...draft.servers];next[resolver]=server;setServers(next);setResolverIssue(undefined);setResolver(null)}}/>}
    {copy !== null && <Dialog title={w.copyTitle} closeLabel={words.close} onClose={()=>setCopy(null)} footer={<>
      <Button onClick={()=>setCopy(null)}>{words.cancel}</Button><Button variant="primary" disabled={!copy} onClick={()=>{
        const source = sources.find(row=>row.id===copy)
        if (source) {setDraft(copySettings(source.dns));setIssue('');setCopy(null)}
      }}>{w.put}</Button></>}>
      <Field label={w.node}>{props=><Select {...props} options={sources.map(row=>({value:row.id,label:row.name}))} value={copy} onChange={e=>setCopy(e.target.value)}/>}</Field>
    </Dialog>}
  </div>
}

export default function DnsPage() {
  const words = useDict(routingWords)
  const w = words.dns
  const { locale } = useLocale()
  const { id } = useParams()
  const nodes = useQuery({queryKey:nodesKey,queryFn:listDnsNodes,retry:false})
  const current = useQuery({queryKey:detailKey(id ?? ''),queryFn:()=>readDnsNode(id ?? ''),enabled:!!id,retry:false})
  const [filter,setFilter] = useState<'all'|'own'|'inherit'|'waiting'>('all')
  const [search,setSearch] = useState('')
  const rows=nodes.data ?? []
  const term=search.trim().toLowerCase()
  const syncKnown = rows.some(row=>row.configSync !== undefined)
  const allSyncKnown = rows.every(row=>row.configSync !== undefined)
  const groups = { all:rows, own:rows.filter(row=>row.dns!=null), inherit:rows.filter(row=>row.dns===null),
    waiting:rows.filter(row=>row.configSync?.applied===false) }
  const visible=groups[filter].filter(row=>[row.name,serverLabel(row) ?? ''].some(text=>text.toLowerCase().includes(term)))
  const active = id ? current : nodes
  if (active.isPending) return <QueryLoading label={words.loading}/>
  if (active.isError) return <RoutingState title={w.fail} body={failureText(active.error,locale)} error><Button onClick={()=>void active.refetch()}>{words.retry}</Button></RoutingState>
  if (id && current.data) return <DnsEditor key={id} node={current.data} nodes={rows}/>
  if (!rows.length) return <RoutingState title={w.empty}><Link className={styles.link} to="/nodes">{w.noNodes}</Link></RoutingState>
  return <div className={styles.page}>
    <div className={styles.toolbar}><div className={styles.actions}>
      {(['all','own','inherit','waiting'] as const).map(key=>key==='waiting' && !syncKnown
        ? <Button key={key} disabled title={w.unknown}>{w.waiting}</Button>
        : <Chip key={key} active={filter===key} label={key==='all'?words.all:w[key]}
          count={key==='waiting' && !allSyncKnown ? undefined : groups[key].length} onClick={()=>setFilter(key)}/>)}
    </div><Field label={w.search} labelHidden>{props=><Input {...props} type="search" fieldSize="sm" placeholder={w.search} value={search} onChange={e=>setSearch(e.target.value)}/>}</Field></div>
    <div className={styles.tableBox}><table className={styles.table}><thead><tr>
      {[w.node,w.servers,w.strategy,w.cache,w.status].map(label=><th key={label} scope="col">{label}</th>)}
    </tr></thead><tbody>{visible.map(node=><tr key={node.id}>
      <td><Link className={styles.link} to={'/dns/'+encodeURIComponent(node.id)}>{node.name}</Link></td>
      <td>{node.dns===undefined ? '—' : serverLabel(node) || w.defaultList}</td>
      <td>{node.dns===undefined ? '—' : w.strategies[node.dns?.queryStrategy ?? '']}</td>
      <td>{node.dns==null ? '—' : node.dns.disableCache ? w.no : w.yes}</td><td>{w[applyState(node,node.configSync)]}</td>
    </tr>)}</tbody></table></div>
    {!visible.length && <p>{words.noHits}</p>}
  </div>
}
