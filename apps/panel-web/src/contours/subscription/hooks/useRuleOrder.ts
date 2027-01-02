import { useQueryClient } from '@tanstack/react-query'
import { useRef, useState, type DragEvent } from 'react'
import { DICT } from '@/contours/subscription/dict'
import { useDict, useLocale } from '@/lib/i18n'
import { isApiError, NO_ANSWER } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { isRecord } from '@/lib/net/parse'
import { listSrrRules, reorderSrrRules, type SrrRule } from '@/lib/old/srr'

type Snapshot = { id: string; expectedIds: string[]; boundary: number }
type Placement = { id: string; after: boolean }

function oldOrderRoute(error: unknown) {
  if (!isApiError(error)) return false
  if (error.status === 404 || error.status === 405) return true
  // Older Fastify routes can interpret "reorder" as the UUID of one rule.
  return error.status === 400 && error.code === 'VALIDATION_ERROR' && isRecord(error.body) &&
    Array.isArray(error.body.issues) && error.body.issues.some(issue => isRecord(issue) &&
      Array.isArray(issue.path) && issue.path[0] === 'id')
}

export function useRuleOrder(rules: readonly SrrRule[], unfiltered: boolean) {
  const client = useQueryClient()
  const words = useDict(DICT)
  const { locale } = useLocale()
  const [drag, setDrag] = useState<Snapshot | null>(null)
  const [over, setOver] = useState<Placement | null>(null)
  const [busy, setBusy] = useState(false)
  const locked = useRef(false)
  const [unsupported, setUnsupported] = useState(false)
  const [message, setMessage] = useState('')
  let boundary = rules.length
  while (boundary > 0 && ['.*', '^.*$'].includes(rules[boundary - 1]!.uaPattern)) boundary--
  const available = unfiltered && !unsupported && boundary > 1

  const end = () => { setDrag(null); setOver(null) }
  const snapshot = (id: string) => ({ id, expectedIds: rules.map(rule => rule.id), boundary })
  async function move(source: Snapshot, target: Placement) {
    end()
    if (!available || locked.current || source.id === target.id) return
    const ids = source.expectedIds.filter(id => id !== source.id)
    const index = ids.indexOf(target.id)
    if (index < 0) return
    const destination = index + Number(target.after)
    if (destination >= source.boundary) return
    ids.splice(destination, 0, source.id)
    if (ids.every((id, i) => id === source.expectedIds[i])) return
    locked.current = true
    setBusy(true)
    setMessage('')
    let failure: unknown
    try {
      await reorderSrrRules(source.expectedIds, ids)
    } catch (error) {
      failure = error
    }
    try {
      if (oldOrderRoute(failure)) {
        setUnsupported(true)
        setMessage(words.ruleOrderOld)
        return
      }
      const queryKey = ['srr']
      await client.cancelQueries({ queryKey })
      const latest = await client.fetchQuery({ queryKey, queryFn: listSrrRules, staleTime: 0, retry: false })
      const matches = latest.rules.length === ids.length &&
        [...latest.rules].sort((a, b) => a.priority - b.priority).every((rule, i) => rule.id === ids[i])
      if (isApiError(failure) && failure.code === 'SRR_ORDER_CONFLICT') setMessage(words.ruleOrderConflict)
      else if (isApiError(failure) && failure.code === 'SRR_FALLBACK_LAST') setMessage(words.ruleFallbackLast)
      else if (failure && !(isApiError(failure) && failure.status === NO_ANSWER && matches)) setMessage(failureText(failure, locale))
      else setMessage(matches ? words.ruleOrderSaved : words.ruleOrderConflict)
    } catch {
      setMessage(words.ruleOrderUnverified)
    } finally {
      locked.current = false
      setBusy(false)
    }
  }

  function start(event: DragEvent<HTMLButtonElement>, id: string) {
    if (!available || locked.current) { event.preventDefault(); return }
    event.dataTransfer.effectAllowed = 'move'
    event.dataTransfer.setData('text/plain', id)
    const row = event.currentTarget.closest('tr')
    if (row) event.dataTransfer.setDragImage(row, 20, 16)
    setDrag(snapshot(id))
    setMessage('')
  }
  function target(event: DragEvent<HTMLTableRowElement>, id: string): Placement {
    const box = event.currentTarget.getBoundingClientRect()
    return { id, after: event.clientY > box.top + box.height / 2 }
  }
  return {
    available, boundary, busy, message, drag, over, end, start,
    preview: {
      onDragOver(event: DragEvent<HTMLTableRowElement>) {
        event.preventDefault()
        event.dataTransfer.dropEffect = 'move'
      },
      onDrop(event: DragEvent<HTMLTableRowElement>) {
        event.preventDefault()
        if (drag && over) void move(drag, over)
      },
    },
    step(id: string, index: number, delta: -1 | 1) {
      const adjacent = index + delta < boundary ? rules[index + delta] : undefined
      if (adjacent) void move(snapshot(id), { id: adjacent.id, after: delta > 0 })
    },
    row(id: string, index: number) {
      return {
        onDragOver(event: DragEvent<HTMLTableRowElement>) {
          const placement = target(event, id)
          if (!drag || !available || index > boundary || (index === boundary && placement.after)) return
          event.preventDefault()
          event.dataTransfer.dropEffect = 'move'
          setOver(placement)
        },
        onDrop(event: DragEvent<HTMLTableRowElement>) {
          if (!drag || !available) return
          event.preventDefault()
          void move(drag, target(event, id))
        },
      }
    },
  }
}
