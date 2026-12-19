import { useEffect, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useSession } from '@/lib/auth/session'
import { activeInstall, getOperation, getOperations, installError, installRequestId, operationsKey, startInstall, targetOf, type CoreInstallOperation, type InstallTarget } from '@/lib/domain/nodeCoreInstall'
import { isManagedAdapter, adapterName } from '@/lib/domain/coreCatalog'
import { fmtDateTime } from '@/lib/format'
import { useLocale } from '@/lib/i18n'
import { isApiError } from '@/lib/net/errors'
import type { Node } from '@/lib/old/nodes'
import { Button } from '@/ui/Button/Button'
import { CoreRecipeFields } from '@/ui/CoreRecipeFields'
import { Dialog } from '@/ui/Dialog/Dialog'
import { InstallTargetPicker } from './InstallTargetPicker'
import styles from './nodes.module.css'

const statusLabels = {
  queued: ['Ожидает запуска', 'Queued'], running: ['Выполняется', 'Running'], succeeded: ['Завершена', 'Succeeded'],
  failed: ['Ошибка установки', 'Installation failed'], interrupted: ['Прервана', 'Interrupted'],
} as const
function name(id: string) {
  if (isManagedAdapter(id)) return adapterName(id)
  return ({ naive: 'NaiveProxy', amneziawg: 'AmneziaWG', 'tproxy-server': 'Telegram WEB', hysteria: 'Hysteria 2' } as Record<string, string>)[id] ?? id
}
type Review = { target: InstallTarget; requestId: string }

function Installation({ node }: { node: Node }) {
  const { locale } = useLocale()
  const ru = locale === 'ru'
  const client = useQueryClient()
  const [open, setOpen] = useState(false)
  const [review, setReview] = useState<Review | null>(null)
  const opener = useRef<HTMLButtonElement | null>(null)
  const listKey = operationsKey(node.id)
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
    mutationFn: (args: Review) => startInstall(node.id, args.requestId, args.target),
    onSuccess: result => {
      client.setQueryData([...listKey, result.id], result)
      client.setQueryData<{ operations: CoreInstallOperation[] }>(listKey, old => ({
        operations: [result, ...(old?.operations ?? []).filter(row => row.id !== result.id)],
      }))
      void list.refetch()
      dismiss()
    },
    onError: () => { void list.refetch() },
  })
  const show = (button: HTMLButtonElement, selection?: Review) => {
    opener.current = button
    setReview(selection ?? null)
    submit.reset()
    setOpen(true)
  }
  if (!list.data && isApiError(list.error) && (list.error.status === 404 || list.error.status === 403)) return null
  const lastTarget = op && targetOf(op)
  const confirm = ru ? 'Установить на ноду' : 'Install on node'
  return <section className={styles.panel}>
    <div className={styles.installChoices}><h2 className={styles.panelTitle}>{ru ? 'Установка ядер' : 'Core installations'}</h2>
      <Button size="md" disabled={!list.data || Boolean(running)} onClick={event => show(event.currentTarget)}>{ru ? 'Выбрать и установить' : 'Choose and install'}</Button></div>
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
        {lastTarget && ((op.status === 'failed' || op.status === 'interrupted') || (running && op.agentReachable === false)) &&
          <Button onClick={event => show(event.currentTarget, { target: lastTarget, requestId: running ? op.id : installRequestId() })}>
            {running ? (ru ? 'Повторить отправку' : 'Resend request') : (ru ? 'Повторить установку' : 'Retry installation')}</Button>}
      </div>
    </div>}
    {open && <Dialog size="window" title={review ? (ru ? 'Подтвердить установку' : 'Confirm installation') : (ru ? 'Установка на ноду' : 'Install on node')}
      closeLabel={ru ? 'Закрыть' : 'Close'} onClose={() => { if (!submit.isPending) dismiss() }}
      footer={<><Button disabled={submit.isPending} onClick={dismiss}>{ru ? 'Отмена' : 'Cancel'}</Button>
        {review && <Button disabled={submit.isPending} onClick={() => { submit.reset(); setReview(null) }}>{ru ? 'Изменить выбор' : 'Change selection'}</Button>}
        {review && <Button variant="warn" loading={submit.isPending} onClick={() => submit.mutate(review)}>{confirm}</Button>}</>}>
      <div className={styles.installForm}><p><b>{node.name}</b> · {node.cores?.arch ?? (ru ? 'архитектура неизвестна' : 'architecture unknown')}</p>
        <div hidden={Boolean(review)}><InstallTargetPicker nodeId={node.id} arch={node.cores?.arch}
          review={target => setReview({ target, requestId: installRequestId() })} /></div>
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
  return session.data?.role === 'admin' ? <Installation key={node.id} node={node} /> : null
}
