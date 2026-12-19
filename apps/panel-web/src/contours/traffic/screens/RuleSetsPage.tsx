import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useDict, useLocale } from '@/lib/i18n'
import { isApiError } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { isRecord } from '@/lib/net/parse'
import { guardedLeave } from '@/lib/leaveGuard'
import { useDraftLeave } from '@/ui/Dialog/useDraftLeave'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Field, Input } from '@/ui/Field/Field'
import { Icon } from '@/ui/Icon/Icon'
import { QueryLoading } from '@/ui/QueryState/QueryState'
import { Segmented } from '@/ui/Segmented/Segmented'
import { useToast } from '@/ui/Toast/useToast'
import { eraseRuleSet, listRuleSets, refreshRuleSet, saveRuleSet, type RuleSet, type RuleSetInput, type RuleSetUse } from '@/contours/traffic/lib/routingApi'
import { RoutingState } from '@/contours/traffic/components/RoutingState'
import styles from '@/contours/traffic/components/routingScreens.module.css'
import { routingWords } from '@/contours/traffic/routingWords'

const key = ['rule-sets']
const kinds = ['domain','ip'] as const
const sources = ['manual','url'] as const
const blank: RuleSetInput = { name:'', kind:'domain', source:'manual', entries:[], url:null, refreshHours:24 }
const editable = ({ name, kind, source, entries, url, refreshHours }: RuleSetInput): RuleSetInput => ({ name, kind, source, entries, url, refreshHours })

function dependencyLink(use: RuleSetUse) {
  return use.kind === 'node-dns' ? '/dns/' + encodeURIComponent(use.id) : '/routes'
}

function RuleSetEditor({ item, finish }: { item?: RuleSet; finish: (result?: RuleSet) => void }) {
  const words = useDict(routingWords)
  const w = words.rules
  const { locale } = useLocale()
  const toast = useToast()
  const query = useQueryClient()
  const [stored, setStored] = useState(item)
  const [draft, setDraft] = useState(() => editable(item ?? blank))
  const [entries, setEntries] = useState(draft.entries.join('\n'))
  const [issue, setIssue] = useState<{ field:string; message:string }>()
  const [deleting, setDeleting] = useState(false)
  const [blocked, setBlocked] = useState<RuleSetUse[] | null>(null)
  const input = { ...draft, name:draft.name.trim(), entries:draft.source === 'manual' && entries ? entries.split(/\r?\n/) : [],
    url:draft.source === 'url' ? draft.url?.trim() || null : null }
  const baseline = editable(stored ?? blank)
  const untouched = JSON.stringify(input) === JSON.stringify({ ...baseline, entries:baseline.source === 'manual' ? baseline.entries : [] })
  function accept(next: RuleSet) {
    setStored(next); setDraft(editable(next)); setEntries(next.entries.join('\n')); setIssue(undefined)
    void query.invalidateQueries({ queryKey:key })
  }
  function reject(error: unknown) {
    const detail = isApiError(error) && isRecord(error.body) ? error.body : undefined
    const field = typeof detail?.field === 'string' ? detail.field : detail?.error === 'RULE_SET_NAME_TAKEN' ? 'name' : detail?.error === 'RULE_SET_SOURCE_FAILED' ? 'url' : ''
    const message = failureText(error, locale)
    setIssue({ field, message: typeof detail?.line === 'number' ? w.line(detail.line,message) : message })
  }
  const save = useMutation({ mutationFn: () => saveRuleSet(stored?.id, stored?.revision ? { ...input, expectedRevision:stored.revision } : input), onError:reject, onSuccess(next) {
    accept(next); toast.show(words.saved)
    if (!item) finish(next)
  } })
  const refresh = useMutation({ mutationFn: (id: string) => refreshRuleSet(id), onError:reject, onSuccess(next) { accept(next); toast.show(w.loaded) } })
  const remove = useMutation({ mutationFn: (id: string) => eraseRuleSet(id), onSuccess() {
    void query.invalidateQueries({ queryKey:key }); finish()
  }, onError(error) {
    if (isApiError(error) && error.code === 'RULE_SET_IN_USE' && isRecord(error.body) && Array.isArray(error.body.uses)) {
      const uses = error.body.uses.filter((use): use is RuleSetUse => isRecord(use) && typeof use.kind === 'string' && typeof use.id === 'string' && typeof use.name === 'string')
      setDeleting(false); setBlocked(uses)
    } else reject(error)
  } })
  const busy = save.isPending || refresh.isPending || remove.isPending
  const leave = useDraftLeave(!untouched, busy)
  function patch(next: Partial<RuleSetInput>) { setDraft(d => ({ ...d, ...next })); setIssue(undefined) }
  const message = (field: string) => issue?.field === field ? issue.message : undefined
  const fields = <div className={styles.window}>
    <Field label={w.name} requiredValue={stored ? undefined : draft.name} error={message('name')}>{props=><Input {...props} maxLength={100} disabled={busy} value={draft.name} onChange={e=>patch({name:e.target.value})} />}</Field>
    <div className={styles.fieldPair}>
      <div><p className={styles.muted}>{w.kind}</p><Segmented label={w.kind} value={draft.kind} options={kinds.map(value=>({value,label:w[value],disabledReason:busy ? words.loading : undefined}))} onChange={kind=>patch({kind})} />
        {message('kind') && <p className={styles.error}>{message('kind')}</p>}</div>
      <div><p className={styles.muted}>{w.source}</p><Segmented label={w.source} value={draft.source} options={sources.map(value=>({value,label:w[value],disabledReason:busy ? words.loading : undefined}))} onChange={source=>patch({source})} />
        {message('source') && <p className={styles.error}>{message('source')}</p>}</div>
    </div>
    {draft.source === 'manual' ? <Field label={w.entries} error={message('entries')}>{props=><textarea {...props} disabled={busy} className={styles.area} rows={7} value={entries} onChange={e=>{setEntries(e.target.value);setIssue(undefined)}} />}</Field> : <>
      <Field label={w.link} requiredValue={stored ? undefined : draft.url ?? null} error={message('url')}>{props=><Input {...props} disabled={busy} type="url" value={draft.url ?? ''} onChange={e=>patch({url:e.target.value})}/>}</Field>
      <Field label={w.hours} error={message('refreshHours')}>{props=><Input {...props} disabled={busy} type="number" min={1} max={720} value={draft.refreshHours || ''} onChange={e=>patch({refreshHours:Number(e.target.value)})}/>}</Field>
    </>}
    {message('') && !deleting && <p className={styles.error} role="alert">{message('')}</p>}
  </div>
  const submit = <Button variant="primary" loading={save.isPending} disabled={busy || untouched || !input.name} onClick={()=>save.mutate()}>{stored ? words.save : words.create}</Button>
  if (!stored) return <>{leave}<Dialog title={w.add} closeLabel={words.close} onClose={()=>finish()} footer={<><Button disabled={busy} onClick={()=>finish()}>{words.cancel}</Button>{submit}</>}>{fields}</Dialog></>
  return <div className={styles.rulesDetail}>
    {leave}
    <div className={styles.toolbar}><div><h2>{stored.name}</h2><code>{stored.reference}</code></div><div className={styles.actions}>
      <Button variant="danger" disabled={busy} onClick={()=>{ setIssue(undefined); if (stored.uses.length) setBlocked(stored.uses); else setDeleting(true) }}>{words.remove}</Button>{submit}
    </div></div>
    <section>
      {fields}
      {stored.source === 'url' && <>
        <div className={styles.actions}><Button disabled={busy || !untouched} loading={refresh.isPending} onClick={()=>{setIssue(undefined); refresh.mutate(stored.id)}}>{w.update}</Button>
          {stored.lastCheckedAt && <time className={styles.muted}>{w.checked} · {new Date(stored.lastCheckedAt).toLocaleString(locale)}</time>}</div>
        {stored.lastError && <p className={styles.error}>{stored.lastError}</p>}
      </>}
    </section>
    <section><h2>{w.uses}</h2>{stored.uses.length ? stored.uses.map(use=><Link className={styles.link} key={use.kind+use.id} to={dependencyLink(use)}>{use.name}</Link>) : <p>{w.none}</p>}</section>
    {deleting && <Confirm title={words.confirmDelete(stored.name)} labels={{confirm:words.remove,cancel:words.cancel}}
      onClose={()=>setDeleting(false)} onConfirm={()=>remove.mutate(stored.id)} state={{busy:remove.isPending,error:issue?.message}}>{words.deleteBody}</Confirm>}
    {blocked && <Dialog title={words.confirmDelete(stored.name)} closeLabel={words.close} onClose={()=>setBlocked(null)}
      footer={<Button onClick={()=>setBlocked(null)}>{words.close}</Button>}><div className={styles.window}>
      <p>{w.inUse}</p>{blocked.map(use=><Link key={use.kind+use.id} className={styles.link} to={dependencyLink(use)}>{use.name}</Link>)}</div></Dialog>}
  </div>
}

export default function RuleSetsPage() {
  const words = useDict(routingWords)
  const w = words.rules
  const { locale } = useLocale()
  const result = useQuery({ queryKey:key, queryFn:listRuleSets, retry:false })
  const [selected, setSelected] = useState<string | null>(null)
  const [adding, setAdding] = useState(false)
  const [filter, setFilter] = useState<'all' | RuleSet['kind']>('all')
  const [search, setSearch] = useState('')
  const items = result.data ?? []
  const visible = items.filter(item=>(filter === 'all' || item.kind === filter) &&
    (!search.trim() || [item.name,item.reference,...item.entries].some(value=>value.toLowerCase().includes(search.trim().toLowerCase()))))
  const item = items.find(entry=>entry.id===selected) ?? items[0]
  const add = <Button variant="primary" icon={<Icon name="plus" size="md"/>} onClick={()=>guardedLeave(()=>setAdding(true))}>{w.add}</Button>
  const created = (next?: RuleSet) => {
    setAdding(false)
    setSelected(next?.id ?? null)
    if (next) { setFilter('all'); setSearch('') }
  }
  return <div className={styles.page}>
    {result.isPending && <QueryLoading label={words.loading}/>}
    {result.isError && <RoutingState title={w.fail} body={failureText(result.error,locale)} error><Button onClick={()=>void result.refetch()}>{words.retry}</Button></RoutingState>}
    {result.isSuccess && !items.length && <RoutingState title={w.empty} body={w.intro}>{add}</RoutingState>}
    {result.isSuccess && items.length > 0 && <>
      <div className={styles.toolbar}><div className={styles.actions}>
        {(['all',...kinds] as const).map(kind=><Chip key={kind} label={kind === 'all' ? words.all : w[kind]}
          count={kind==='all' ? items.length : items.filter(row=>row.kind===kind).length} active={filter===kind} onClick={()=>setFilter(kind)}/>)}
      </div><div className={styles.actions}><Field label={words.search} labelHidden>{props=><Input {...props} type="search" fieldSize="sm" placeholder={words.search} value={search} onChange={e=>setSearch(e.target.value)}/>}</Field>{add}</div></div>
      <div className={styles.split}><aside className={styles.card}><p className={styles.muted}>{w.intro}</p>
        {visible.map(row=><button key={row.id} className={styles.listItem} aria-current={row.id===item?.id || undefined}
          onClick={()=>{if (item?.id!==row.id) guardedLeave(()=>setSelected(row.id))}}>{row.name}<small>{w[row.kind]} · {row.count ?? row.entries.length}</small></button>)}
        {!visible.length && <p>{words.noHits}</p>}
      </aside>{item && !adding && <RuleSetEditor key={item.id} item={item} finish={()=>setSelected(null)}/>}</div>
    </>}
    {adding && <RuleSetEditor finish={created}/>}
  </div>
}
