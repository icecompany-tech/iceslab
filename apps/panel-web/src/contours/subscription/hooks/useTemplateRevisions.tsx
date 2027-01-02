import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import styles from '@/contours/subscription/components/subscription.module.css'
import view from '@/contours/subscription/components/templates.module.css'
import { DICT } from '@/contours/subscription/dict'
import { REVISION_WORDS } from '@/contours/subscription/templateRevisionDict'
import { fmtDateTime } from '@/lib/format'
import { plural, useDict, useLocale } from '@/lib/i18n'
import { isApiError, NO_ANSWER, shouldRetryQuery } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { isNotImplemented, listTemplateRevisions, readTemplateRevisionDiff, restoreTemplateRevision, type SubscriptionTemplate, type TemplateRevisionDiff } from '@/lib/old/subscriptionTemplates'
import { Button } from '@/ui/Button/Button'
import { Diff } from '@/ui/CodeArea/Diff'
import { Confirm } from '@/ui/Dialog/Confirm'
import { QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { useToast } from '@/ui/Toast/useToast'

export function useTemplateRevisions(id: string | undefined, dirty: boolean, locked: boolean, onRestored: (template: SubscriptionTemplate) => void) {
  const client = useQueryClient()
  const toast = useToast()
  const words = useDict(REVISION_WORDS)
  const { cancel, retry } = useDict(DICT)
  const { locale } = useLocale()
  const [target, setTarget] = useState<number | null>(null)
  const [ask, setAsk] = useState<TemplateRevisionDiff | null>(null)
  const [notice, setNotice] = useState('')
  const compareHeading = useRef<HTMLHeadingElement>(null)
  const origin = useRef<HTMLButtonElement>(null)
  const confirmButton = useRef<HTMLDivElement>(null)
  const listKey = ['template-revisions', id]
  const diffKey = ['template-revision-diff', id]
  const retryHistory = (count: number, error: Error) => count < 1 && !isNotImplemented(error) && shouldRetryQuery(count, error)
  const list = useInfiniteQuery({
    queryKey: listKey,
    queryFn: ({ pageParam }) => listTemplateRevisions(id!, pageParam),
    enabled: id !== undefined,
    initialPageParam: undefined as number | undefined,
    getNextPageParam: page => page.nextBefore ?? undefined,
    retry: retryHistory,
  })
  const head = list.data?.pages[0]?.currentRevision
  const comparison = useQuery({
    queryKey: [...diffKey, target, head],
    queryFn: async () => {
      const result = await readTemplateRevisionDiff(id!, target!)
      if (head !== result.currentRevision) void list.refetch()
      return result
    },
    enabled: id !== undefined && target !== null,
    retry: retryHistory,
  })
  const restore = useMutation({
    mutationFn: (snapshot: TemplateRevisionDiff) => restoreTemplateRevision(id!, snapshot.targetRevision, snapshot.currentRevision),
  })
  useEffect(() => {
    if (target !== null) compareHeading.current?.focus()
  }, [target])

  const closeDiff = () => {
    setTarget(null)
    setNotice('')
    requestAnimationFrame(() => origin.current?.focus())
  }
  const refresh = () => {
    void client.invalidateQueries({ queryKey: listKey })
    void client.invalidateQueries({ queryKey: diffKey })
  }
  const closeAsk = () => {
    if (restore.isPending) return
    setAsk(null)
    requestAnimationFrame(() => confirmButton.current?.querySelector('button')?.focus({ preventScroll: true }))
  }
  const confirm = async () => {
    if (!ask || restore.isPending || locked) return
    try {
      const result = await restore.mutateAsync(ask)
      setAsk(null)
      closeDiff()
      onRestored({ ...result.template, currentRevision: result.currentRevision })
      refresh()
      void client.invalidateQueries({ queryKey: ['subscription-templates'] })
      toast.show(words.restored)
    } catch (error) {
      if (isApiError(error) && (error.code === 'TEMPLATE_REVISION_CONFLICT' || error.status === NO_ANSWER)) {
        setNotice(error.status === NO_ANSWER ? words.unknown : words.conflict)
        closeAsk()
        refresh()
      }
    }
  }
  const record = comparison.data
  const current = head ?? record?.currentRevision
  const canRestore = record && current === record.currentRevision && record.currentRevision !== record.targetRevision &&
    !comparison.isFetching && !comparison.isError && !list.isFetching && !list.isError && !locked && !restore.isPending
  const rows = list.data?.pages.flatMap(page => page.revisions) ?? []
  const selected = rows.find(row => row.revision === target)
  const selectedAt = selected && fmtDateTime(selected.createdAt, locale)
  const rail = id && (
    <section className={view.card}>
      <h2 className={view.cardTitle}>{words.title}</h2>
      {list.isPending && <QueryLoading label={words.loading} />}
      {list.isError && (isNotImplemented(list.error) ? <p className={styles.note}>{words.unavailable}</p> :
        <QueryFailedLine retryLabel={retry} onRetry={() => void (list.isFetchNextPageError ? list.fetchNextPage() : list.refetch())}>{words.listFailed}</QueryFailedLine>)}
      {list.isSuccess && rows.length === 0 && <p className={styles.note}>{words.empty}</p>}
      {rows.map(row => (
        <div className={view.revisionRow} data-selected={row.revision === target} key={row.revision}>
          <span title={words.source[row.kind] + (row.restoredFrom !== null ? ' · ' + words.number(row.restoredFrom) : '')}>
            {fmtDateTime(row.createdAt, locale)}{row.actor && ', ' + row.actor.name}
            {row.restoredFrom !== null && <small className={styles.note}>{words.source[row.kind]} · {words.number(row.restoredFrom)}</small>}
          </span>
          {row.revision === current ? <small className={styles.note}>{words.current}</small> :
            <button className={view.textAction} aria-label={`${words.diff} · ${words.number(row.revision)}`} aria-pressed={row.revision === target} onClick={event => {
              origin.current = event.currentTarget
              setNotice('')
              setTarget(row.revision)
            }}>{row.revision === target ? words.selected : words.diff}</button>}
        </div>
      ))}
      {list.hasNextPage && !list.isFetchNextPageError && <Button loading={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>{words.older}</Button>}
    </section>
  )
  const preview = target !== null && (
    <section className={view.comparison}>
      <div className={view.codeHead}>
        <h2 className={styles.panelTitle} tabIndex={-1} ref={compareHeading}>{words.diff} · {selectedAt || words.number(target)}</h2>
        <Button onClick={closeDiff}>{words.back}</Button>
      </div>
      {notice && <p className={styles.amber} role="alert">{notice}</p>}
      {comparison.isPending ? <QueryLoading label={words.loading} /> : comparison.isError ? (
        isNotImplemented(comparison.error) ? <p className={styles.note}>{words.gone}</p> :
          <QueryFailedLine retryLabel={retry} onRetry={refresh}>{words.diffFailed}</QueryFailedLine>
      ) : record && <>
        {record.before.name !== record.after.name && <p className={styles.templateName}>{words.renamed(record.before.name, record.after.name)}</p>}
        {record.after.isBuiltIn && <p className={styles.note}>{words.builtin}</p>}
        {record.before.body === record.after.body ? <p className={styles.note}>{words.noChanges}</p> :
          <div className={styles.templateDiff} tabIndex={0} role="region" aria-label={words.diff}>
            <Diff from={record.before.body} to={record.after.body} label={words.diff} compact unchanged={count =>
              count ? count + ' ' + plural(locale,count,locale === 'ru' ? {one:'строка без изменений',few:'строки без изменений',many:'строк без изменений'} : {one:'unchanged line',many:'unchanged lines'}) : ''} />
          </div>}
        <div className={view.codeFoot} ref={confirmButton}>
          <span>{words.direction(record.currentRevision, record.targetRevision)}</span>
          <Button variant="primary" disabled={!canRestore} onClick={() => {
            if (!canRestore) return
            restore.reset()
            setAsk(record)
          }}>{words.restore}</Button>
        </div>
      </>}
    </section>
  )
  const dialog = ask && (
    <Confirm title={words.confirm(ask.targetRevision)} tone="warn" labels={{ confirm: words.restore, cancel }}
      onConfirm={() => void confirm()} onClose={closeAsk}
      state={{ busy: restore.isPending, error: restore.error ? (isNotImplemented(restore.error) ? words.gone : failureText(restore.error, locale)) : null }}>
      <p>{words.confirmBody}</p>
      {dirty && <p>{words.dirty}</p>}
    </Confirm>
  )
  return { rail, preview, dialog, restoring: restore.isPending, refresh }
}
