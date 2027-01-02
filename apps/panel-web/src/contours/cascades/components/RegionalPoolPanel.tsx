import { useMemo, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import styles from '@/contours/cascades/components/cascades.module.css'
import type { Cascade } from '@/lib/old/cascades'
import type { Node } from '@/lib/old/nodes'
import { changeRegionalPool, isRegionalPoolConflict, type RegionalPoolPreview } from '@/lib/old/regionalPool'
import { listCascades } from '@/lib/old/cascades'
import { listAllNodes } from '@/lib/old/nodes'
import { failureText } from '@/lib/net/messages'
import { useLocale } from '@/lib/i18n'
import { Button } from '@/ui/Button/Button'
import { Confirm } from '@/ui/Dialog/Confirm'

interface Props {
  cascade: Cascade
  nodes: readonly Node[]
  editable: boolean
}
type Action = 'add' | 'remove'
type FrozenRequest = { fingerprint: string; action: Action; directionId: string; regionId: string; nodeId: string }

const nodeName = (nodes: readonly Node[], id: string) => nodes.find((node) => node.id.toLowerCase() === id.toLowerCase())?.name ?? id

export default function RegionalPoolPanel({ cascade, nodes, editable }: Props) {
  const { locale } = useLocale()
  const t = (ru: string, en: string) => locale === 'ru' ? ru : en
  const queryClient = useQueryClient()
  const [directionChoice, setDirectionChoice] = useState(cascade.directions[0]?.id ?? '')
  const [regionChoice, setRegionChoice] = useState('')
  const [action, setAction] = useState<Action>('add')
  const [nodeChoice, setNodeChoice] = useState('')
  const [preview, setPreview] = useState<RegionalPoolPreview | null>(null)
  const [frozenFingerprint, setFrozenFingerprint] = useState('')
  const [pending, setPending] = useState(false)
  const [pendingFingerprint, setPendingFingerprint] = useState('')
  const [locked, setLocked] = useState(false)
  const [message, setMessage] = useState<string | null>(null)

  const direction = cascade.directions.find((item) => item.id === directionChoice) ?? cascade.directions[0]
  const directionId = direction?.id ?? ''
  const currentIds = direction?.nodeIds ?? []
  const physicalNodes = currentIds.map((id) => nodes.find((node) => node.id.toLowerCase() === id.toLowerCase()) ?? null)
  const regionOptions = [...new Set(physicalNodes.map((node) => node?.regionId).filter((id): id is string => Boolean(id)))]
  const regionId = regionOptions.includes(regionChoice) ? regionChoice : regionOptions[0] ?? ''
  const currentSet = new Set(currentIds.map((id) => id.toLowerCase()))
  const nonExitSet = useMemo(() => new Set([...cascade.positions.flatMap((position) => position.nodeIds), ...cascade.hops.map((hop) => hop.nodeId)].map((id) => id.toLowerCase())), [cascade.hops, cascade.positions])
  const otherDirectionSet = new Set(cascade.directions.filter((item) => item.id !== direction?.id).flatMap((item) => item.nodeIds).map((id) => id.toLowerCase()))
  const physicalComplete = Boolean(direction && direction.countryCode && physicalNodes.length === currentIds.length && physicalNodes.every((node) => node?.regionId && node.countryCode === direction.countryCode) && regionOptions.length === 1)
  const addCandidates = nodes.filter((node) => node.regionId === regionId && node.countryCode === direction?.countryCode && node.status === 'online' && !currentSet.has(node.id.toLowerCase()) && !nonExitSet.has(node.id.toLowerCase()) && !otherDirectionSet.has(node.id.toLowerCase()))
  const removeCandidates = currentIds.map((id) => ({ id, name: nodeName(nodes, id), online: nodes.find((node) => node.id.toLowerCase() === id.toLowerCase())?.status === 'online' }))
  const candidates = action === 'add' ? addCandidates.map((node) => ({ id: node.id, name: node.name, online: true })) : removeCandidates
  const selectedNodeId = candidates.some((node) => node.id.toLowerCase() === nodeChoice.toLowerCase()) ? nodeChoice : candidates[0]?.id ?? ''
  const directionEligible = Boolean(cascade.enabled && direction && direction.outboundId == null && currentIds.length > 0 && regionId && physicalComplete)
  const greDirection = direction && typeof direction.linkProtocol === 'string' && direction.linkProtocol.toLowerCase() === 'gre'
  const greCascade = cascade.positions.some((position) => typeof position.linkProtocol === 'string' && position.linkProtocol.toLowerCase() === 'gre')
  const regionalEligible = directionEligible && !greDirection && !greCascade
  const actionAllowed = action === 'add' ? regionalEligible && addCandidates.length > 0 : regionalEligible && currentIds.length > 1 && removeCandidates.length > 0
  const fingerprint = JSON.stringify([
    cascade.id.toLowerCase(), directionId.toLowerCase(), regionId.toLowerCase(), selectedNodeId.toLowerCase(), action,
    currentIds.map((id) => id.toLowerCase()).sort(),
    nodes.filter((node) => currentSet.has(node.id.toLowerCase()) || node.id.toLowerCase() === selectedNodeId.toLowerCase()).map((node) => [node.id.toLowerCase(), node.regionId, node.status]).sort(),
  ])
  const currentPreview = preview !== null && frozenFingerprint === fingerprint
  const write = useMutation({
    mutationFn: (input: FrozenRequest & { digest: string }) => {
      if (locked || !editable || input.fingerprint !== fingerprint || !currentPreview || !actionAllowed) throw new Error('regional pool conditions changed')
      return changeRegionalPool(cascade.id, { mode: 'apply', action: input.action, directionId: input.directionId, regionId: input.regionId, nodeId: input.nodeId, expectedDigest: input.digest })
    },
    retry: false,
    onSuccess: () => {
      setPending(false)
      setPendingFingerprint('')
      setPreview(null)
      setFrozenFingerprint('')
      setMessage(t('Изменение поставлено в очередь. Это не подтверждение применения на нодах. Выполните явную сверку после синхронизации.', 'The change is queued. This is not an acknowledgement from the nodes. Run an explicit review after synchronization.'))
      void queryClient.invalidateQueries({ queryKey: ['cascades'] })
      void queryClient.invalidateQueries({ queryKey: ['fleet'] })
      queryClient.removeQueries({ queryKey: ['cascade-status', cascade.id] })
      void queryClient.invalidateQueries({ queryKey: ['cascade-status', cascade.id] })
      void queryClient.refetchQueries({ queryKey: ['cascade-status', cascade.id] })
    },
    onError: (error) => {
      setPending(false)
      setPendingFingerprint('')
      setPreview(null)
      setFrozenFingerprint('')
      if (isRegionalPoolConflict(error)) {
        setLocked(true)
        setMessage(t('Региональный пул изменился. Ничего не повторяем. Обновите данные каскадов и выполните новую проверку.', 'The regional pool changed. Nothing was retried. Refresh cascade data and run a new preview.'))
      } else setMessage(failureText(error, locale))
    },
  })
  const previewMutation = useMutation({
    mutationFn: (input: FrozenRequest) => {
      if (locked || !editable || !actionAllowed) throw new Error('regional pool conditions changed')
      return changeRegionalPool(cascade.id, { mode: 'preview', action: input.action, directionId: input.directionId, regionId: input.regionId, nodeId: input.nodeId })
    },
    retry: false,
    onSuccess: (result, input) => {
      if ('status' in result && result.status === 'preview') {
        const expectedBefore = currentIds.map((id) => id.toLowerCase())
        const expectedAfter = input.action === 'add' ? [...expectedBefore, input.nodeId.toLowerCase()] : expectedBefore.filter((id) => id !== input.nodeId.toLowerCase())
        const actualBefore = result.before.map((id) => id.toLowerCase())
        const actualAfter = result.after.map((id) => id.toLowerCase())
        const sameIds = (left: readonly string[], right: readonly string[]) => left.length === right.length && new Set(left).size === left.length && left.every((id) => right.includes(id))
        if (input.fingerprint !== fingerprint || result.tag !== direction?.tag || !sameIds(actualBefore, expectedBefore) || !sameIds(actualAfter, expectedAfter)) {
          setPreview(null)
          setFrozenFingerprint('')
          setMessage(t('Предпросмотр устарел или не соответствует выбранному направлению. Выполните новую проверку.', 'The preview is stale or does not match the selected direction. Run a new preview.'))
          return
        }
        setPreview(result)
        setFrozenFingerprint(input.fingerprint)
        setMessage(null)
      }
    },
    onError: (error) => {
      if (isRegionalPoolConflict(error)) {
        setLocked(true)
        setPreview(null)
        setFrozenFingerprint('')
        setMessage(t('Региональный пул изменился. Ничего не повторяем. Обновите данные каскадов и выполните новую проверку.', 'The regional pool changed. Nothing was retried. Refresh cascade data and run a new preview.'))
      } else setMessage(failureText(error, locale))
    },
  })
  const refresh = async () => {
    try {
      await queryClient.invalidateQueries({ queryKey: ['cascades'] })
      await queryClient.invalidateQueries({ queryKey: ['fleet'] })
      await queryClient.fetchQuery({ queryKey: ['cascades'], queryFn: listCascades, staleTime: 0 })
      await queryClient.fetchQuery({ queryKey: ['fleet'], queryFn: () => listAllNodes(), staleTime: 0 })
      setLocked(false)
      setMessage(null)
      setPreview(null)
      setFrozenFingerprint('')
    } catch (error) {
      setMessage(failureText(error, locale))
    }
  }
  const askApply = () => {
    if (locked || !currentPreview || !editable || !actionAllowed) return
    setPending(true)
    setPendingFingerprint(fingerprint)
  }
  const perform = () => {
    if (!pending || pendingFingerprint !== fingerprint || locked || !currentPreview || !editable || !actionAllowed) {
      setPending(false)
      setPendingFingerprint('')
      setMessage(t('Условия изменились. Выполните новую проверку.', 'Conditions changed. Run a new preview.'))
      return
    }
    write.mutate({ fingerprint, action, directionId, regionId, nodeId: selectedNodeId, digest: preview!.digest })
  }
  const clearDraft = () => {
    setPreview(null)
    setFrozenFingerprint('')
    setMessage(null)
    setPending(false)
    setPendingFingerprint('')
  }
  const names = (ids: readonly string[]) => ids.length === 0 ? t('нет', 'none') : ids.map((id) => nodeName(nodes, id)).join(', ')
  const lockText = locked ? t('Запись заблокирована до успешного обновления данных.', 'Writing is blocked until data is refreshed successfully.') : null

  return <section className={`${styles.panel} ${styles.regionalPool}`} aria-labelledby="regional-pool-title">
    <div className={styles.panelHead}><h3 className={styles.panelTitle} id="regional-pool-title">{t('Региональный пул выхода', 'Regional exit pool')}</h3></div>
    <p className={styles.note}>{t('Меняется только состав физических нод уже сохранённого направления. IP и защита выхода сохраняются при снятии ноды. Очередь не означает подтверждение нодами.', 'Only the physical-node membership of an existing direction changes. Exit IP protection is preserved when a node is removed. Queued is not node acknowledgement.')}</p>
    {!editable && <p className={styles.amber}>{t('Сначала сохраните или отмените остальные изменения каскада.', 'Save or discard the other cascade changes first.')}</p>}
    {cascade.enabled === false && <p className={styles.danger}>{t('Выключенный каскад нельзя изменять через региональный пул.', 'A disabled cascade cannot be changed through a regional pool.')}</p>}
    {direction && direction.outboundId != null && <p className={styles.danger}>{t('Именованный выход не является физическим региональным пулом.', 'A named outbound is not a physical regional pool.')}</p>}
    <div className={styles.actions}>
      <label>{t('Направление', 'Direction')} <select aria-label={t('Направление регионального пула', 'Regional pool direction')} value={directionId} onChange={(event) => { setDirectionChoice(event.target.value); clearDraft() }} disabled={!editable || cascade.directions.length === 0}>
        {cascade.directions.map((item) => <option key={item.id} value={item.id}>#{item.tag} · {item.countryCode || '—'}</option>)}
      </select></label>
      <label>{t('Регион нод', 'Node region')} <select aria-label={t('Регион регионального пула', 'Regional pool region')} value={regionId} onChange={(event) => { setRegionChoice(event.target.value); clearDraft() }} disabled={!editable || regionOptions.length === 0}>
        {regionOptions.map((id) => <option key={id} value={id}>{id}</option>)}
      </select></label>
      <label>{t('Действие', 'Action')} <select aria-label={t('Действие регионального пула', 'Regional pool action')} value={action} onChange={(event) => { setAction(event.target.value as Action); setNodeChoice(''); clearDraft() }} disabled={!editable}>
        <option value="add">{t('Добавить онлайн-ноду', 'Add online node')}</option><option value="remove">{t('Снять ноду', 'Remove node')}</option>
      </select></label>
      <label>{t('Нода', 'Node')} <select aria-label={t('Нода регионального пула', 'Regional pool node')} value={selectedNodeId} onChange={(event) => { setNodeChoice(event.target.value); clearDraft() }} disabled={!editable || !actionAllowed}>
        {candidates.map((node) => <option key={node.id} value={node.id}>{node.name} · {node.id}{node.online ? '' : ` · ${t('offline', 'offline')}`}</option>)}
      </select></label>
    </div>
    {!directionEligible && <p className={styles.danger}>{t('Нужен существующий физический пул направления с совпадающим регионом нод.', 'An existing physical direction pool with a matching node region is required.')}</p>}
    {(greDirection || greCascade) && <p className={styles.danger}>{t('GRE-направления не поддерживаются региональным пулом.', 'GRE directions are not supported by the regional pool.')}</p>}
    {action === 'remove' && currentIds.length <= 1 && <p className={styles.danger}>{t('Последнюю ноду снять нельзя.', 'The last node cannot be removed.')}</p>}
    {message && <p role="alert" className={locked ? styles.danger : styles.note}>{message}</p>}
    {locked && <p className={styles.danger}>{lockText} <Button size="sm" onClick={() => void refresh()}>{t('Обновить данные каскадов', 'Refresh cascade data')}</Button></p>}
    <div className={styles.actions}>
      <Button disabled={!editable || locked || !actionAllowed || previewMutation.isPending} loading={previewMutation.isPending} onClick={() => previewMutation.mutate({ fingerprint, action, directionId, regionId, nodeId: selectedNodeId })}>{t('Проверить изменения', 'Preview change')}</Button>
      <Button disabled={!editable || locked || !currentPreview || write.isPending} onClick={askApply}>{t('Подтвердить изменение', 'Confirm change')}</Button>
    </div>
    {currentPreview && preview && <div role="status" className={styles.note}>
      <p>{t(`Тег выхода #${preview.tag}. До: ${names(preview.before)}. После: ${names(preview.after)}. Синхронизация: ${names(preview.syncNodes)}.`, `Exit tag #${preview.tag}. Before: ${names(preview.before)}. After: ${names(preview.after)}. Synchronization: ${names(preview.syncNodes)}.`)}</p>
      <p>{t('Снимок предварительный. При изменении состава или digest подтверждение будет отклонено.', 'This is a preview snapshot. A changed membership or digest will refuse confirmation.')}</p>
    </div>}
    {pending && pendingFingerprint === fingerprint && <Confirm title={t('Подтвердить региональный пул?', 'Confirm regional pool change?')} labels={{ confirm: t('Подтвердить', 'Confirm'), cancel: t('Отмена', 'Cancel') }} tone="warn" onClose={() => { setPending(false); setPendingFingerprint('') }} onConfirm={perform} state={{ busy: write.isPending, error: write.error ? failureText(write.error, locale) : null }}>
      <p>{action === 'add' ? t(`Добавить ноду ${nodeName(nodes, selectedNodeId)} в направление #${direction?.tag}. Это меняет только физический пул и потребует синхронизации.`, `Add node ${nodeName(nodes, selectedNodeId)} to direction #${direction?.tag}. This changes only the physical pool and requires synchronization.`) : t(`Снять ноду ${nodeName(nodes, selectedNodeId)} из направления #${direction?.tag}. Защита IP сохраняется, а последняя нода не снимается.`, `Remove node ${nodeName(nodes, selectedNodeId)} from direction #${direction?.tag}. IP protection is preserved and the last node cannot be removed.`)}</p>
      {preview && currentPreview && <p>{t(`До: ${names(preview.before)}. После: ${names(preview.after)}. Синхронизация: ${names(preview.syncNodes)}.`, `Before: ${names(preview.before)}. After: ${names(preview.after)}. Synchronization: ${names(preview.syncNodes)}.`)}</p>}
    </Confirm>}
    {write.error && !locked && <p role="alert" className={styles.danger}>{failureText(write.error, locale)}</p>}
  </section>
}
