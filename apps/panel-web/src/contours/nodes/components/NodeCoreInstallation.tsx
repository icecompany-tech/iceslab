import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSession } from '@/lib/auth/session'
import { activeInstall, getOperation, getOperations, installError, installRequestId, operationsKey, startInstall, targetOf, type CoreInstallOperation } from '@/lib/domain/nodeCoreInstall'
import { isManagedAdapter, adapterName } from '@/lib/domain/coreCatalog'
import { fmtDateTime } from '@/lib/format'
import { useLocale } from '@/lib/i18n'
import { useNow } from '@/lib/clock'
import { isApiError, NO_ANSWER } from '@/lib/net/errors'
import type { Node } from '@/lib/old/nodes'
import { Button } from '@/ui/Button/Button'
import { CoreRecipeFields } from '@/ui/CoreRecipeFields'
import { Dialog } from '@/ui/Dialog/Dialog'
import { InstallTargetPicker } from './InstallTargetPicker'
import { forgetPending, pendingKey, readPending, rememberPending, syncInstallationSession, type InstallationReview } from './nodeCoreInstallationState'
import styles from './nodes.module.css'

const statusLabels = {
  queued: ['Ожидает запуска', 'Queued'], running: ['Выполняется', 'Running'], succeeded: ['Завершена', 'Succeeded'],
  failed: ['Ошибка установки', 'Installation failed'], interrupted: ['Прервана', 'Interrupted'],
} as const
function name(id: string) {
  if (isManagedAdapter(id)) return adapterName(id)
  return ({ naive: 'NaiveProxy', amneziawg: 'AmneziaWG', 'tproxy-server': 'Telegram WEB', hysteria: 'Hysteria 2' } as Record<string, string>)[id] ?? id
}
function Installation({ node, sessionId }: { node: Node; sessionId: string }) {
  const { locale } = useLocale()
  const ru = locale === 'ru'
  const now = useNow()
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [review, setReview] = useState<InstallationReview | null>(null)
  const [lost, setLost] = useState(false)
  const submitBusy = useRef(false)
  const opener = useRef<HTMLButtonElement | null>(null)
  const listKey = operationsKey(node.id)
  const intentKey = pendingKey(sessionId, node.id)
  const list = useQuery({ queryKey: listKey, queryFn: () => getOperations(node.id), retry: false, refetchInterval: 30000 })
  const entries = list.data?.operations ?? []
  const latest = entries.find(activeInstall) ?? entries[0]
  const detail = useQuery({
    queryKey: [...listKey, latest?.id], queryFn: () => getOperation(node.id, latest!.id), enabled: Boolean(latest && activeInstall(latest)),
    retry: false, refetchInterval: q => q.state.data && !activeInstall(q.state.data) ? false : 3000,
  })
  const op = latest && (detail.data?.id === latest.id ? detail.data : latest)
  const running = op && activeInstall(op)
  const terminal = detail.data && !activeInstall(detail.data) ? detail.data.id : null
  const pending = readPending(intentKey, now())
  // A stale terminal row may have a different id, but it cannot make us lose the
  // saved check. A different active id is still isolated and must not be mixed.
  const pendingMatchesCurrent = Boolean(pending && (!op || pending.requestId === op.id || !running))
  useEffect(() => {
    if (!terminal) return
    void client.invalidateQueries({ queryKey: operationsKey(node.id), exact: true })
    void client.invalidateQueries({ queryKey: ['node', node.id] })
    void client.invalidateQueries({ queryKey: ['fleet'] })
  }, [client, node.id, terminal])
  const dismiss = () => {
    setOpen(false)
    setReview(null)
    requestAnimationFrame(() => opener.current?.focus({ preventScroll: true }))
  }
  const submit = useMutation({
    mutationFn: (args: InstallationReview) => startInstall(node.id, args.requestId, args.target),
    onSuccess: result => {
      submitBusy.current = false
      setLost(false)
      forgetPending(intentKey, result.id)
      client.setQueryData([...listKey, result.id], result)
      client.setQueryData<{ operations: CoreInstallOperation[] }>(listKey, old => ({
        operations: [result, ...(old?.operations ?? []).filter(row => row.id !== result.id)],
      }))
      void list.refetch()
      dismiss()
    },
    onError: (error, variables) => {
      // A lost POST response is not proof that the ticket was not accepted.
      submitBusy.current = false
      if (isApiError(error) && (error.status === NO_ANSWER || error.status === 503)) {
        rememberPending(intentKey, { ...variables, mode: 'check' }, now())
        setLost(true)
      }
      void list.refetch()
    },
  })
  const check = useMutation({
    mutationFn: (args: InstallationReview) => getOperation(node.id, args.requestId),
    onSuccess: result => {
      const saved = readPending(intentKey, now())
      if (saved?.requestId !== result.id) return
      forgetPending(intentKey, result.id)
      client.setQueryData([...listKey, result.id], result)
      client.setQueryData<{ operations: CoreInstallOperation[] }>(listKey, old => ({
        operations: [result, ...(old?.operations ?? []).filter(row => row.id !== result.id)],
      }))
      setLost(false)
      setReview(null)
      setOpen(false)
      void list.refetch()
    },
  })
  const show = (button: HTMLButtonElement, selection?: InstallationReview) => {
    opener.current = button
    submitBusy.current = false
    setLost(false)
    setReview(selection ?? null)
    submit.reset()
    check.reset()
    setOpen(true)
  }
  const showCheck = (button: HTMLButtonElement, selection: InstallationReview) => {
    opener.current = button
    submit.reset()
    check.reset()
    setLost(true)
    setReview({ ...selection, mode: 'check' })
    setOpen(true)
  }
  if (!list.data && isApiError(list.error) && (list.error.status === 404 || list.error.status === 403)) return null
  const lastTarget = op && targetOf(op)
  const confirm = ru ? 'Установить на ноду' : 'Install on node'
  return <section className={styles.panel}>
    <div className={styles.installChoices}><h2 className={styles.panelTitle}>{ru ? 'Установка ядер' : 'Core installations'}</h2>
      <Button size="md" disabled={!list.data || (Boolean(running) && !pendingMatchesCurrent)} onClick={event => {
        if (pendingMatchesCurrent && pending) showCheck(event.currentTarget, pending)
        else show(event.currentTarget)
      }}>{ru ? 'Выбрать и установить' : 'Choose and install'}</Button></div>
    {list.data && node.cores && !node.cores.coreInstallations && <p className={styles.note}>
      {ru ? 'В последнем отчёте агента нет поддержки установки из панели. Проверьте версии агента и установщика на ноде.' :
        'The latest agent report does not advertise installation from the panel. Check the agent and installer versions on the node.'}
      {' '}<Button onClick={() => void client.invalidateQueries({ queryKey: ['node', node.id], exact: true })}>
        {ru ? 'Перечитать отчёт' : 'Reload agent report'}</Button></p>}
    {list.isError && <p role="alert">{installError(list.error, locale)} <Button onClick={() => void list.refetch()}>{ru ? 'Повторить чтение' : 'Retry lookup'}</Button></p>}
    {op && <div className={styles.installForm}>
      <p role="status"><b>{name(op.engine)} · {statusLabels[op.status][ru ? 0 : 1]}</b> · {fmtDateTime(op.updatedAt, locale)}</p>
      {op.status === 'queued' && op.confirmedByAgent === false && <small>{ru ? 'Запрос сохранён в панели. Ожидаем подтверждение агента.' : 'The panel saved the request. Waiting for agent acknowledgement.'}</small>}
      {op.release && <small>{ru ? 'Запрошенный релиз' : 'Requested release'} · <code>{op.release}</code></small>}
      {op.recipe && <details><summary>{ru ? 'Запрошенные компоненты' : 'Requested components'}</summary><CoreRecipeFields recipe={op.recipe} /></details>}
      {op.version ? <span>{ru ? 'Агент сообщил версию' : 'Agent-reported version'} · <code>{op.version}</code></span>
        : op.status === 'succeeded' && <span>{ru ? 'Агент не сообщил версию.' : 'The agent did not report a version.'}</span>}
      {op.toolsVersion && <span>{ru ? 'Агент сообщил версию утилит' : 'Agent-reported tools version'} · <code>{op.toolsVersion}</code></span>}
      {op.code && <span role="alert">{installError(op.code, locale)}</span>}
      {op.agentReachable === false && <span>{ru ? 'Нет связи с агентом. Показано последнее известное состояние.' : 'Agent unreachable. Showing the last known state.'}</span>}
      {detail.isError && <p role="alert">{installError(detail.error, locale)}</p>}
      <div className={styles.installChoices}>
        {running && <Button onClick={() => void detail.refetch()}>{ru ? 'Проверить состояние' : 'Check status'}</Button>}
        {pendingMatchesCurrent && pending &&
          <Button onClick={event => showCheck(event.currentTarget, pending)}>
            {ru ? 'Проверить сохранённый запрос' : 'Check saved request'}</Button>}
        {lastTarget && ((op.status === 'failed' || op.status === 'interrupted') || (running && op.agentReachable === false)) &&
          (!pendingMatchesCurrent || !pending) &&
          <Button onClick={event => show(event.currentTarget, { target: lastTarget, requestId: running ? op.id : installRequestId() })}>
            {running ? (ru ? 'Повторить отправку' : 'Resend request') : (ru ? 'Повторить установку' : 'Retry installation')}</Button>}
      </div>
    </div>}
    {open && <Dialog size="window" title={review ? (ru ? 'Подтвердить установку' : 'Confirm installation') : (ru ? 'Установка на ноду' : 'Install on node')}
      closeLabel={ru ? 'Закрыть' : 'Close'} onClose={() => { if (!submit.isPending) dismiss() }}
      footer={<><Button disabled={submit.isPending} onClick={dismiss}>{ru ? 'Отмена' : 'Cancel'}</Button>
        {review && <Button disabled={submit.isPending} onClick={() => { submit.reset(); setReview(null) }}>{ru ? 'Изменить выбор' : 'Change selection'}</Button>}
        {review?.mode !== 'check' && review && <Button variant="warn" loading={submit.isPending} onClick={() => {
          if (submitBusy.current || submit.isPending) return
          submitBusy.current = true
          submit.mutate(review)
        }}>{confirm}</Button>}</>}>
      <div className={styles.installForm}><p><b>{node.name}</b> · {node.cores?.arch ?? (ru ? 'архитектура неизвестна' : 'architecture unknown')}</p>
        {lost && <p role="alert" className={styles.danger}>{ru ? 'Ответ на запрос потерян. Состояние установки неизвестно, повтор не выполнялся. Перечитайте список и повторяйте только явно с сохранённым запросом.' : 'The installation response was lost. Its state is unknown and no retry was sent. Reload the list and retry only explicitly with the saved request.'}</p>}
        {review?.mode === 'check' && <Button loading={check.isPending} onClick={() => check.mutate(review)}>
          {ru ? 'Проверить сохранённый запрос' : 'Check saved request'}</Button>}
        {check.isError && <p role="alert" className={styles.danger}>{installError(check.error, locale)}{' '}
          <small>{ru ? 'Идентификатор сохранён. Повторите проверку явно или отправьте тот же запрос после проверки 404.' : 'The identifier is retained. Check it explicitly again or resend the same request only after a 404 check.'}</small></p>}
        <div hidden={Boolean(review)}><InstallTargetPicker nodeId={node.id} arch={node.cores?.arch}
          review={target => { setLost(false); setReview({ target, requestId: installRequestId(), mode: 'submit' }) }} /></div>
        {review && <>
          <strong>{name(review.target.engine)}</strong>
          {review.target.recipe ? <CoreRecipeFields recipe={review.target.recipe} /> : <code>{review.target.release}</code>}
          {review.target.engine === 'tproxy-server'
            ? <p>{ru ? 'Комплект установится на ноду. Домен и TLS настраиваются отдельно.' : 'The kit will be installed on the node. Configure the domain and TLS separately.'}</p>
            : <p>{ru ? 'Агент ноды перезапустится. Соединения других ядер этой ноды тоже могут кратковременно прерваться.' :
                'The node agent will restart. Connections served by other cores on this node may also be interrupted briefly.'}</p>}
          {submit.isError && <p role="alert" className={styles.danger}>{installError(submit.error, locale)}</p>}
        </>}
      </div>
    </Dialog>}
  </section>
}

export function NodeCoreInstallation({ node }: { node: Node }) {
  const session = useSession()
  useEffect(() => { syncInstallationSession(session.data) }, [session.data])
  return session.data?.role === 'admin' ? <Installation key={`${session.data.id}:${node.id}`} node={node} sessionId={session.data.id} /> : null
}
