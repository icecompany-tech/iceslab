import { Fragment, useRef, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useDict, useLocale } from '@/lib/i18n'
import { isApiError } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { Button } from '@/ui/Button/Button'
import { Icon } from '@/ui/Icon/Icon'
import { Segmented } from '@/ui/Segmented/Segmented'
import { Chip } from '@/ui/Chip/Chip'
import { Dialog } from '@/ui/Dialog/Dialog'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import { registry, jobs, pause, change, states, type State, type Job } from './hooks/api'
import { dict } from './dict'
import s from './queues.module.css'

function useErrorText() {
  const d = useDict(dict)
  const { locale } = useLocale()
  return (err: unknown) => {
    if (isApiError(err)) {
      if (err.code === 'QUEUE_CHANGED') return d.stale
      if (err.code === 'QUEUE_UNAVAILABLE' || err.code === 'AUTH_UNAVAILABLE') return d.offlineBody
      if (err.status === 403) return d.denied
      if (err.status === 404) return d.missing
    }
    return failureText(err, locale)
  }
}
function ReadFailure({ error, retry }: { error: unknown; retry: () => void }) {
  const d = useDict(dict)
  const describe = useErrorText()
  const offline = isApiError(error) && (error.code === 'QUEUE_UNAVAILABLE' || error.code === 'AUTH_UNAVAILABLE')
  return <QueryFailed fullPage title={offline ? d.offline : d.failedRead} body={describe(error)} retryLabel={d.retry} onRetry={retry} />
}

function Registry() {
  const d = useDict(dict)
  const [filter, setFilter] = useState(0)
  const query = useQuery({ queryKey: ['queues'], queryFn: registry, retry: false, refetchInterval: 15000 })
  if (query.isError) return <ReadFailure error={query.error} retry={query.refetch} />
  if (!query.data) return <QueryLoading label={d.loading} />
  const all = query.data.queues
  const groups = [all, all.filter((q) => q.failed), all.filter((q) => q.paused)]
  return <div className={s.page}>
    <div className={s.bar}>{[d.all, d.failedFilter, d.paused].map((title, i) => <Chip key={title} label={title}
      active={filter === i} count={groups[i]?.length} dot={i === 1 ? 'danger' : i === 2 ? 'amber' : undefined} onClick={() => setFilter(i)} />)}
      <Link className={s.end} to="/queues/notifications">{d.names.notifications}</Link>
      <a href="/admin/queues">Bull-board</a>
    </div>
    <div className={s.box}><table className={s.registry}><thead><tr>
      {[d.queue, d.states.waiting, d.states.active, d.states.delayed, d.states.failed, d.day, d.status].map((label) => <th key={label}>{label}</th>)}
    </tr></thead><tbody>{groups[filter]?.map((q) => <tr key={q.name} className={q.failed ? s.fault : q.paused ? s.paused : ''}>
      <td><Link className={s.rowLink} to={'/queues/' + q.name}>{d.names[q.name]}</Link><small>{q.name} · {d.descriptions[q.name]}</small></td>
      <td>{q.waiting}</td><td>{q.active}</td><td>{q.delayed}</td><td className={q.failed ? s.danger : ''}>{q.failed}</td>
      <td title={q.completed24h === null ? d.unavailable : undefined}>{q.completed24h ?? '—'}</td><td>{q.paused ? d.paused : d.running}</td>
    </tr>)}</tbody></table>{!groups[filter]?.length && <p className={s.empty}>{d.noQueues}</p>}</div>
  </div>
}

type Action = { kind: 'pause' | 'resume' } | { kind: 'retry' | 'clear'; refs: string[]; offset: number }
function Detail({ name }: { name: string }) {
  const d = useDict(dict)
  const { locale } = useLocale()
  const describe = useErrorText()
  const cache = useQueryClient()
  const [state, setState] = useState<State>('failed')
  const [offset, setOffset] = useState(0)
  const [open, setOpen] = useState('')
  const [confirmation, setConfirmation] = useState<Extract<Action, { refs: string[] }> | null>(null)
  const [message, setMessage] = useState('')
  const opener = useRef<HTMLElement | null>(null)
  const dismiss = () => {
    setConfirmation(null)
    requestAnimationFrame(() => opener.current?.focus({ preventScroll: true }))
  }
  const query = useQuery({ queryKey: ['queues', name, state, offset], queryFn: () => jobs(name, state, offset), retry: false, refetchInterval: confirmation ? false : 15000 })
  const mutation = useMutation({
    mutationFn: async (action: Action) => {
      if ('refs' in action) return change(name, action.kind, action.refs, action.offset)
      await pause(name, action.kind === 'pause')
      return null
    },
    onMutate: () => setMessage(''),
    onSuccess: (result) => { setMessage(result ? d.affected + ' ' + result.affected + ' / ' + result.requested : ''); setOpen('') },
    onError: (err) => setMessage(describe(err)),
    onSettled: async () => { setConfirmation(null); await cache.invalidateQueries({ queryKey: ['queues'] }) },
  })
  const date = (value: number | null) => value === null ? '—' : new Date(value).toLocaleString(locale)
  const back = <Link className={s.back} aria-label={d.back} title={d.back} to="/queues"><Icon name="chevronLeft" /></Link>
  if (query.isError) return <div className={s.page}>{back}<ReadFailure error={query.error} retry={query.refetch} /></div>
  if (!query.data) return <QueryLoading label={d.loading} />
  const { queue, rows, pageSize } = query.data
  const readOnly = name === 'notifications' || queue.name === 'notifications'
  const failed = state === 'failed'
  const busy = mutation.isPending
  const batch = (kind: 'retry' | 'clear', selected: Job[]) => {
    const action = { kind, refs: selected.map((job) => job.ref), offset }
    if (kind === 'clear') {
      opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null
      setConfirmation(action)
    } else mutation.mutate(action)
  }
  const selectState = (next: State) => { setState(next); setOffset(0); setOpen(''); setMessage('') }
  return <div className={s.page}>
    <div className={s.bar}>{back}<h1>{d.names[queue.name]}</h1><code>{name}</code>
      {!readOnly && <div className={s.actions}><Button variant="danger" size="md" disabled={busy || !failed || !rows.length} onClick={() => batch('clear', rows)}>{d.clear}</Button>
      <Button size="md" disabled={busy} onClick={() => mutation.mutate({ kind: queue.paused ? 'resume' : 'pause' })}>{queue.paused ? d.resume : d.pause}</Button>
      <Button size="md" variant="primary" disabled={busy || !failed || !rows.length} onClick={() => batch('retry', rows)}>{d.retryFailed}{queue.failed > pageSize && failed ? ' (' + rows.length + ')' : ''}</Button></div>}
    </div>
    {readOnly && <p className={s.notice}>{d.descriptions.notifications}</p>}
    {queue.paused && <p className={s.notice}>{d.pausedNote}</p>}
    {message && <p role="status" className={s.notice}>{message}</p>}
    <div className={s.tabs}><Segmented label={d.status} options={states.map((value) => ({ value, label: d.states[value] + '  ' + queue[value] }))} value={state} onChange={selectState} /></div>
    {!rows.length ? <div className={s.empty}>{failed ? d.noFailed : d.empty}</div> :
      <div className={s.box}><table><thead><tr>{[d.task, d.op, d.attempts, d.when, ...(failed ? [d.reason] : [])].map((label) => <th key={label}>{label}</th>)}</tr></thead>
        <tbody>{rows.map((job) => <Fragment key={job.ref}><tr>
          <td><button className={s.job} aria-expanded={open === job.ref} onClick={() => setOpen(open === job.ref ? '' : job.ref)}>#{job.id}</button></td>
          <td>{Object.hasOwn(d.operations, job.operation) ? d.operations[job.operation as keyof typeof d.operations] : job.operation}</td>
          <td>{job.attempts} / {job.maxAttempts}</td><td>{date(job.finishedAt ?? job.startedAt ?? job.createdAt)}</td>
          {failed && <td className={s.danger}>{d.reasons[job.reason ?? 'failed']}</td>}
        </tr>{open === job.ref && <tr><td colSpan={failed ? 5 : 4}><div className={s.detail}>
          <div><small>{d.data}</small><pre>{JSON.stringify({ operation: job.operation, ...(job.target && { target: job.target }), attemptsMade: job.attempts, maxAttempts: job.maxAttempts }, null, 2)}</pre></div>
          {failed && <div><small>{d.lastError}</small><pre className={s.danger}>{d.reasons[job.reason ?? 'failed']}</pre></div>}
          <footer><span>{d.created} {date(job.createdAt)} · {d.started} {date(job.startedAt)}{job.finishedAt !== null && ' · ' + d.finished + ' ' + date(job.finishedAt)}</span>
          {failed && !readOnly && <div className={s.actions}><Button variant="danger" disabled={busy} onClick={() => batch('clear', [job])}>{d.remove}</Button>
            <Button variant="primary" disabled={busy} onClick={() => batch('retry', [job])}>{d.retry}</Button></div>}</footer>
        </div></td></tr>}</Fragment>)}</tbody></table></div>}
    {(offset > 0 || queue[state] > pageSize) && <div className={s.bar}><Button disabled={!offset || busy} onClick={() => { setOffset(offset - pageSize); setOpen('') }}>{d.prev}</Button>
      <span>{offset + (rows.length ? 1 : 0)}–{offset + rows.length} / {queue[state]}</span>
      <Button disabled={offset + pageSize >= queue[state] || busy} onClick={() => { setOffset(offset + pageSize); setOpen('') }}>{d.next}</Button></div>}
    {!readOnly && confirmation && <Dialog title={d.clearTitle} closeLabel={d.cancel} onClose={() => { if (!busy) dismiss() }}
      footer={<><Button disabled={busy} onClick={dismiss}>{d.cancel}</Button>
      <Button variant="danger" disabled={busy} onClick={() => mutation.mutate(confirmation)}>{d.clear} ({confirmation.refs.length})</Button></>}>
      <p>{d.names[queue.name]} · {d.selected} {confirmation.refs.length}. {d.clearNote}{queue.name === 'node-users' && ' ' + d.nodeClearNote}</p></Dialog>}
  </div>
}
export default function Queues() {
  const { name } = useParams()
  return name ? <Detail name={name} key={name} /> : <Registry />
}
