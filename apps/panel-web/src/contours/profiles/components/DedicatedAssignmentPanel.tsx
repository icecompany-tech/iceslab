import { useMemo, useState } from 'react'
import { useMutation, useQuery } from '@tanstack/react-query'
import styles from '@/contours/profiles/components/profiles.module.css'
import { listAllNodes } from '@/lib/old/nodes'
import { getDedicatedNodePreview, type DedicatedNodePreview } from '@/lib/old/dedicatedNodePreview'
import { getDedicatedAssignment, isDedicatedAssignmentConflict, updateDedicatedAssignment, type DedicatedAssignmentSnapshot } from '@/lib/old/dedicatedAssignment'
import type { ProductAccessAssignment } from '@/lib/old/productAccess'
import { useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { Button } from '@/ui/Button/Button'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Field, Input } from '@/ui/Field/Field'
import { QueryLoading } from '@/ui/QueryState/QueryState'

interface Props {
  assignment: ProductAccessAssignment
  productVersion: number | null
  onMutationSuccess?: () => void | Promise<void>
  onConflictRefresh?: () => Promise<boolean> | boolean
  onConflict?: (assignmentId: string) => void
  refreshLocked?: boolean
  onClose: () => void
}

type CheckResult = { state: DedicatedAssignmentSnapshot; preview?: DedicatedNodePreview }
type PendingAction = 'reserve' | 'revoke'
type FrozenCheckInput = { assignmentId: string; assignmentVersion: number; productId: string; userId: string; productVersion: number | null; nodeId: string; ttlText: string; quarantineText: string; dedicated: boolean; fingerprint: string; assignmentKey: string }

const MAX_SECONDS = 9_223_372_036
const parseSeconds = (value: string): number | null => {
  if (!/^\d+$/.test(value)) return null
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed >= 1 && parsed <= MAX_SECONDS ? parsed : null
}

const ordinaryAssignment = (assignment: ProductAccessAssignment) => Boolean(
  assignment.userId && !assignment.squadId && assignment.leaseVerified === undefined && assignment.dedicatedSource !== true && assignment.sharedSource !== true && !assignment.denied && !assignment.revoked,
)

const dedicatedAssignment = (assignment: ProductAccessAssignment) => Boolean(assignment.dedicatedSource === true && assignment.userId && !assignment.squadId && !assignment.denied)

const eligiblePreview = (preview: DedicatedNodePreview) => preview.inventoryStatus === 'ready'
  && preview.confirmedIPs === 1
  && preview.ordinaryBindings === 0
  && preview.sharedAddresses === 0
  && preview.otherLeases === 0
  && preview.dedicatedLeases === 0
  && preview.cascades === 0
  && preview.nativeLinks === 0

const previewCounters = (preview: DedicatedNodePreview, t: (ru: string, en: string) => string) => [
  `${t('обычных входов', 'ordinary bindings')}: ${preview.ordinaryBindings}`,
  `${t('общих адресов', 'shared addresses')}: ${preview.sharedAddresses}`,
  `${t('других аренд', 'other leases')}: ${preview.otherLeases}`,
  `${t('выделенных аренд', 'dedicated reservations')}: ${preview.dedicatedLeases}`,
  `${t('каскадов', 'cascades')}: ${preview.cascades}`,
  `${t('Native GRE связей', 'Native GRE links')}: ${preview.nativeLinks}`,
].join(' · ')

export default function DedicatedAssignmentPanel({ assignment, productVersion, onMutationSuccess, onConflictRefresh, onConflict, refreshLocked = false, onClose }: Props) {
  const { locale } = useLocale()
  const t = (ru: string, en: string) => locale === 'ru' ? ru : en
  const isDedicated = dedicatedAssignment(assignment)
  const fleet = useQuery({ queryKey: ['fleet'], queryFn: () => listAllNodes(), enabled: !isDedicated, retry: false })
  const nodes = fleet.data?.nodes ?? []
  const [nodeId, setNodeId] = useState('')
  const [ttlText, setTtlText] = useState('86400')
  const [quarantineText, setQuarantineText] = useState('3600')
  const [checked, setChecked] = useState<CheckResult | null>(null)
  const [checkedFingerprint, setCheckedFingerprint] = useState('')
  const [pendingAction, setPendingAction] = useState<PendingAction | null>(null)
  const [pendingFingerprint, setPendingFingerprint] = useState('')
  const [refusal, setRefusal] = useState<string | null>(null)
  const [checkError, setCheckError] = useState<unknown>(null)
  const [staleAssignmentKey, setStaleAssignmentKey] = useState('')

  const fingerprint = useMemo(() => JSON.stringify([
    assignment.id.toLowerCase(), assignment.version, assignment.productId.toLowerCase(), productVersion ?? 0, assignment.userId?.toLowerCase() ?? '', isDedicated, nodeId,
    ttlText, quarantineText,
  ]), [assignment.id, assignment.productId, assignment.userId, assignment.version, isDedicated, nodeId, productVersion, quarantineText, ttlText])
  const assignmentKey = useMemo(() => JSON.stringify([
    assignment.id.toLowerCase(), assignment.version, assignment.productId.toLowerCase(), assignment.userId?.toLowerCase() ?? '', productVersion ?? 0, isDedicated,
  ]), [assignment.id, assignment.productId, assignment.userId, assignment.version, isDedicated, productVersion])
  const ttlSeconds = parseSeconds(ttlText)
  const quarantineSeconds = parseSeconds(quarantineText)
  const unchanged = checked !== null && checkedFingerprint === fingerprint
  const parentRefreshRequired = refreshLocked || (staleAssignmentKey === assignmentKey && staleAssignmentKey !== '')
  const reserveAllowed = !isDedicated && unchanged && productVersion !== null && checked?.state.status === 'unassigned' && checked.preview !== undefined && eligiblePreview(checked.preview) && ttlSeconds !== null && quarantineSeconds !== null
  const revokeAllowed = isDedicated
    ? unchanged && checked?.state.leaseVersion >= 1 && ['reserved', 'applying', 'active', 'paused', 'withdrawing'].includes(checked.state.status) && !assignment.revoked
    : false

  const check = useMutation<CheckResult, unknown, FrozenCheckInput>({
    mutationFn: async (input) => {
      const state = await getDedicatedAssignment(input.assignmentId)
      if (input.dedicated) return { state }
      const preview = await getDedicatedNodePreview(input.nodeId)
      return { state, preview }
    },
    retry: false,
    onSuccess: (result, input) => {
      if (input.fingerprint !== fingerprint) {
        setChecked(null)
        setCheckedFingerprint('')
        setRefusal(t('Выбор назначения изменился во время проверки. Снимок отброшен, выполните проверку заново.', 'The assignment selection changed during the check. The snapshot was discarded; check again.'))
        return
      }
      if (result.state.version !== input.assignmentVersion) {
        setChecked(null)
        setCheckedFingerprint('')
        setStaleAssignmentKey(input.assignmentKey)
        onConflict?.(assignment.id)
        setRefusal(t('Версия назначения изменилась. Обновите доступ продуктов и выполните проверку заново.', 'The assignment version changed. Refresh product access and check again.'))
        return
      }
      setChecked(result)
      setCheckedFingerprint(input.fingerprint)
      setCheckError(null)
      setRefusal(null)
      setStaleAssignmentKey('')
    },
    onError: (error) => { setCheckError(error); setChecked(null); setCheckedFingerprint('') },
  })
  const write = useMutation({
    mutationFn: (action: PendingAction) => {
      if (action === 'reserve') {
        if (!reserveAllowed || ttlSeconds === null || quarantineSeconds === null) throw new Error('reservation conditions changed')
        if (productVersion === null) throw new Error('product version is unavailable')
        return updateDedicatedAssignment(assignment.id, { action: 'reserve', expectedVersion: checked!.state.version, expectedProductVersion: productVersion, nodeId, ttlSeconds, quarantineSeconds })
      }
      if (!revokeAllowed) throw new Error('reservation state changed')
      return updateDedicatedAssignment(assignment.id, { action: 'revoke', expectedVersion: checked!.state.version, expectedLeaseVersion: checked!.state.leaseVersion })
    },
    retry: false,
    onSuccess: (_state, action) => {
      setChecked(null)
      setCheckedFingerprint('')
      setPendingAction(null)
      setPendingFingerprint('')
      void onMutationSuccess?.()
      setRefusal(action === 'revoke' ? t('Отзыв поставлен в очередь. IP остаётся занятым до завершения очистки. Для нового действия выполните явную сверку.', 'Revocation is queued. The IP remains occupied until cleanup completes. Run an explicit check before another action.') : t('Бронь поставлена в очередь. Она не открывает трафик. Для нового действия выполните явную сверку.', 'Reservation is queued. It does not open traffic. Run an explicit check before another action.'))
    },
    onError: (error) => {
      setPendingAction(null)
      if (isDedicatedAssignmentConflict(error)) {
        setChecked(null)
        setCheckedFingerprint('')
        setStaleAssignmentKey(assignmentKey)
        onConflict?.(assignment.id)
        setRefusal(t('Состояние изменилось. Запись заблокирована. Обновите доступ продуктов и затем выполните явную сверку.', 'The state changed. Writing is blocked. Refresh product access, then run an explicit check.'))
      } else setRefusal(failureText(error, locale))
    },
  })

  const checkConditions = () => {
    if ((!isDedicated && !nodeId) || (!ordinaryAssignment(assignment) && !isDedicated)) return
    setChecked(null)
    setCheckedFingerprint('')
    setCheckError(null)
    const frozen = { assignmentId: assignment.id, assignmentVersion: assignment.version, productId: assignment.productId, userId: assignment.userId ?? '', productVersion, nodeId, ttlText, quarantineText, dedicated: isDedicated, fingerprint, assignmentKey }
    check.mutate(frozen)
  }
  const ask = (action: PendingAction) => {
    if (parentRefreshRequired || (action === 'reserve' && !reserveAllowed) || (action === 'revoke' && !revokeAllowed)) return
    setPendingAction(action)
    setPendingFingerprint(fingerprint)
  }
  const perform = () => {
    if (!pendingAction) return
    if (pendingFingerprint !== fingerprint || parentRefreshRequired || (pendingAction === 'reserve' && !reserveAllowed) || (pendingAction === 'revoke' && !revokeAllowed)) {
      setPendingAction(null)
      setPendingFingerprint('')
      setRefusal(t('Условия изменились. Повторите явную сверку.', 'Conditions changed. Run an explicit check again.'))
      return
    }
    write.mutate(pendingAction)
  }

  if (!ordinaryAssignment(assignment) && !isDedicated) return <div role="alert" className={styles.productAccessWarning}>{t('Выделенный VPS доступен только для существующего обычного назначения пользователя или уже созданной выделенной брони.', 'Dedicated VPS is available only for an existing ordinary user assignment or an existing dedicated reservation.')}</div>

  const selectedNode = nodes.find((node) => node.id.toLowerCase() === nodeId.toLowerCase())
  return <section className={styles.productAccessSection} aria-labelledby="dedicated-assignment-title">
    <div className={styles.productAccessSectionHead}><h3 id="dedicated-assignment-title" tabIndex={-1}>{t('Выделенный VPS', 'Dedicated VPS')}</h3><Button onClick={onClose}>{t('Закрыть', 'Close')}</Button></div>
    {isDedicated && <div className={styles.productAccessHint}>
      <p>{t('ID назначения', 'Assignment ID')}<br /><code>{assignment.id}</code></p>
      <p>{t('ID пользователя', 'User ID')}<br /><code>{assignment.userId ?? '—'}</code></p>
      <p>{t('ID продукта', 'Product ID')}<br /><code>{assignment.productId}</code></p>
    </div>}
    <p className={styles.productAccessHint}>{isDedicated ? t('Это уже созданная выделенная бронь. Проверка состояния выполняется только по явной кнопке. Отзыв не открывает доступ и оставляет IP занятым до очистки.', 'This is an existing dedicated reservation. State is read only after an explicit check. Revocation does not open access and leaves the IP occupied until cleanup.') : t('Работаем только с выбранным существующим назначением. Перед бронью прежний обычный доступ будет закрыт. Бронь сама по себе не открывает трафик.', 'This acts only on the selected existing assignment. A reservation closes the previous ordinary access. A reservation itself does not open traffic.')}</p>
    {!isDedicated && fleet.isPending && <QueryLoading label={t('Загружаем каталог нод', 'Loading node catalog')} />}
    {!isDedicated && fleet.isError && <div role="alert" className={styles.productAccessWarning}>{t('Каталог нод недоступен. Выбор и бронь заблокированы.', 'The node catalog is unavailable. Node selection and reservation are blocked.')}</div>}
    {!isDedicated && <div className={styles.productAccessGrid}>
      <Field label={t('ID назначения', 'Assignment ID')} requiredValue={assignment.id}>{a => <Input {...a} value={assignment.id} readOnly />}</Field>
      <Field label={t('Пользователь', 'User')} requiredValue={assignment.userId ?? ''}>{a => <Input {...a} value={assignment.userId ?? ''} readOnly />}</Field>
      <Field label={t('ID продукта', 'Product ID')} requiredValue={assignment.productId}>{a => <Input {...a} value={assignment.productId} readOnly />}</Field>
      <label>{t('Нода', 'Node')}<select aria-label={t('Нода', 'Node')} value={nodeId} onChange={event => { setNodeId(event.target.value); setChecked(null); setCheckedFingerprint(''); setPendingAction(null); setPendingFingerprint('') }} disabled={fleet.isPending || fleet.isError || nodes.length === 0}>
        <option value="">{t('Выберите ноду из каталога', 'Select a node from the catalog')}</option>
        {nodes.map((node) => <option key={node.id} value={node.id}>{node.name} · {node.address} · {node.id}</option>)}
      </select></label>
      <Field label={t('Срок резерва, секунд', 'Reservation TTL, seconds')} requiredValue={ttlText}>{a => <Input {...a} value={ttlText} onChange={event => { setTtlText(event.target.value); setChecked(null); setCheckedFingerprint(''); setPendingAction(null); setPendingFingerprint('') }} inputMode="numeric" />}</Field>
      <Field label={t('Карантин после отзыва, секунд', 'Quarantine after revoke, seconds')} requiredValue={quarantineText}>{a => <Input {...a} value={quarantineText} onChange={event => { setQuarantineText(event.target.value); setChecked(null); setCheckedFingerprint(''); setPendingAction(null); setPendingFingerprint('') }} inputMode="numeric" />}</Field>
    </div>}
    <div className={styles.productAccessActions}>
      <Button disabled={parentRefreshRequired || ((!isDedicated && (!nodeId || fleet.isError)) || check.isPending)} loading={check.isPending} onClick={checkConditions}>{isDedicated ? t('Проверить состояние', 'Check state') : t('Проверить условия', 'Check conditions')}</Button>
      <Button disabled={!reserveAllowed || write.isPending} onClick={() => ask('reserve')}>{t('Забронировать', 'Reserve')}</Button>
      <Button disabled={!revokeAllowed || write.isPending} onClick={() => ask('revoke')}>{t('Отозвать бронь', 'Revoke reservation')}</Button>
    </div>
    {!isDedicated && selectedNode && <p className={styles.productAccessHint}>{t(`Нода: ${selectedNode.name} · статус ${selectedNode.status}`, `Node: ${selectedNode.name} · status ${selectedNode.status}`)}</p>}
    {checkError ? <div role="alert" className={styles.productAccessWarning}>{failureText(checkError, locale)} {t('Повторите проверку вручную.', 'Run the check again manually.')}</div> : null}
    {checked && <div role="status" className={styles.productAccessHint}>{checked.preview ? t(`Состояние: ${checked.state.status}, версия ${checked.state.version}. Инвентарь: ${checked.preview.inventoryStatus}, подтверждённых IP: ${checked.preview.confirmedIPs}. ${previewCounters(checked.preview, t)}`, `State: ${checked.state.status}, version ${checked.state.version}. Inventory: ${checked.preview.inventoryStatus}, confirmed IPs: ${checked.preview.confirmedIPs}. ${previewCounters(checked.preview, t)}`) : t(`Состояние: ${checked.state.status}, версия назначения ${checked.state.version}, версия аренды ${checked.state.leaseVersion}.`, `State: ${checked.state.status}, assignment version ${checked.state.version}, lease version ${checked.state.leaseVersion}.`)}</div>}
    {checked && checked.preview && checked.state.status === 'unassigned' && !eligiblePreview(checked.preview) && <div role="alert" className={styles.productAccessWarning}>{t('Бронь заблокирована: нужен готовый инвентарь, ровно один подтверждённый IP и нулевые конфликты.', 'Reservation is blocked: ready inventory, exactly one confirmed IP, and zero conflicts are required.')}</div>}
    {(refusal || parentRefreshRequired) && <div role="alert" className={styles.productAccessWarning}>{refusal ?? t('Запись заблокирована до успешного обновления доступа продуктов.', 'Writing is blocked until product access is refreshed successfully.')} {parentRefreshRequired && <Button onClick={async () => {
      const refreshed = await onConflictRefresh?.()
      if (refreshed === true) {
        setStaleAssignmentKey('')
        setRefusal(null)
        setChecked(null)
        setCheckedFingerprint('')
      }
    }}>{t('Обновить доступ продуктов', 'Refresh product access')}</Button>}</div>}
    {pendingAction && pendingFingerprint === fingerprint && <Confirm title={pendingAction === 'reserve' ? t('Подтвердить бронь выделенной ноды?', 'Confirm dedicated node reservation?') : t('Подтвердить отзыв брони?', 'Confirm reservation revocation?')} labels={{ confirm: t('Подтвердить', 'Confirm'), cancel: t('Отмена', 'Cancel') }} tone="warn" onClose={() => { setPendingAction(null); setPendingFingerprint('') }} onConfirm={perform} state={{ busy: write.isPending, error: write.error ? failureText(write.error, locale) : null }}>
      {pendingAction === 'reserve'
        ? <p>{t(`Назначение ${assignment.id} пользователя ${assignment.userId} для продукта ${assignment.productId} на ноду ${selectedNode?.name ?? nodeId} с TTL ${ttlText} секунд и карантином ${quarantineText} секунд. Прежний обычный доступ будет закрыт. Бронь трафик не открывает.`, `Assignment ${assignment.id} for user ${assignment.userId} and product ${assignment.productId} on node ${selectedNode?.name ?? nodeId}, TTL ${ttlText} seconds and quarantine ${quarantineText} seconds. Ordinary access will close. The reservation does not open traffic.`)} </p>
        : <p>{t(`Отозвать бронь ${assignment.id} пользователя ${assignment.userId} для продукта ${assignment.productId}. Состояние станет withdrawing, а IP не будет свободен до завершения очистки.`, `Revoke reservation ${assignment.id} for user ${assignment.userId} and product ${assignment.productId}. The state becomes withdrawing, and the IP is not free until cleanup completes.`)}</p>}
    </Confirm>}
  </section>
}
