import { useMemo, useState } from 'react'
import type { Node } from '@/lib/old/nodes'
import type { CreateHostInput, BulkHostPlan } from '@/lib/old/hosts'
import type { Profile } from '@/lib/old/profiles'
import { useCreateBulkHosts, usePreviewBulkHosts } from '@/contours/hosts/hooks/useHosts'
import { DICT } from '@/contours/hosts/dict'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import styles from '@/contours/hosts/components/hosts.module.css'

interface BulkRow {
  profileId: string
  nodeId: string
  port: string
  remark: string
}

const emptyRow = (): BulkRow => ({ profileId: '', nodeId: '', port: '', remark: '' })

function errorCode(error: unknown): string | null {
  if (!error || typeof error !== 'object') return null
  const response = (error as { response?: unknown }).response
  if (!response || typeof response !== 'object') return null
  const data = (response as { data?: unknown }).data
  if (!data || typeof data !== 'object') return null
  return typeof (data as { code?: unknown }).code === 'string' ? (data as { code: string }).code : null
}

export function BulkHostDialog({ profiles, nodes, onClose }: { profiles: readonly Profile[]; nodes: readonly Node[]; onClose: () => void }) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const [rows, setRows] = useState<BulkRow[]>([emptyRow()])
  const [range, setRange] = useState({ start: '10000', end: '59999' })
  const [plan, setPlan] = useState<BulkHostPlan | null>(null)
  const [created, setCreated] = useState<number | null>(null)
  const preview = usePreviewBulkHosts()
  const create = useCreateBulkHosts()
  const profileById = useMemo(() => new Map(profiles.map((profile) => [profile.id, profile])), [profiles])
  const nodeById = useMemo(() => new Map(nodes.map((node) => [node.id, node])), [nodes])
  const items: CreateHostInput[] = rows.map((row) => ({
    profileId: row.profileId || undefined,
    nodeId: row.nodeId || undefined,
    ...(row.port.trim() ? { port: Number(row.port) } : {}),
    ...(row.remark.trim() ? { remark: row.remark.trim() } : {}),
  }))
  const portRange = { start: Number(range.start), end: Number(range.end) }
  const valid = rows.length > 0 && rows.every((row) => row.profileId && row.nodeId && (!row.port || /^\d+$/.test(row.port))) && portRange.start >= 1024 && portRange.end <= 65535 && portRange.start <= portRange.end
  const busy = preview.isPending || create.isPending
  const resetPlan = (next: BulkRow[]) => {
    setRows(next)
    setPlan(null)
    setCreated(null)
  }
  const runPreview = () => {
    if (!valid) return
    preview.mutate({ items, portRange }, { onSuccess: (next) => { setPlan(next); setCreated(null) }, onError: () => setPlan(null) })
  }
  const runCreate = () => {
    if (!plan || busy) return
    create.mutate({ items, planHash: plan.planHash, portRange }, { onSuccess: (result) => setCreated(result.items.length), onError: (error) => { if (errorCode(error) === 'BULK_PLAN_CHANGED') setPlan(null) } })
  }
  const code = errorCode(preview.error ?? create.error)
  return (
    <Dialog size="window" title={words.bulkTitle} closeLabel={words.close} onClose={() => { if (!busy) onClose() }} footer={<div className={styles.bulkActions}>
      <Button onClick={onClose} disabled={busy}>{words.cancel}</Button>
      <Button onClick={runPreview} disabled={!valid || busy}>{words.bulkPreview}</Button>
      <Button variant="primary" onClick={runCreate} disabled={!plan || busy || created !== null}>{words.bulkApply}</Button>
    </div>}>
      <div className={styles.bulkGrid}>
        {(profiles.length === 0 || nodes.length === 0) && <p className={styles.note}>{words.bulkNoOptions}</p>}
        {rows.map((row, index) => (
          <div className={styles.bulkRow} key={index}>
            <label>{words.bulkProfile}<select value={row.profileId} onChange={(event) => resetPlan(rows.map((item, i) => i === index ? { ...item, profileId: event.target.value } : item))}>
              <option value="">—</option>{profiles.map((profile) => <option key={profile.id} value={profile.id}>{profile.name}</option>)}
            </select></label>
            <label>{words.bulkNode}<select value={row.nodeId} onChange={(event) => resetPlan(rows.map((item, i) => i === index ? { ...item, nodeId: event.target.value } : item))}>
              <option value="">—</option>{nodes.map((node) => <option key={node.id} value={node.id}>{node.name} · {node.address}</option>)}
            </select></label>
            <label>{words.bulkPort}<input inputMode="numeric" value={row.port} onChange={(event) => resetPlan(rows.map((item, i) => i === index ? { ...item, port: event.target.value } : item))} /></label>
            <label>{words.bulkRemark}<input value={row.remark} onChange={(event) => resetPlan(rows.map((item, i) => i === index ? { ...item, remark: event.target.value } : item))} /></label>
            <Button onClick={() => resetPlan(rows.filter((_, i) => i !== index))} disabled={rows.length === 1 || busy}>{words.close}</Button>
          </div>
        ))}
        <Button onClick={() => resetPlan([...rows, emptyRow()])} disabled={rows.length >= 64 || busy}>{words.bulkAdd}</Button>
        <fieldset className={styles.bulkRange}><legend>{words.bulkRange}</legend>
          <label>≥ <input inputMode="numeric" value={range.start} onChange={(event) => { setRange((old) => ({ ...old, start: event.target.value })); setPlan(null) }} /></label>
          <label>≤ <input inputMode="numeric" value={range.end} onChange={(event) => { setRange((old) => ({ ...old, end: event.target.value })); setPlan(null) }} /></label>
        </fieldset>
        {plan && <div className={styles.bulkPlan} role="status">
          <strong>{words.bulkAssigned(plan.items.length)}</strong>
          {plan.items.map((item) => <div key={item.index}>{item.index + 1}. {profileById.get(item.profileId)?.name ?? item.profileId} → {nodeById.get(item.nodeId)?.name ?? item.nodeId}: <b>{item.port}</b>/{item.transport}{item.willCreateBinding ? ' · новый inbound' : ''}</div>)}
          {plan.conflicts.map((conflict) => <div className={styles.bulkConflict} key={`${conflict.index}:${conflict.code}`}>{words.bulkConflict(conflict.index, conflict.message ?? conflict.code)}</div>)}
        </div>}
        {created !== null && <p className={styles.bulkResult} role="status">{words.bulkCreated(created)}</p>}
        {(preview.isError || create.isError) && <p className={styles.danger} role="alert">{code === 'BULK_PLAN_CHANGED' ? words.bulkPlanChanged : failureText(preview.error ?? create.error, locale)}</p>}
      </div>
    </Dialog>
  )
}
