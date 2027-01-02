import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { Link, useSearchParams } from 'react-router-dom'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { updateUser } from '@/lib/old/users'
import { Button } from '@/ui/Button/Button'
import { Check } from '@/ui/Check/Check'
import { Chip } from '@/ui/Chip/Chip'
import { Confirm } from '@/ui/Dialog/Confirm'
import { useDraftLeave } from '@/ui/Dialog/useDraftLeave'
import { Field, Input } from '@/ui/Field/Field'
import { Menu } from '@/ui/Menu/Menu'
import { QueryLoading } from '@/ui/QueryState/QueryState'
import { Select } from '@/ui/Select/Select'
import { useToast } from '@/ui/Toast/useToast'
import { RoutingState } from '@/contours/traffic/components/RoutingState'
import styles from '@/contours/traffic/components/routingScreens.module.css'
import { listTorrentAttempts, readTorrentSettings, saveTorrentSettings, type TorrentAction, type TorrentAttempt, type TorrentPeriod, type TorrentSettings } from '@/contours/traffic/lib/routingApi'
import { routingWords } from '@/contours/traffic/routingWords'

const settingsKey = ['torrents','settings']
const attemptsKey = ['torrents','attempts']
const periods = ['24h','7d','30d'] as const
const actions = ['record','notify','disable'] as const
const limit = 25

function Settings({ settings, close }: { settings:TorrentSettings; close:()=>void }) {
  const words = useDict(routingWords)
  const w = words.torrents
  const { locale } = useLocale()
  const client = useQueryClient()
  const toast = useToast()
  const [draft,setDraft] = useState(settings)
  const [issue,setIssue] = useState('')
  const [confirmAuto,setConfirmAuto] = useState(false)
  const save = useMutation({mutationFn:(confirmed:boolean)=>saveTorrentSettings(draft,confirmed),onError:error=>setIssue(failureText(error,locale)),
    onSuccess:next=>{client.setQueryData(settingsKey,next);void client.invalidateQueries({queryKey:attemptsKey});toast.show(words.saved);close()}})
  const retentionOk = Number.isInteger(draft.retentionDays) && draft.retentionDays>=1 && draft.retentionDays<=365
  const thresholdOk = Number.isInteger(draft.threshold) && draft.threshold>=1 && draft.threshold<=100000
  const dirty = JSON.stringify(draft)!==JSON.stringify(settings)
  const supported = settings.supportedActions ?? ['record']
  const actionOk = supported.includes(draft.action)
  const leave = useDraftLeave(dirty,save.isPending)
  function patch(input:Partial<TorrentSettings>) { setDraft(old=>({...old,...input}));setIssue('') }
  function submit() {
    const newThreshold = draft.threshold !== settings.threshold || draft.windowHours !== settings.windowHours
    if (draft.recording && draft.action === 'disable' && (settings.action !== 'disable' || !settings.recording || newThreshold)) setConfirmAuto(true)
    else save.mutate(false)
  }
  return <div className={styles.page}>
    {leave}
    <div className={styles.toolbar}><h2>{w.settings}</h2><div className={styles.actions}>
      <Button disabled={save.isPending} onClick={close}>{words.cancel}</Button>
      <Button variant="primary" loading={save.isPending} disabled={!dirty || !retentionOk || !thresholdOk || !actionOk} onClick={submit}>{words.save}</Button>
    </div></div>
    {issue && <p role="alert" className={styles.error}>{issue}</p>}
    <div className={styles.summary}><div className={styles.stack}>
      <section className={styles.card}><h2>{w.recording}</h2>
        <label className={styles.check}><Check label={w.recording} checked={draft.recording} disabled={save.isPending} onChange={recording=>patch({recording})}/>{w.recording}</label>
        <Field label={w.retention} hint="1–365" error={retentionOk ? undefined : w.invalid}>{props=><Input {...props} type="number" min={1} max={365} disabled={save.isPending} value={draft.retentionDays || ''} onChange={e=>patch({retentionDays:Number(e.target.value)})}/>}</Field>
      </section>
      <section className={styles.card}><h2>{w.action}</h2>
        <Field label={w.action} hint={actions.some(value=>!supported.includes(value)) ? w.actionHint : undefined}>{props=><Select {...props} disabled={save.isPending} value={draft.action}
          options={actions.map(value=>({value,label:w.actions[value],disabled:!supported.includes(value)}))}
          onChange={e=>patch({action:e.target.value as TorrentAction})}/>}</Field>
        <Field label={w.threshold} hint="1–100000" error={thresholdOk ? undefined : w.invalid}>{props=><Input {...props} type="number" min={1} max={100000} disabled={save.isPending} value={draft.threshold || ''} onChange={e=>patch({threshold:Number(e.target.value)})}/>}</Field>
        <Field label={w.window}>{props=><Select {...props} disabled={save.isPending} value={String(draft.windowHours)} options={([1,24] as const).map(value=>({value:String(value),label:w.hours[value]}))}
          onChange={e=>patch({windowHours:e.target.value === '24' ? 24 : 1})}/>}</Field>
      </section>
    </div><aside className={styles.card}><p>{draft.recording ? w.recording : w.off}</p><p>{w.action} · {w.actions[draft.action]}</p></aside></div>
    {confirmAuto && <Confirm title={w.enableAuto} labels={{confirm:words.save,cancel:words.cancel}}
      state={{busy:save.isPending,error:issue}} onConfirm={()=>{setIssue('');save.mutate(true)}} onClose={()=>{if (!save.isPending) setConfirmAuto(false)}}>
      {w.autoConsequence(draft.threshold,w.hours[draft.windowHours])}
    </Confirm>}
  </div>
}

export default function TorrentsPage() {
  const words = useDict(routingWords)
  const w = words.torrents
  const { locale } = useLocale()
  const client = useQueryClient()
  const toast = useToast()
  const [params,setParams] = useSearchParams()
  const editing=params.get('view')==='settings'
  const [period,setPeriod] = useState<TorrentPeriod>('7d')
  const [disabled,setDisabled] = useState(false)
  const [search,setSearch] = useState('')
  const [offset,setOffset] = useState(0)
  const [chosen,setChosen] = useState<TorrentAttempt | null>(null)
  const [error,setError] = useState('')
  const settings = useQuery({queryKey:settingsKey,queryFn:readTorrentSettings,retry:false})
  const request = {period,disabled,search:search.trim(),offset,limit}
  const attempts = useQuery({queryKey:[...attemptsKey,request],queryFn:()=>listTorrentAttempts(request),retry:false,
    enabled:!editing && settings.data?.recording===true})
  const disable = useMutation({mutationFn:(id:string)=>updateUser(id,{status:'disabled'}),onError:err=>setError(failureText(err,locale)),
    onSuccess:()=>{setChosen(null); toast.show(words.saved); void client.invalidateQueries({queryKey:attemptsKey}); void client.invalidateQueries({queryKey:['users']})}})
  const showSettings = () => setParams({view:'settings'})
  const settingsButton = <Button onClick={showSettings}>{w.settings}</Button>
  if (settings.isPending) return <QueryLoading label={words.loading}/>
  if (settings.isError) return <RoutingState title={w.fail} body={failureText(settings.error,locale)} error><Button onClick={()=>void settings.refetch()}>{words.retry}</Button></RoutingState>
  if (editing) return <Settings settings={settings.data} close={()=>setParams({})}/>
  if (!settings.data.recording) return <RoutingState title={w.off} body={w.offBody}>{settingsButton}</RoutingState>
  if (attempts.isError) return <RoutingState title={w.fail} body={failureText(attempts.error,locale)} error><div className={styles.actions}>
    <Button onClick={()=>void attempts.refetch()}>{words.retry}</Button>{settingsButton}</div></RoutingState>
  const data=attempts.data
  const shown=Math.min(data?.total ?? 0,offset+(data?.rows.length ?? 0))
  const coverage = data && [w.coverage(data.coverage.reportingNodes,data.coverage.totalNodes),
    data.coverage.partialNodes ? w.partial(data.coverage.partialNodes) : null].filter(Boolean).join(' · ')
  return <div className={styles.page}>
    <div className={styles.toolbar}>
      <div className={styles.actions}><Field label={w.period} labelHidden>{props=><Select {...props} look="filter" value={period}
        options={periods.map(value=>({value,label:w.periods[value]}))} onChange={e=>{setPeriod(e.target.value as TorrentPeriod);setOffset(0)}}/>}</Field>
        <Chip label={words.all} count={data?.counts.all} active={!disabled} onClick={()=>{setDisabled(false);setOffset(0)}}/>
        <Chip label={w.disabled} count={data?.counts.disabled} active={disabled} onClick={()=>{setDisabled(true);setOffset(0)}}/>
      </div>
      <div className={styles.actions}><Field label={w.search} labelHidden>{props=><Input {...props} fieldSize="sm" type="search" value={search}
        placeholder={w.search} onChange={e=>{setSearch(e.target.value);setOffset(0)}}/>}</Field>{settingsButton}</div>
    </div>
    {attempts.isPending && <QueryLoading label={words.loading}/>}
    {data && data.coverage.reportingNodes===0 && !data.rows.length && <RoutingState
      title={data.coverage.partialNodes ? w.partial(data.coverage.partialNodes) : w.noCoverage} body={w.coverage(0,data.coverage.totalNodes)}/>}
    {data && data.coverage.reportingNodes>0 && !data.rows.length && <RoutingState title={search.trim() || disabled ? words.noHits : w.empty}
      body={!search.trim() && !disabled ? w.emptyBody : undefined}/>}
    {data && !!data.rows.length && <>
      <div className={styles.tableBox}><table className={styles.table}>
        <caption>{coverage}</caption>
        <thead><tr>{[w.user,w.last,w.node,w.engine,w.count,w.done].map(label=><th key={label} scope="col">{label}</th>)}<th aria-label={w.action}/></tr></thead>
        <tbody>{data.rows.map(row=><tr key={row.userId+':'+row.nodeId+':'+row.engine}>
          <td><Link className={styles.link} to={'/users/'+encodeURIComponent(row.userId)}>{row.username}</Link></td>
          <td><time dateTime={row.lastAttemptAt}>{new Date(row.lastAttemptAt).toLocaleString(locale)}</time></td>
          <td>{row.nodeName}</td><td>{row.engine}</td><td>{row.count}{row.thresholdReached && <small className={styles.muted}> · {w.reached}</small>}</td>
          <td>{w.outcomes[row.action]}{row.actionDetails && <div className={styles.muted}>
            <time dateTime={row.actionDetails.at}>{new Date(row.actionDetails.at).toLocaleString(locale)}</time> · {w.recordedThreshold(
              row.actionDetails.attempts,row.actionDetails.threshold,w.hours[row.actionDetails.windowHours])}
          </div>}</td>
          <td><Menu label={w.action+' · '+row.username} items={[{id:'disable',label:w.disable,icon:'ban',tone:'danger',
            ...(row.disabled?{disabledReason:w.already}:{}),onSelect:()=>{setError('');setChosen(row)}}]}/></td>
        </tr>)}</tbody></table></div>
      <div className={styles.toolbar}><span>{w.fromTo(offset+1,shown,data.total)}</span><div className={styles.actions}>
        <Button disabled={!offset} onClick={()=>setOffset(n=>Math.max(0,n-limit))}>{w.previous}</Button>
        <Button disabled={shown>=data.total} onClick={()=>setOffset(n=>n+limit)}>{w.next}</Button>
      </div></div>
    </>}
    {data && offset>0 && !data.rows.length && <div><Button onClick={()=>setOffset(0)}>{w.previous}</Button></div>}
    {chosen && <Confirm title={w.disableTitle(chosen.username)} labels={{confirm:w.disable,cancel:words.cancel}}
      state={{busy:disable.isPending,error}} onConfirm={()=>{setError('');disable.mutate(chosen.userId)}} onClose={()=>setChosen(null)}>{w.consequence}</Confirm>}
  </div>
}
