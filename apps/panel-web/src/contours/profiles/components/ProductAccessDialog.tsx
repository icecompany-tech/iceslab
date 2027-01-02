import { useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import styles from '@/contours/profiles/components/profiles.module.css'
import { canEditProductAccessAssignment, clearProductAccessProduct, getProductAccessAvailability, isProductAccessConflict, isProductAccessUuid, updateProductAccessAssignment, updateProductAccessPersonalSource, updateProductAccessProduct, type ProductAccessAssignment, type ProductAccessProduct, type ProductAccessPersonalSourceInput, type UpdateProductAccessAssignmentInput } from '@/lib/old/productAccess'
import { listCascades } from '@/lib/old/cascades'
import { useSession } from '@/lib/auth/session'
import { useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import SharedPoolPanel from '@/contours/profiles/components/SharedPoolPanel'
import DedicatedAssignmentPanel from '@/contours/profiles/components/DedicatedAssignmentPanel'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Field, Input } from '@/ui/Field/Field'
import { QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'

interface Props {
  directBindings: DirectBindingOption[]
  onClose: () => void
}

export interface DirectBindingOption {
  id: string
  profileName: string
  port: number
  nodeId: string
}

type Action =
  | { kind: 'product-update'; productId: string; expectedVersion: number; bindingIds: string[]; firstEnable: boolean }
  | { kind: 'product-clear'; productId: string; expectedVersion: number }
  | { kind: 'assignment'; id: string; input: UpdateProductAccessAssignmentInput }
  | { kind: 'personal-source'; id: string; input: ProductAccessPersonalSourceInput }

const splitIds = (value: string) => value.split(/[\s,]+/).map((part) => part.trim()).filter(Boolean)
const parseVersion = (value: string): number | null => {
  if (!/^\d+$/.test(value)) return null
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) ? parsed : null
}

export default function ProductAccessDialog({ directBindings, onClose }: Props) {
  const { locale } = useLocale()
  const session = useSession()
  const queryClient = useQueryClient()
  const admin = session.data?.role === 'admin'
  const t = (ru: string, en: string) => locale === 'ru' ? ru : en
  const access = useQuery({ queryKey: ['product-access'], queryFn: getProductAccessAvailability, enabled: admin, retry: false })
  const cascades = useQuery({ queryKey: ['product-access-cascades'], queryFn: listCascades, enabled: admin, retry: false })
  const [productId, setProductId] = useState('')
  const [productVersion, setProductVersion] = useState('0')
  const [bindingText, setBindingText] = useState('')
  const [bindingChoice, setBindingChoice] = useState('')
  const [assignmentId, setAssignmentId] = useState('')
  const [assignmentVersion, setAssignmentVersion] = useState('0')
  const [assignmentProductId, setAssignmentProductId] = useState('')
  const [targetKind, setTargetKind] = useState<'userId' | 'squadId'>('userId')
  const [targetId, setTargetId] = useState('')
  const [leaseId, setLeaseId] = useState('')
  const [leaseVersion, setLeaseVersion] = useState('')
  const [denied, setDenied] = useState(false)
  const [revoked, setRevoked] = useState(false)
  const [action, setAction] = useState<Action | null>(null)
  const [stale, setStale] = useState(false)
  const [cascadeRefusal, setCascadeRefusal] = useState(false)
  const [personalSourceRefusal, setPersonalSourceRefusal] = useState(false)
  const [queued, setQueued] = useState<string | null>(null)
  const bindingsHeading = useRef<HTMLHeadingElement | null>(null)
  const poolTrigger = useRef<HTMLButtonElement | null>(null)
  const [sharedPoolProduct, setSharedPoolProduct] = useState<ProductAccessProduct | null>(null)
  const [dedicatedAssignment, setDedicatedAssignment] = useState<ProductAccessAssignment | null>(null)
  const [dedicatedRefreshLocks, setDedicatedRefreshLocks] = useState<Set<string>>(() => new Set())
  const activeCascadeEntryNodes = useMemo(() => {
    const nodes = new Set<string>()
    for (const cascade of cascades.data?.cascades ?? []) {
      if (!cascade.enabled) continue
      for (const position of cascade.positions) {
        if (position.position === 0) position.nodeIds.forEach((id) => nodes.add(id.toLowerCase()))
      }
      // Older responses may only have the legacy hop shape.
      for (const hop of cascade.hops) {
        if (hop.position === 0) nodes.add(hop.nodeId.toLowerCase())
      }
    }
    return nodes
  }, [cascades.data])
  const cascadeReady = cascades.isSuccess && !cascades.isFetching && Boolean(cascades.data)
  const selectableBindings = useMemo(
    () => cascadeReady ? directBindings.filter((binding) => !activeCascadeEntryNodes.has(binding.nodeId.toLowerCase())) : [],
    [activeCascadeEntryNodes, cascadeReady, directBindings],
  )
  const directIds = useMemo(() => new Set(selectableBindings.map(({ id }) => id.toLowerCase())), [selectableBindings])
  const products = access.data?.products ?? []
  const assignments = access.data?.assignments ?? []
  const selectedAssignment = assignments.find((assignment) => assignment.id === assignmentId.toLowerCase())
  const bindingIds = splitIds(bindingText)
  const invalidBindingIds = bindingIds.filter((id) => !directIds.has(id.toLowerCase()))
  const selectedProduct = products.find((product) => product.id === productId.toLowerCase())
  const newUuid = () => crypto.randomUUID()
  const resetProduct = (id = newUuid()) => {
    setProductId(id)
    setProductVersion('0')
    setBindingText('')
    setBindingChoice('')
    setQueued(null)
    setCascadeRefusal(false)
  }
  const resetAssignment = () => {
    setAssignmentId(newUuid())
    setAssignmentVersion('0')
    setAssignmentProductId(selectedProduct?.id ?? products[0]?.id ?? '')
    setTargetKind('userId')
    setTargetId('')
    setDenied(false)
    setRevoked(false)
    setLeaseId('')
    setLeaseVersion('')
    setLeaseId('')
    setLeaseVersion('')
    setQueued(null)
  }
  const addBinding = () => {
    const id = bindingChoice.trim().toLowerCase()
    if (!directIds.has(id) || bindingIds.some((current) => current.toLowerCase() === id)) return
    setBindingText(bindingText ? `${bindingText}\n${id}` : id)
    setBindingChoice('')
  }

  const conflict = (error: unknown) => {
    if (isProductAccessConflict(error)) setStale(true)
  }
  const productMutation = useMutation({
    mutationFn: (input: { id: string; expectedVersion: number; bindingIds: string[]; clear: boolean }) => input.clear
      ? clearProductAccessProduct(input.id, input.expectedVersion)
      : updateProductAccessProduct(input.id, { expectedVersion: input.expectedVersion, bindingIds: input.bindingIds as [string, ...string[]] }),
    retry: false,
    onSuccess: (result) => { setQueued(String(result.version)); setStale(false); void queryClient.invalidateQueries({ queryKey: ['product-access'] }) },
    onError: conflict,
  })
  const assignmentMutation = useMutation({
    mutationFn: (input: { id: string; body: UpdateProductAccessAssignmentInput }) => updateProductAccessAssignment(input.id, input.body),
    retry: false,
    onSuccess: (result) => { setQueued(String(result.version)); setStale(false); void queryClient.invalidateQueries({ queryKey: ['product-access'] }) },
    onError: conflict,
  })
  const personalMutation = useMutation({
    mutationFn: (input: { id: string; body: ProductAccessPersonalSourceInput }) => updateProductAccessPersonalSource(input.id, input.body),
    retry: false,
    onSuccess: (result) => { setQueued(String(result.version)); setStale(false); void queryClient.invalidateQueries({ queryKey: ['product-access'] }) },
    onError: conflict,
  })
  const error = productMutation.error ?? assignmentMutation.error ?? personalMutation.error
  const writeBlocked = stale || access.isFetching || productMutation.isPending || assignmentMutation.isPending || personalMutation.isPending

  const chooseProduct = (product: ProductAccessProduct) => {
    setProductId(product.id)
    setProductVersion(String(product.version))
    setBindingText(product.bindingIds.join('\n'))
    setBindingChoice('')
    setQueued(null)
    setCascadeRefusal(false)
  }
  const chooseAssignment = (assignment: ProductAccessAssignment) => {
    if (!canEditProductAccessAssignment(assignment)) return
    setAssignmentId(assignment.id)
    setAssignmentVersion(String(assignment.version))
    setAssignmentProductId(assignment.productId)
    setLeaseId('')
    setLeaseVersion('')
    if (assignment.userId) { setTargetKind('userId'); setTargetId(assignment.userId) }
    else if (assignment.squadId) { setTargetKind('squadId'); setTargetId(assignment.squadId) }
    setDenied(assignment.denied)
    setRevoked(assignment.revoked)
    setQueued(null)
  }
  const changeAssignmentField = (change: () => void) => {
    setDenied(false)
    setRevoked(false)
    change()
  }
  const askProductUpdate = () => {
    const expectedVersion = parseVersion(productVersion)
    if (writeBlocked || !productId || expectedVersion === null || bindingIds.length === 0 || invalidBindingIds.length > 0) return
    setCascadeRefusal(false)
    setAction({ kind: 'product-update', productId, expectedVersion, bindingIds, firstEnable: !selectedProduct || selectedProduct.bindingIds.length === 0 })
  }
  const askProductClear = () => {
    const expectedVersion = parseVersion(productVersion)
    if (writeBlocked || !selectedProduct || expectedVersion === null) return
    setAction({ kind: 'product-clear', productId: selectedProduct.id, expectedVersion })
  }
  const askAssignment = () => {
    const expectedVersion = parseVersion(assignmentVersion)
    if (writeBlocked || !assignmentId || expectedVersion === null || !assignmentProductId || !targetId) return
    const existing = assignments.find((assignment) => assignment.id === assignmentId.toLowerCase())
    if (existing && !canEditProductAccessAssignment(existing)) return
    const body = targetKind === 'userId'
      ? { expectedVersion, productId: assignmentProductId, userId: targetId, denied, revoked }
      : { expectedVersion, productId: assignmentProductId, squadId: targetId, denied, revoked }
    setAction({ kind: 'assignment', id: assignmentId, input: body })
  }
  const askPersonalAttach = () => {
    const expectedVersion = parseVersion(assignmentVersion)
    const parsedLeaseVersion = parseVersion(leaseVersion)
    const existing = assignments.find((assignment) => assignment.id === assignmentId.toLowerCase())
    const normalizedLeaseId = leaseId.trim().toLowerCase()
    if (writeBlocked || !existing || existing.leaseVerified !== undefined || existing.revoked || existing.denied || !existing.userId || expectedVersion === null || expectedVersion <= 0 || parsedLeaseVersion === null || parsedLeaseVersion <= 0 || !isProductAccessUuid(normalizedLeaseId)) return
    setPersonalSourceRefusal(false)
    setAction({ kind: 'personal-source', id: existing.id, input: { action: 'attach', expectedVersion, leaseId: normalizedLeaseId, leaseVersion: parsedLeaseVersion } })
  }
  const askPersonalRevoke = (assignment: ProductAccessAssignment) => {
    if (writeBlocked || assignment.leaseVerified === undefined || assignment.revoked) return
    setAction({ kind: 'personal-source', id: assignment.id, input: { action: 'revoke', expectedVersion: assignment.version } })
  }
  const perform = async () => {
    if (!action || stale) return
    if (action.kind === 'product-update' && (!cascadeReady || action.bindingIds.some((id) => !directIds.has(id.toLowerCase())))) {
      setAction(null)
      setCascadeRefusal(true)
      return
    }
    if (action.kind === 'personal-source' && action.input.action === 'attach') {
      const existing = assignments.find((assignment) => assignment.id === action.id.toLowerCase())
      if (!existing || existing.leaseVerified !== undefined || existing.revoked || existing.denied || !existing.userId || action.input.expectedVersion <= 0 || action.input.leaseVersion <= 0 || !isProductAccessUuid(action.input.leaseId)) {
        setAction(null)
        setPersonalSourceRefusal(true)
        return
      }
    }
    try {
      if (action.kind === 'assignment') await assignmentMutation.mutateAsync({ id: action.id, body: action.input })
      else if (action.kind === 'personal-source') await personalMutation.mutateAsync({ id: action.id, body: action.input })
      else await productMutation.mutateAsync({ id: action.productId, expectedVersion: action.expectedVersion, bindingIds: action.kind === 'product-clear' ? [] : action.bindingIds, clear: action.kind === 'product-clear' })
      setAction(null)
    } catch {
      // The refusal remains in the confirmation dialog; a 409 also locks writes until refresh.
      setAction(null)
    }
  }
  const refresh = async () => {
    const result = await access.refetch()
    if (result.isSuccess) { setStale(false); setQueued(null); setDedicatedRefreshLocks(new Set()); productMutation.reset(); assignmentMutation.reset(); personalMutation.reset() }
    if (result.isSuccess) setCascadeRefusal(false)
    if (result.isSuccess) {
      setProductId(''); setProductVersion('0'); setBindingText('')
      setBindingChoice('')
      setAssignmentId(''); setAssignmentVersion('0'); setAssignmentProductId(''); setTargetKind('userId'); setTargetId(''); setDenied(false); setRevoked(false); setLeaseId(''); setLeaseVersion('')
    }
  }

  return <Dialog title={t('Доступ продуктов', 'Product access')} closeLabel={t('Закрыть', 'Close')} onClose={onClose} size="window"
    footer={<Button onClick={onClose}>{t('Закрыть', 'Close')}</Button>}>
    {!admin ? <p>{t('Требуется роль администратора.', 'Administrator role required.')}</p> : access.isPending ? <QueryLoading label={t('Загружаем доступ продуктов', 'Loading product access')} /> : access.isError ? <QueryFailedLine retryLabel={t('Повторить', 'Retry')} onRetry={() => void refresh()}>{failureText(access.error, locale)}</QueryFailedLine> : <>
      <p className={styles.productAccessHint}>{t('Только прямые Xray-входы. Изменения требуют обновлённых читателей подписок.', 'Direct Xray entries only. Changes require updated subscription readers.')}</p>
      {!cascadeReady && <div role="alert" className={styles.productAccessWarning}>{cascades.isError ? t('Список каскадов недоступен: добавление и замена входов заблокированы.', 'Cascade list is unavailable: adding or replacing entries is blocked.') : t('Проверяем активные каскады: добавление и замена входов пока заблокированы.', 'Checking active cascades: adding or replacing entries is temporarily blocked.')}</div>}
      {cascadeRefusal && <div role="alert" className={styles.productAccessWarning}>{t('Каскады изменились: запись не отправлена. Выберите входы заново и подтвердите ещё раз.', 'Cascades changed: nothing was sent. Select the entries again and confirm once more.')}</div>}
      {personalSourceRefusal && <div role="alert" className={styles.productAccessWarning}>{t('Подключение не отправлено: нужно существующее обычное назначение пользователя, корректный UUID аренды и положительная версия.', 'Nothing was sent: an existing ordinary user assignment, a valid lease UUID, and a positive lease version are required.')}</div>}
      {stale && <div role="alert" className={styles.productAccessWarning}>{t('Снимок устарел. Запись заблокирована до явного обновления.', 'The snapshot is stale. Writes are blocked until an explicit refresh.')} <Button onClick={() => void refresh()}>{t('Обновить', 'Refresh')}</Button></div>}
      {error && !stale && <div role="alert" className={styles.productAccessWarning}>{failureText(error, locale)}</div>}
      {queued && <p role="status" className={styles.productAccessQueued}>{t(`Операция поставлена в очередь (версия ${queued}).`, `Operation queued (version ${queued}).`)}</p>}
      <section className={styles.productAccessSection}>
        <h3 ref={bindingsHeading} tabIndex={-1}>{t('Привязки продукта', 'Product bindings')}</h3>
        <div className={styles.productAccessList}>
          {products.map((product) => <div className={styles.productAccessRow} key={product.id}>
            <code>{product.id}</code><span>v{product.version} · {product.bindingIds.length} {t('привязок', 'bindings')}</span><Button disabled={writeBlocked} onClick={() => chooseProduct(product)}>{t('Выбрать', 'Select')}</Button>{(product.bindingIds.length === 0 || (product.bindingIds.length === 1 && directBindings.some((binding) => binding.id.toLowerCase() === product.bindingIds[0]?.toLowerCase()))) && <Button
              disabled={writeBlocked}
              aria-expanded={sharedPoolProduct?.id === product.id}
              onClick={(event) => {
                poolTrigger.current = event.currentTarget
                const dialog = event.currentTarget.closest('dialog')
                setSharedPoolProduct(product)
                requestAnimationFrame(() => {
                  const heading = dialog?.querySelector<HTMLElement>('#shared-pool-title')
                  heading?.focus({ preventScroll: true })
                  heading?.scrollIntoView?.({ block: 'start', inline: 'nearest' })
                })
              }}
            >{t('Общие IP', 'Shared IP')}</Button>}
          </div>)}
        </div>
        <div className={styles.productAccessActions}>
          <Button onClick={() => resetProduct()}>{t('Новый продукт', 'New product')}</Button>
          <select aria-label={t('Прямая Xray-привязка', 'Direct Xray binding')} value={bindingChoice} onChange={(event) => setBindingChoice(event.target.value)} disabled={!cascadeReady}>
            <option value="">{t('Выберите вход', 'Select an entry')}</option>
            {selectableBindings.map((binding) => <option key={binding.id} value={binding.id}>{binding.profileName} · {locale === 'ru' ? 'порт' : 'port'} {binding.port} · {binding.id}</option>)}
          </select>
          <Button disabled={!cascadeReady || !bindingChoice} onClick={addBinding}>{t('Добавить вход', 'Add entry')}</Button>
        </div>
        <div className={styles.productAccessGrid}>
          <Field label={t('ID продукта', 'Product ID')} requiredValue={productId}>{a => <Input {...a} value={productId} onChange={event => setProductId(event.target.value)} placeholder="UUID" />}</Field>
          <Field label={t('Версия', 'Version')} requiredValue={productVersion}>{a => <Input {...a} value={productVersion} onChange={event => setProductVersion(event.target.value)} />}</Field>
        </div>
        <Field label={t('UUID привязок прямых Xray-входов', 'Binding UUIDs for direct Xray entries')} hint={invalidBindingIds.length > 0 ? t('Есть UUID не из прямых Xray-входов.', 'Some UUIDs are not direct Xray bindings.') : undefined}>{a => <textarea {...a} className={styles.productAccessTextarea} value={bindingText} onChange={event => setBindingText(event.target.value)} />}</Field>
        <div className={styles.productAccessActions}>
          <Button disabled={writeBlocked || !cascadeReady || !productId || !productVersion || bindingIds.length === 0 || invalidBindingIds.length > 0} onClick={askProductUpdate}>{t('Сохранить набор', 'Save set')}</Button>
          <Button disabled={writeBlocked || !selectedProduct} onClick={askProductClear}>{t('Отключить продукт', 'Disable product')}</Button>
        </div>
      </section>
      <section className={styles.productAccessSection}>
        <h3>{t('Назначения', 'Assignments')}</h3>
        <div className={styles.productAccessList}>
          {assignments.map((assignment) => <div className={styles.productAccessRow} key={assignment.id}>
            {assignment.dedicatedSource === true ? <>
              <strong>{t('Выделенная бронь', 'Dedicated reservation')}</strong>
              <code>{assignment.id}</code><span>{t(`Пользователь ${assignment.userId ?? '—'} · продукт ${assignment.productId}`, `User ${assignment.userId ?? '—'} · product ${assignment.productId}`)}</span>
              <span>{assignment.revoked ? t('Отозвано навсегда. Только чтение.', 'Revoked permanently. Read only.') : t('Состояние брони проверяется отдельной кнопкой.', 'Reservation state is checked by an explicit action.')}</span>
              {!assignment.revoked && <Button disabled={writeBlocked} onClick={() => setDedicatedAssignment(assignment)}>{t('Выделенный VPS', 'Dedicated VPS')}</Button>}
            </> : assignment.leaseVerified !== undefined ? <>
              <strong>{t('Персональное назначение', 'Personal assignment')}</strong>
              <span>{assignment.revoked
                ? t('Отозвано навсегда.', 'Revoked permanently.')
                : assignment.denied
                  ? t('Запрещено.', 'Denied.')
                  : assignment.leaseVerified
                    ? t('Подтверждение аренды есть; это только состояние проверки.', 'Lease confirmation is present; this is only a verification state.')
                    : t('Подтверждение аренды отсутствует.', 'Lease confirmation is unavailable.')}</span>
              <span className={styles.productAccessPrivateNote}>{t('Срок не передан API; доступность не предполагается. В обычное назначение перевести нельзя.', 'Expiry is not provided by the API; availability is not inferred. It cannot be converted to an ordinary assignment.')}</span>
              <Button disabled={writeBlocked || assignment.revoked} onClick={() => askPersonalRevoke(assignment)}>{assignment.revoked ? t('Только чтение', 'Read only') : t('Отозвать персональный выход', 'Revoke personal source')}</Button>
            </> : <>
              <code>{assignment.id}</code><span>{assignment.userId ? `user ${assignment.userId}` : `squad ${assignment.squadId}`} · {assignment.revoked ? t('отозвано навсегда', 'revoked permanently') : assignment.denied ? t('запрещено', 'denied') : t('разрешено в панели', 'allowed in panel')}</span><Button disabled={writeBlocked || !canEditProductAccessAssignment(assignment)} onClick={() => chooseAssignment(assignment)}>{t('Выбрать', 'Select')}</Button>{assignment.userId && !assignment.squadId && assignment.leaseVerified === undefined && assignment.sharedSource !== true && !assignment.denied && !assignment.revoked && <Button disabled={writeBlocked} onClick={() => setDedicatedAssignment(assignment)}>{t('Выделенный VPS', 'Dedicated VPS')}</Button>}
            </>}
          </div>)}
        </div>
        <div className={styles.productAccessActions}>
          <Button onClick={resetAssignment}>{t('Новое назначение', 'New assignment')}</Button>
        </div>
        <div className={styles.productAccessGrid}>
          <Field label={t('ID назначения', 'Assignment ID')} requiredValue={assignmentId}>{a => <Input {...a} value={assignmentId} onChange={event => changeAssignmentField(() => setAssignmentId(event.target.value))} placeholder="UUID" />}</Field>
          <Field label={t('Версия', 'Version')} requiredValue={assignmentVersion}>{a => <Input {...a} value={assignmentVersion} onChange={event => setAssignmentVersion(event.target.value)} />}</Field>
          <Field label={t('ID продукта', 'Product ID')} requiredValue={assignmentProductId}>{a => <Input {...a} value={assignmentProductId} onChange={event => changeAssignmentField(() => setAssignmentProductId(event.target.value))} placeholder="UUID" />}</Field>
          <label>{t('Получатель', 'Target')}<select value={targetKind} onChange={event => changeAssignmentField(() => setTargetKind(event.target.value as 'userId' | 'squadId'))}><option value="userId">userId</option><option value="squadId">squadId</option></select></label>
        </div>
        <Field label={targetKind === 'userId' ? 'userId' : 'squadId'} requiredValue={targetId}>{a => <Input {...a} value={targetId} onChange={event => changeAssignmentField(() => setTargetId(event.target.value))} placeholder="UUID" />}</Field>
        <div className={styles.productAccessActions}><label><input type="checkbox" checked={denied} onChange={event => setDenied(event.target.checked)} /> {t('Запретить', 'Deny')}</label><label><input type="checkbox" checked={revoked} onChange={event => setRevoked(event.target.checked)} /> {t('Отозвать', 'Revoke')}</label><Button disabled={writeBlocked || !assignmentId || !assignmentVersion || !assignmentProductId || !targetId} onClick={askAssignment}>{t('Сохранить назначение', 'Save assignment')}</Button></div>
        <div className={styles.productAccessPrivateNote}>{t('Подключение персонального выхода — отдельное действие для существующего обычного назначения пользователя. Введите только ID аренды и её версию; ключи и адреса сюда не передаются.', 'Personal source attachment is a separate action for an existing ordinary user assignment. Enter only the lease ID and version; keys and addresses are never sent here.')}</div>
        <div className={styles.productAccessGrid}>
          <Field label={t('ID подтверждённой аренды', 'Confirmed lease ID')} requiredValue={leaseId}>{a => <Input {...a} value={leaseId} onChange={event => setLeaseId(event.target.value)} placeholder="UUID" />}</Field>
          <Field label={t('Версия аренды', 'Lease version')} requiredValue={leaseVersion}>{a => <Input {...a} value={leaseVersion} onChange={event => setLeaseVersion(event.target.value)} inputMode="numeric" />}</Field>
        </div>
        <div className={styles.productAccessActions}><Button disabled={writeBlocked || !selectedAssignment || selectedAssignment.leaseVerified !== undefined || selectedAssignment.revoked || selectedAssignment.denied || !selectedAssignment.userId || (parseVersion(assignmentVersion) ?? 0) <= 0 || !isProductAccessUuid(leaseId) || (parseVersion(leaseVersion) ?? 0) <= 0} onClick={askPersonalAttach}>{t('Подключить персональный выход', 'Attach personal source')}</Button></div>
      </section>
      {dedicatedAssignment && (() => {
        const liveAssignment = assignments.find((item) => item.id.toLowerCase() === dedicatedAssignment.id.toLowerCase())
        if (!liveAssignment) return null
        const liveProductVersion = products.find((product) => product.id.toLowerCase() === liveAssignment.productId.toLowerCase())?.version ?? null
        return <DedicatedAssignmentPanel key={`${liveAssignment.id}:${liveAssignment.version}:${liveAssignment.dedicatedSource === true ? 'dedicated' : 'ordinary'}:${liveProductVersion ?? 'none'}`} assignment={liveAssignment} productVersion={liveProductVersion} refreshLocked={dedicatedRefreshLocks.has(liveAssignment.id.toLowerCase())} onConflict={(id) => setDedicatedRefreshLocks((current) => new Set(current).add(id.toLowerCase()))} onMutationSuccess={async () => {
          const result = await access.refetch()
          if (result.isSuccess) setDedicatedRefreshLocks(new Set())
        }} onConflictRefresh={async () => {
          const result = await access.refetch()
          if (result.isSuccess) setDedicatedRefreshLocks(new Set())
          return result.isSuccess
        }} onClose={() => setDedicatedAssignment(null)} />
      })()}
      {sharedPoolProduct && (() => {
        const binding = directBindings.find((item) => item.id.toLowerCase() === sharedPoolProduct.bindingIds[0]?.toLowerCase())
        return <SharedPoolPanel key={sharedPoolProduct.id} productId={sharedPoolProduct.id} nodeId={binding?.nodeId} productAssignments={assignments.filter((assignment) => assignment.productId === sharedPoolProduct.id)} onClose={() => {
          setSharedPoolProduct(null)
          const trigger = poolTrigger.current
          if (trigger?.isConnected && !trigger.disabled) trigger.focus()
          else bindingsHeading.current?.focus()
        }} />
      })()}
    </>}
    {action && <Confirm title={t('Подтвердить изменение доступа?', 'Confirm access change?')} labels={{ confirm: t('Подтвердить', 'Confirm'), cancel: t('Отмена', 'Cancel') }} tone="warn" onClose={() => setAction(null)} onConfirm={() => void perform()} state={{ busy: productMutation.isPending || assignmentMutation.isPending || personalMutation.isPending, error: error ? failureText(error, locale) : null }}>
      {action.kind === 'product-update' && <p>{action.firstEnable ? t('Первое включение закроет прежний доступ непривязанным. Нужны обновлённые читатели подписок.', 'First enablement closes previous access for unbound users. Subscription readers must be updated.') : t('Снятый вход нельзя повторно назначить.', 'A retired entry cannot be assigned again.')}</p>}
      {action.kind === 'product-clear' && <p>{t('Продукт будет отключён: пустой набор привязок отправляется только после этого подтверждения. Снятый вход нельзя повторно назначить.', 'The product will be disabled: the empty binding set is sent only after this confirmation. A retired entry cannot be assigned again.')}</p>}
      {action.kind === 'assignment' && (() => {
        const target = 'userId' in action.input ? `user ${action.input.userId}` : `squad ${action.input.squadId}`
        const outcome = action.input.revoked
          ? t('отозвать навсегда', 'revoke permanently')
          : action.input.denied
            ? t('запретить доступ', 'deny access')
            : t('разрешить в панели', 'allow in the panel')
        return <p>{t(`Действие: ${outcome} для ${target}. Запись попадёт в очередь синхронизации.`, `Action: ${outcome} for ${target}. The change will be queued for synchronization.`)}</p>
      })()}
      {action.kind === 'personal-source' && <p>{action.input.action === 'attach'
        ? t('Подключить указанную подтверждённую аренду? Агент проверит её отдельно; до этого состояние остаётся в ожидании синхронизации. Ключи и адреса не передаются.', 'Attach the specified confirmed lease? The agent will verify it separately; until then the state remains pending synchronization. No keys or addresses are sent.')
        : t('Окончательно отозвать персональный выход? Вернуть это назначение в обычное состояние нельзя.', 'Revoke the personal source permanently? This assignment cannot be returned to an ordinary state.')}</p>}
    </Confirm>}
  </Dialog>
}
