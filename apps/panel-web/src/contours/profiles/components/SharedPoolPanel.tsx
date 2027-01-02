import { useEffect, useMemo, useRef, useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import styles from '@/contours/profiles/components/profiles.module.css'
import { getNodeAddressInventory } from '@/lib/old/nodes'
import { getSharedProductPoolAvailability, isProductAccessConflict, isProductAccessUuid, recoverSharedProductPool, updateProductAccessPersonalSource, updateSharedProductPool, type ProductAccessAssignment, type ProductAccessPersonalSourceInput, type SharedPoolCandidate, type SharedPoolRecoveryInput, type SharedPoolRecoveryResult, type SharedPoolSnapshot, type SharedPoolWriteInput } from '@/lib/old/productAccess'
import { useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { Button } from '@/ui/Button/Button'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Field, Input } from '@/ui/Field/Field'
import { QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'

interface Props {
  productId: string
  nodeId?: string
  productAssignments?: ProductAccessAssignment[]
  onClose: () => void
}

type Draft = {
  selected: Record<string, boolean>
  weights: Record<string, string>
  softLimits: Record<string, string>
  hardLimits: Record<string, string>
  softLimit: string
  hardLimit: string
}

type Pending =
  | { kind: 'configure'; input: Extract<SharedPoolWriteInput, { action: 'configure' }> }
  | { kind: 'assign'; input: Extract<SharedPoolWriteInput, { action: 'assign' }> }
  | { kind: 'revoke'; input: Extract<SharedPoolWriteInput, { action: 'revoke' }> }
  | { kind: 'attach-shared'; grant: ProductAccessAssignment; addressId: string; input: Extract<ProductAccessPersonalSourceInput, { action: 'attachShared' }> }
  | { kind: 'revoke-shared'; grant: ProductAccessAssignment; input: Extract<ProductAccessPersonalSourceInput, { action: 'revoke' }> }
  | { kind: 'recovery-commit'; input: Extract<SharedPoolRecoveryInput, { action: 'commit' }>; preview: SharedPoolRecoveryResult }

type RecoveryPreview = {
  input: Extract<SharedPoolRecoveryInput, { action: 'preview' }>
  result: SharedPoolRecoveryResult
  assignmentFingerprint: string
  rightsFingerprint: string
  candidateFingerprint: string
  addressFingerprint: string
}

const fingerprint = (values: string[]) => values.slice().sort().join('|')

function recoveryAddressFingerprint(result: SharedPoolRecoveryResult, addresses: readonly { id: string; kind?: string; up?: boolean; state?: string; publicIp?: string }[]): string {
  const ids = [...new Set(result.moves.flatMap((move) => [move.fromAddressId, move.toAddressId]).map((id) => id.toLowerCase()))]
  const byId = new Map(addresses.map((address) => [address.id.toLowerCase(), address]))
  return fingerprint(ids.map((id) => {
    const address = byId.get(id)
    return `${id}:${address?.kind ?? ''}:${address?.up === true ? 'up' : address?.up === false ? 'down' : ''}:${address?.state ?? ''}:${address?.publicIp ?? ''}`
  }))
}

const parsePositive = (value: string, max: number): number | null => {
  if (!/^\d+$/.test(value)) return null
  const parsed = Number(value)
  return Number.isSafeInteger(parsed) && parsed >= 1 && parsed <= max ? parsed : null
}

function defaultDraft(pool: SharedPoolSnapshot | undefined, addresses: Array<{ id: string; state: string }>): Draft {
  const source = pool?.candidates ?? addresses.filter((address) => address.state === 'confirmed').map((address) => ({ addressId: address.id, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 }))
  return {
    selected: Object.fromEntries(source.map((candidate) => [candidate.addressId, true])),
    weights: Object.fromEntries(source.map((candidate) => [candidate.addressId, String(candidate.weight)])),
    softLimits: Object.fromEntries(source.map((candidate) => [candidate.addressId, String(candidate.softLimit)])),
    hardLimits: Object.fromEntries(source.map((candidate) => [candidate.addressId, String(candidate.hardLimit)])),
    softLimit: String(source[0]?.softLimit ?? 50),
    hardLimit: String(source[0]?.hardLimit ?? 100),
  }
}

export default function SharedPoolPanel({ productId, nodeId, productAssignments = [], onClose }: Props) {
  const { locale } = useLocale()
  const queryClient = useQueryClient()
  const t = (ru: string, en: string) => locale === 'ru' ? ru : en
  const pool = useQuery({ queryKey: ['shared-product-pool', productId], queryFn: () => getSharedProductPoolAvailability(productId), retry: false })
  const effectiveNodeId = pool.data?.nodeId || nodeId || ''
  const inventory = useQuery({ queryKey: ['node-address-inventory', effectiveNodeId], queryFn: () => getNodeAddressInventory(effectiveNodeId), retry: false, enabled: effectiveNodeId !== '' })
  const [draftState, setDraftState] = useState<Draft | null>(null)
  const [draftRevision, setDraftRevision] = useState<number | null>(null)
  const [pending, setPending] = useState<Pending | null>(null)
  const [targetUserId, setTargetUserId] = useState('')
  const [targetSquadId, setTargetSquadId] = useState('')
  const [stale, setStale] = useState(false)
  const [notice, setNotice] = useState<string | null>(null)
  const [recoveryPreview, setRecoveryPreview] = useState<RecoveryPreview | null>(null)
  const [recoveryCooldown, setRecoveryCooldown] = useState(false)
  const recoveryCooldownTimer = useRef<number | undefined>(undefined)
  const clearRecoveryCooldown = () => {
    if (recoveryCooldownTimer.current !== undefined) window.clearTimeout(recoveryCooldownTimer.current)
    recoveryCooldownTimer.current = undefined
    setRecoveryCooldown(false)
  }
  const armRecoveryCooldown = () => {
    if (recoveryCooldownTimer.current !== undefined) window.clearTimeout(recoveryCooldownTimer.current)
    setRecoveryCooldown(true)
    recoveryCooldownTimer.current = window.setTimeout(() => {
      recoveryCooldownTimer.current = undefined
      setRecoveryCooldown(false)
    }, 30_000)
  }
  useEffect(() => () => {
    if (recoveryCooldownTimer.current !== undefined) window.clearTimeout(recoveryCooldownTimer.current)
  }, [])
  const updateDraft = (next: Draft) => {
    if (draftRevision === null && pool.data) setDraftRevision(pool.data.revision)
    setDraftState(next)
  }
  const draft = draftState ?? defaultDraft(pool.data, inventory.data?.addresses ?? [])
  const currentAddresses = useMemo(() => inventory.data?.addresses ?? [], [inventory.data?.addresses])
  const currentAddressById = useMemo(() => new Map(currentAddresses.map((address) => [address.id.toLowerCase(), address])), [currentAddresses])
  const assignmentsByAddress = useMemo(() => new Set((pool.data?.assignments ?? []).map((assignment) => assignment.addressId.toLowerCase())), [pool.data?.assignments])
  const assignmentFingerprint = useMemo(() => fingerprint((pool.data?.assignments ?? []).map((assignment) => `${assignment.userId.toLowerCase()}:${assignment.squadId.toLowerCase()}:${assignment.addressId.toLowerCase()}`)), [pool.data?.assignments])
  const rightsFingerprint = useMemo(() => fingerprint(productAssignments.map((grant) => `${grant.id.toLowerCase()}:${grant.version}:${grant.productId.toLowerCase()}:${grant.userId?.toLowerCase() ?? ''}:${grant.denied}:${grant.revoked}:${grant.sharedSource ?? ''}:${grant.leaseVerified ?? ''}`)), [productAssignments])
  const candidateFingerprint = useMemo(() => fingerprint((pool.data?.candidates ?? []).map((candidate) => `${candidate.addressId.toLowerCase()}:${candidate.assigned}:${candidate.healthy}:${candidate.confirmed}:${candidate.dedicatedConflict ?? ''}`)), [pool.data?.candidates])
  const ordinaryGrantsByUser = useMemo(() => {
    const byUser = new Map<string, ProductAccessAssignment[]>()
    for (const grant of productAssignments) {
      if (grant.productId.toLowerCase() !== productId.toLowerCase() || !grant.userId || grant.sharedSource === true || grant.leaseVerified !== undefined || grant.revoked || grant.denied || grant.version <= 0) continue
      const key = grant.userId.toLowerCase()
      byUser.set(key, [...(byUser.get(key) ?? []), grant])
    }
    return byUser
  }, [productAssignments, productId])
  const sharedGrantsByUser = useMemo(() => {
    const byUser = new Map<string, ProductAccessAssignment[]>()
    for (const grant of productAssignments) {
      if (grant.productId.toLowerCase() !== productId.toLowerCase() || !grant.userId || grant.sharedSource !== true || grant.revoked || grant.version <= 0) continue
      const key = grant.userId.toLowerCase()
      byUser.set(key, [...(byUser.get(key) ?? []), grant])
    }
    return byUser
  }, [productAssignments, productId])
  const candidates = useMemo(() => {
    const byId = new Map<string, SharedPoolCandidate>()
    for (const candidate of pool.data?.candidates ?? []) {
      const key = candidate.addressId.toLowerCase()
      byId.set(key, { ...candidate, assigned: candidate.assigned > 0 || assignmentsByAddress.has(key) ? Math.max(1, candidate.assigned) : 0 })
    }
    for (const address of currentAddresses.filter((item) => item.state === 'confirmed')) {
      const key = address.id.toLowerCase()
      if (!byId.has(key)) byId.set(key, { addressId: address.id, weight: 1, softLimit: 50, hardLimit: 100, healthy: true, confirmed: true, assigned: 0 })
    }
    return [...byId.values()].map((candidate) => ({ ...candidate, confirmed: candidate.confirmed && inventory.data?.status === 'ready' && currentAddressById.get(candidate.addressId.toLowerCase())?.state === 'confirmed' }))
  }, [assignmentsByAddress, currentAddressById, currentAddresses, inventory.data?.status, pool.data])
  const failedRecoveryCandidates = useMemo(() => {
    if (!pool.data || inventory.data?.status !== 'ready') return []
    return pool.data.candidates.filter((candidate) => {
      if (candidate.assigned <= 0) return false
      const address = currentAddressById.get(candidate.addressId.toLowerCase())
      if (address === undefined || address.up === false) return true
      return candidate.dedicatedConflict === true && candidate.healthy === false && candidate.confirmed && address.up === true && address.kind === 'host' && address.state === 'confirmed'
    })
  }, [currentAddressById, inventory.data?.status, pool.data])
  const isSafeRecoveryResult = (failedAddressId: string, result: SharedPoolRecoveryResult) => {
    if (!pool.data || !failedRecoveryCandidates.some((candidate) => candidate.addressId.toLowerCase() === failedAddressId.toLowerCase())) return false
    const seenUsers = new Set<string>()
    return result.moves.every((move) => {
      const userKey = move.userId.toLowerCase()
      const target = pool.data?.candidates.find((candidate) => candidate.addressId.toLowerCase() === move.toAddressId.toLowerCase())
      const targetAddress = currentAddressById.get(move.toAddressId.toLowerCase())
      const assignment = pool.data?.assignments.find((item) => item.userId.toLowerCase() === userKey && item.addressId.toLowerCase() === failedAddressId.toLowerCase())
      const activeGrant = productAssignments.length === 0 || productAssignments.some((grant) => grant.productId.toLowerCase() === productId.toLowerCase() && grant.userId?.toLowerCase() === userKey && !grant.denied && !grant.revoked && (grant.leaseVerified === undefined || grant.sharedSource === true))
      if (seenUsers.has(userKey) || move.fromAddressId.toLowerCase() !== failedAddressId.toLowerCase() || !assignment || !target || !target.healthy || target.dedicatedConflict === true || !target.confirmed || !targetAddress || targetAddress.state !== 'confirmed' || move.toAddressId.toLowerCase() === failedAddressId.toLowerCase() || !activeGrant) return false
      seenUsers.add(userKey)
      return true
    })
  }
  const write = useMutation({
    mutationFn: (input: SharedPoolWriteInput) => updateSharedProductPool(productId, input),
    retry: false,
    onMutate: () => setNotice(null),
    onSuccess: (result) => {
      setNotice(t(`Операция принята (ревизия ${result.revision}). Маршрут и подписка остались прежними.`, `Operation accepted (revision ${result.revision}). Traffic and subscriptions were not switched.`))
      setPending(null)
      setDraftState(null)
      setDraftRevision(null)
      void queryClient.invalidateQueries({ queryKey: ['shared-product-pool', productId] })
      if (effectiveNodeId) void queryClient.invalidateQueries({ queryKey: ['node-address-inventory', effectiveNodeId] })
    },
    onError: (error) => {
      if (isProductAccessConflict(error)) setStale(true)
      setPending(null)
    },
  })
  const sourceWrite = useMutation({
    mutationFn: (input: { id: string; body: ProductAccessPersonalSourceInput }) => updateProductAccessPersonalSource(input.id, input.body),
    retry: false,
    onSuccess: (result, variables) => {
      const revoked = variables.body.action === 'revoke'
      setNotice(revoked
        ? t(`Отзыв поставлен в очередь (версия ${result.version}). Дождитесь удаления shared-ticket перед освобождением места.`, `Revoke queued (version ${result.version}). Wait for shared-ticket deletion before freeing the slot.`)
        : t(`Операция поставлена в очередь (версия ${result.version}). Дождитесь ACK агента: до него доступность не подтверждается.`, `Operation queued (version ${result.version}). Wait for agent ACK; availability is not confirmed before then.`))
      setPending(null)
      void queryClient.invalidateQueries({ queryKey: ['product-access'] })
      void queryClient.invalidateQueries({ queryKey: ['shared-product-pool', productId] })
    },
    onError: (error) => {
      if (isProductAccessConflict(error)) setStale(true)
      setPending(null)
    },
  })
  const recoveryWrite = useMutation({
    mutationFn: (input: SharedPoolRecoveryInput) => recoverSharedProductPool(productId, input),
    retry: false,
    onSuccess: (result, input) => {
      if (input.action === 'preview') {
        if (!isSafeRecoveryResult(input.failedAddressId, result)) {
          setRecoveryPreview(null)
          setNotice(t('Предпросмотр отклонён: назначение, адрес или право изменились; обновите данные.', 'Preview rejected: assignment, address, or access changed; refresh the data.'))
          return
        }
        setRecoveryPreview({ input, result, assignmentFingerprint, rightsFingerprint, candidateFingerprint, addressFingerprint: recoveryAddressFingerprint(result, currentAddresses) })
        setNotice(null)
      } else {
        setRecoveryPreview(null)
        armRecoveryCooldown()
        setNotice(t(`Партия восстановления поставлена в очередь (ревизия ${result.revision}). Дождитесь ACK агента.`, `Recovery batch queued (revision ${result.revision}). Wait for agent ACK.`))
        void queryClient.invalidateQueries({ queryKey: ['shared-product-pool', productId] })
        void queryClient.invalidateQueries({ queryKey: ['product-access'] })
      }
      setPending(null)
    },
    onError: (error) => {
      if (isProductAccessConflict(error)) setStale(true)
      setRecoveryPreview(null)
      setPending(null)
    },
  })
  const loading = pool.isPending || (effectiveNodeId !== '' && inventory.isPending)
  const unavailable = inventory.isError || inventory.data?.status !== 'ready'
  const selectedCandidates = candidates.filter((candidate) => draft.selected[candidate.addressId])
  const occupiedRemoved = candidates.some((candidate) => candidate.assigned > 0 && !draft.selected[candidate.addressId])
  const emptyClearAllowed = Boolean(pool.data && pool.data.revision > 0 && pool.data.candidates.length > 0 && pool.data.assignments.length === 0)
  const effectiveRevision = draftRevision ?? pool.data?.revision ?? 0
  const revisionChanged = draftRevision !== null && pool.data !== undefined && draftRevision !== pool.data.revision
  const invalidConfig = unavailable || stale || revisionChanged || (!emptyClearAllowed && selectedCandidates.length === 0) || occupiedRemoved || parsePositive(draft.softLimit, 1_000_000) === null || parsePositive(draft.hardLimit, 1_000_000) === null || Number(draft.softLimit) > Number(draft.hardLimit) || selectedCandidates.some((candidate) => {
    const soft = draft.softLimits[candidate.addressId] ?? draft.softLimit
    const hard = draft.hardLimits[candidate.addressId] ?? draft.hardLimit
    return !candidate.confirmed || parsePositive(draft.weights[candidate.addressId] ?? String(candidate.weight), 1000) === null || parsePositive(soft, 1_000_000) === null || parsePositive(hard, 1_000_000) === null || Number(soft) > Number(hard)
  })
  const refresh = async () => {
    const result = await pool.refetch()
    if (effectiveNodeId && result.data?.nodeId === effectiveNodeId) await inventory.refetch()
    if (result.isSuccess) { write.reset(); sourceWrite.reset(); recoveryWrite.reset(); setRecoveryPreview(null); clearRecoveryCooldown(); setStale(false); setDraftState(null); setDraftRevision(null); setNotice(null) }
  }
  const askConfigure = () => {
    if (invalidConfig || !pool.data || revisionChanged) return
    const input: Extract<SharedPoolWriteInput, { action: 'configure' }> = {
      action: 'configure',
      expectedRevision: effectiveRevision,
      softLimit: parsePositive(draft.softLimit, 1_000_000)!,
      hardLimit: parsePositive(draft.hardLimit, 1_000_000)!,
      candidates: selectedCandidates.map((candidate) => {
        const result: { addressId: string; weight: number; softLimit?: number; hardLimit?: number } = { addressId: candidate.addressId, weight: parsePositive(draft.weights[candidate.addressId] ?? String(candidate.weight), 1000)! }
        const soft = parsePositive(draft.softLimits[candidate.addressId] ?? draft.softLimit, 1_000_000)!
        const hard = parsePositive(draft.hardLimits[candidate.addressId] ?? draft.hardLimit, 1_000_000)!
        if (soft !== parsePositive(draft.softLimit, 1_000_000) || hard !== parsePositive(draft.hardLimit, 1_000_000)) { result.softLimit = soft; result.hardLimit = hard }
        return result
      }),
    }
    setPending({ kind: 'configure', input })
  }
  const askAssign = () => {
    if (stale || revisionChanged || !pool.data || effectiveRevision === 0 || !isProductAccessUuid(targetUserId.trim()) || !isProductAccessUuid(targetSquadId.trim())) return
    setPending({ kind: 'assign', input: { action: 'assign', expectedRevision: effectiveRevision, userId: targetUserId.trim().toLowerCase(), squadId: targetSquadId.trim().toLowerCase() } })
  }
  const askRevoke = (userId: string) => {
    if (stale || revisionChanged || !pool.data) return
    setPending({ kind: 'revoke', input: { action: 'revoke', expectedRevision: effectiveRevision, userId } })
  }
  const askRecoveryPreview = (failedAddressId: string) => {
    if (stale || revisionChanged || recoveryWrite.isPending || recoveryCooldown || !pool.data || !failedRecoveryCandidates.some((candidate) => candidate.addressId.toLowerCase() === failedAddressId.toLowerCase())) return
    setRecoveryPreview(null)
    recoveryWrite.mutate({ action: 'preview', expectedRevision: effectiveRevision, failedAddressId })
  }
  const clearAllowed = Boolean(pool.data && pool.data.revision > 0 && pool.data.candidates.length > 0 && pool.data.assignments.length === 0 && !stale)
  const askClear = () => {
    if (!pool.data || !clearAllowed || revisionChanged) return
    setPending({ kind: 'configure', input: { action: 'configure', expectedRevision: effectiveRevision, softLimit: parsePositive(draft.softLimit, 1_000_000) ?? 50, hardLimit: parsePositive(draft.hardLimit, 1_000_000) ?? 100, candidates: [] } })
  }
  const confirm = () => {
    if (!pending || write.isPending || sourceWrite.isPending || recoveryWrite.isPending) return
    const expectedRevision = 'expectedRevision' in pending.input ? pending.input.expectedRevision : null
    if (stale || revisionChanged || pool.isError || (expectedRevision !== null && expectedRevision !== pool.data?.revision)) {
      setPending(null)
      setStale(true)
      return
    }
    if (pending.kind === 'recovery-commit') {
      const preview = recoveryPreview
      const valid = preview !== null
        && preview.input.expectedRevision === pending.input.expectedRevision
        && preview.input.failedAddressId.toLowerCase() === pending.input.failedAddressId.toLowerCase()
        && preview.result.digest === pending.input.digest
        && pending.input.batchSize === Math.min(25, preview.result.moves.length)
        && preview.assignmentFingerprint === assignmentFingerprint
        && preview.rightsFingerprint === rightsFingerprint
        && preview.candidateFingerprint === candidateFingerprint
        && preview.addressFingerprint === recoveryAddressFingerprint(preview.result, currentAddresses)
        && isSafeRecoveryResult(pending.input.failedAddressId, preview.result)
      if (!valid) {
        setPending(null)
        setRecoveryPreview(null)
        setStale(true)
        return
      }
      recoveryWrite.mutate(pending.input)
    } else if (pending.kind === 'attach-shared' || pending.kind === 'revoke-shared') {
      const current = productAssignments.find((grant) => grant.id.toLowerCase() === pending.grant.id.toLowerCase())
      const currentIsShared = current?.sharedSource === true
      const valid = current !== undefined
        && current.version === pending.grant.version
        && current.productId.toLowerCase() === productId.toLowerCase()
        && current.userId?.toLowerCase() === pending.grant.userId?.toLowerCase()
        && current.revoked === false
        && current.denied === false
        && (pending.kind === 'revoke-shared' ? currentIsShared : !currentIsShared && current.leaseVerified === undefined)
      if (!valid) {
        setPending(null)
        setStale(true)
        return
      }
      sourceWrite.mutate({ id: pending.grant.id, body: pending.input })
    }
    else write.mutate(pending.input)
  }
  return (
    <section className={styles.sharedPoolSection} aria-labelledby="shared-pool-title">
      <div className={styles.productAccessSectionHead}><h3 id="shared-pool-title" tabIndex={-1}>{t('Общие IP', 'Shared IP reserve')}</h3><Button onClick={onClose}>{t('Закрыть', 'Close')}</Button></div>
      <p className={styles.productAccessHint}>{t('Здесь можно зарезервировать место в пуле общих IP для прямого входа Xray. Применение к user grant ставится в очередь и не считается доступным до ACK агента. Резерв не меняет подписку и маршрут.', 'Reserve capacity in a shared IP pool for a direct Xray entry. Applying it to a user grant is queued and is not considered available before agent ACK. Subscriptions and traffic stay unchanged.')}</p>
      {loading && <QueryLoading label={t('Загружаем резерв и подтверждённые адреса', 'Loading reserve and confirmed addresses')} />}
      {!loading && pool.isError && <QueryFailedLine retryLabel={t('Повторить', 'Retry')} onRetry={() => void refresh()}>{failureText(pool.error, locale)}</QueryFailedLine>}
      {!loading && inventory.isError && <QueryFailedLine retryLabel={t('Повторить', 'Retry')} onRetry={() => void refresh()}>{failureText(inventory.error, locale)}</QueryFailedLine>}
      {!loading && !pool.isError && <>
        {unavailable && <div role="alert" className={styles.productAccessWarning}>{t('Инвентарь ноды не подтверждён или устарел: настройка резерва заблокирована.', 'Node inventory is not confirmed or is stale: reserve configuration is blocked.')}</div>}
        {(write.error || sourceWrite.error || recoveryWrite.error) && !stale && !revisionChanged && <div role="alert" className={styles.productAccessWarning}>{write.variables?.action === 'revoke' && (write.error as { status?: number }).status === 403
          ? t('Место не освобождено. Проверьте права администратора и убедитесь, что доступ пользователя к продукту завершён или запрещён.', 'The slot is still reserved. Check your administrator permissions and verify that product access has ended or been denied.')
          : failureText(write.error ?? sourceWrite.error ?? recoveryWrite.error, locale)}</div>}
        {(stale || revisionChanged) && <div role="alert" className={styles.productAccessWarning}>{t('Резерв изменился. Все записи заблокированы до явного обновления.', 'The reserve changed. All writes are blocked until an explicit refresh.')} <Button onClick={() => void refresh()}>{t('Обновить', 'Refresh')}</Button></div>}
        {notice && <p role="status" className={styles.productAccessQueued}>{notice}</p>}
        {failedRecoveryCandidates.length > 0 && <section className={styles.productAccessSection} aria-labelledby="shared-pool-recovery-title">
          <h4 id="shared-pool-recovery-title">{t('Восстановление назначений', 'Recover assignments')}</h4>
          <p className={styles.productAccessHint}>{t('Предпросмотр не меняет данные. Переносятся только shared-pool назначения с отсутствующего или подтверждённо нездорового адреса на здоровый подтверждённый адрес. Частные grants не затрагиваются.', 'Preview is read-only. Only shared-pool assignments from a missing or confirmed-unhealthy address can move to a healthy confirmed address. Private grants are never touched.')}</p>
          {failedRecoveryCandidates.map((candidate) => {
            const previewForCandidate = recoveryPreview?.input.failedAddressId.toLowerCase() === candidate.addressId.toLowerCase() ? recoveryPreview : null
            const displayedMoves = previewForCandidate?.result.moves.slice(0, 25) ?? []
            return <div className={styles.productAccessRow} key={`recovery-${candidate.addressId}`}>
              <code>{candidate.addressId}</code><span>{t(`Назначений: ${candidate.assigned}`, `Assignments: ${candidate.assigned}`)}</span>
              <Button disabled={stale || revisionChanged || recoveryWrite.isPending || write.isPending || sourceWrite.isPending || recoveryCooldown} onClick={() => askRecoveryPreview(candidate.addressId)}>{t('Предпросмотр восстановления', 'Preview recovery')}</Button>
              {recoveryCooldown && <span role="status">{t('Следующая партия доступна через 30 секунд.', 'Next batch is available after 30 seconds.')}</span>}
              {previewForCandidate && <div className={styles.productAccessSection}>
                <p role="status">{t(`Предпросмотр: ${previewForCandidate.result.moves.length} назначений; показана партия ${displayedMoves.length}, digest ${previewForCandidate.result.digest}`, `Preview: ${previewForCandidate.result.moves.length} assignments; showing batch ${displayedMoves.length}, digest ${previewForCandidate.result.digest}`)}</p>
                {displayedMoves.map((move) => <div className={styles.productAccessRow} key={`${move.userId}-${move.fromAddressId}-${move.toAddressId}`}><code>{`user ${move.userId}`}</code><code>{`${move.fromAddressId} → ${move.toAddressId}`}</code></div>)}
                <Button disabled={displayedMoves.length === 0 || stale || revisionChanged || recoveryWrite.isPending || write.isPending || sourceWrite.isPending} onClick={() => setPending({ kind: 'recovery-commit', input: { action: 'commit', expectedRevision: previewForCandidate.input.expectedRevision, failedAddressId: previewForCandidate.input.failedAddressId, digest: previewForCandidate.result.digest, batchSize: displayedMoves.length }, preview: previewForCandidate.result })}>{t('Подтвердить партию', 'Commit batch')}</Button>
              </div>}
            </div>
          })}
        </section>}
        <div className={styles.productAccessGrid}>
          <Field label={t('Мягкий лимит по умолчанию', 'Default soft limit')} requiredValue={draft.softLimit}>{a => <Input {...a} inputMode="numeric" value={draft.softLimit} onChange={event => updateDraft({ ...draft, softLimit: event.target.value })} />}</Field>
          <Field label={t('Жёсткий лимит по умолчанию', 'Default hard limit')} requiredValue={draft.hardLimit}>{a => <Input {...a} inputMode="numeric" value={draft.hardLimit} onChange={event => updateDraft({ ...draft, hardLimit: event.target.value })} />}</Field>
        </div>
        <div className={styles.sharedPoolCandidates} role="group" aria-label={t('Кандидаты адресов', 'Address candidates')}>
          {candidates.length === 0 && <p role="status" className={styles.productAccessHint}>{t('Нет подтверждённых адресов этой ноды.', 'No confirmed addresses on this node.')}</p>}
          {candidates.map((candidate) => <div className={styles.sharedPoolCandidate} key={candidate.addressId}>
            <label className={styles.sharedPoolIdentity}>
              <input type="checkbox" checked={Boolean(draft.selected[candidate.addressId])} disabled={candidate.assigned > 0 || !candidate.confirmed || stale || write.isPending} onChange={event => updateDraft({ ...draft, selected: { ...draft.selected, [candidate.addressId]: event.target.checked } })} />
              <code>{candidate.addressId}</code>
              <span>{candidate.assigned > 0 ? t(`Занято ${candidate.assigned} из ${candidate.hardLimit}`, `${candidate.assigned} of ${candidate.hardLimit} assigned`) : candidate.confirmed ? t('Подтверждён', 'Confirmed') : t('Не подтверждён', 'Unconfirmed')}</span>
              {candidate.dedicatedConflict === true && <span role="note">{t('Конфликт с арендой VPS. Этот адрес не выдаётся; выберите здоровый резерв.', 'VPS lease conflict. This address is not issued; choose a healthy reserve.')}</span>}
            </label>
            <div className={styles.productAccessGrid}>
              <label>
                <span>{t('Вес', 'Weight')}</span>
                <Input aria-label={`${t('Вес', 'Weight')} ${candidate.addressId}`} inputMode="numeric" value={draft.weights[candidate.addressId] ?? String(candidate.weight)} disabled={!draft.selected[candidate.addressId] || stale || write.isPending} onChange={event => updateDraft({ ...draft, weights: { ...draft.weights, [candidate.addressId]: event.target.value } })} />
              </label>
              <label>
                <span>{t('Мягкий лимит', 'Soft limit')}</span>
                <Input aria-label={`${t('Мягкий лимит', 'Soft limit')} ${candidate.addressId}`} inputMode="numeric" value={draft.softLimits[candidate.addressId] ?? draft.softLimit} disabled={!draft.selected[candidate.addressId] || stale || write.isPending} onChange={event => updateDraft({ ...draft, softLimits: { ...draft.softLimits, [candidate.addressId]: event.target.value } })} />
              </label>
              <label>
                <span>{t('Жёсткий лимит', 'Hard limit')}</span>
                <Input aria-label={`${t('Жёсткий лимит', 'Hard limit')} ${candidate.addressId}`} inputMode="numeric" value={draft.hardLimits[candidate.addressId] ?? draft.hardLimit} disabled={!draft.selected[candidate.addressId] || stale || write.isPending} onChange={event => updateDraft({ ...draft, hardLimits: { ...draft.hardLimits, [candidate.addressId]: event.target.value } })} />
              </label>
            </div>
          </div>)}
        </div>
        <div className={styles.productAccessActions}><Button disabled={invalidConfig || write.isPending} loading={write.isPending} onClick={askConfigure}>{t('Сохранить резерв', 'Save reserve')}</Button><Button disabled={!clearAllowed || revisionChanged || write.isPending} onClick={askClear}>{t('Очистить каталог', 'Clear catalog')}</Button></div>
        <section className={styles.productAccessSection}>
          <h4>{t('Назначения резерва', 'Reserve assignments')}</h4>
          <div className={styles.productAccessList}>{(pool.data?.assignments ?? []).map((assignment) => {
            const grants = ordinaryGrantsByUser.get(assignment.userId.toLowerCase()) ?? []
            const grant = grants.length === 1 ? grants[0] : undefined
            const sharedGrants = sharedGrantsByUser.get(assignment.userId.toLowerCase()) ?? []
            const sharedGrant = sharedGrants.length === 1 ? sharedGrants[0] : undefined
            return <div className={styles.productAccessRow} key={`${assignment.userId}-${assignment.squadId}-${assignment.addressId}`}>
              <code>{`user ${assignment.userId}`}</code><code>{`squad ${assignment.squadId}`}</code><span>{assignment.addressId}</span>
              <Button disabled={stale || revisionChanged || write.isPending || sourceWrite.isPending} onClick={() => askRevoke(assignment.userId)}>{t('Отозвать', 'Revoke')}</Button>
              {grant ? <>
                <Button disabled={stale || revisionChanged || write.isPending || sourceWrite.isPending || pool.data?.revision === 0} onClick={() => setPending({ kind: 'attach-shared', grant, addressId: assignment.addressId, input: { action: 'attachShared', expectedVersion: grant.version, expectedRevision: effectiveRevision, addressId: assignment.addressId } })}>{t('Применить к user grant', 'Apply to user grant')}</Button>
              </> : null}
              {sharedGrant ? <>
                <span role="status">{sharedGrant.leaseVerified === false ? t('Ожидается ACK агента', 'Waiting for agent ACK') : sharedGrant.leaseVerified === true ? t('Подтверждено агентом', 'Agent confirmed') : t('Состояние ACK не передано', 'ACK state not provided')}</span>
                <Button disabled={stale || revisionChanged || write.isPending || sourceWrite.isPending} onClick={() => setPending({ kind: 'revoke-shared', grant: sharedGrant, input: { action: 'revoke', expectedVersion: sharedGrant.version } })}>{t('Отозвать доступ', 'Revoke access')}</Button>
              </> : <span>{grants.length === 0
                ? (sharedGrants.length > 0 ? t('Найдено несколько shared-ticket; отзыв заблокирован.', 'Multiple shared tickets found; revoke is blocked.') : t('Нет подходящего shared-ticket для отзыва.', 'No matching shared ticket to revoke.'))
                : t('Найдено несколько подходящих grants; применение заблокировано.', 'Multiple matching grants found; application is blocked.')}</span>}
            </div>
          })}</div>
          <div className={styles.productAccessGrid}>
            <Field label="userId" requiredValue={targetUserId}>{a => <Input {...a} value={targetUserId} onChange={event => setTargetUserId(event.target.value)} placeholder="UUID" />}</Field>
            <Field label="squadId" requiredValue={targetSquadId}>{a => <Input {...a} value={targetSquadId} onChange={event => setTargetSquadId(event.target.value)} placeholder="UUID" />}</Field>
          </div>
          <div className={styles.productAccessActions}><Button disabled={stale || revisionChanged || write.isPending || !pool.data?.candidates.length || pool.data.revision === 0 || !isProductAccessUuid(targetUserId.trim()) || !isProductAccessUuid(targetSquadId.trim())} onClick={askAssign}>{t('Назначить резерв', 'Assign reserve')}</Button></div>
        </section>
      </>}
      {pending && <Confirm
        title={t('Подтвердить изменение резерва?', 'Confirm reserve change?')}
        labels={{ confirm: t('Подтвердить', 'Confirm'), cancel: t('Отмена', 'Cancel') }}
        tone="warn"
        onClose={() => setPending(null)}
        onConfirm={confirm}
        state={{ busy: write.isPending || sourceWrite.isPending || recoveryWrite.isPending }}
      >
        {pending.kind === 'configure' && (pending.input.candidates.length === 0
          ? t('Очистить каталог? Все свободные адреса будут освобождены.', 'Clear the catalog and release all unused addresses?')
          : t('Сохранить выбранные адреса и лимиты? Занятые адреса останутся в пуле.', 'Save the selected addresses and limits? Assigned addresses will remain in the pool.'))}
        {pending.kind === 'assign' && t(
          `Зарезервировать адрес для пользователя ${pending.input.userId} из группы ${pending.input.squadId}? Это не переключит трафик.`,
          `Reserve an address for user ${pending.input.userId} in group ${pending.input.squadId}? Traffic will stay on its current route.`,
        )}
        {pending.kind === 'revoke' && t(
          `Освободить место пользователя ${pending.input.userId}? Требуется запрет продукта или завершение доступа.`,
          `Release the slot for user ${pending.input.userId}? This requires an explicit denial or expired, revoked or disabled access.`,
        )}
        {pending.kind === 'attach-shared' && t(
          `Сузить доступ пользователя ${pending.grant.userId} до сохранённого адреса ${pending.addressId}? До ACK агента доступность не подтверждается; запись будет поставлена в очередь.`,
          `Narrow user ${pending.grant.userId} access to saved address ${pending.addressId}? Availability is not confirmed before agent ACK; the change will be queued.`,
        )}
        {pending.kind === 'revoke-shared' && t(
          `Отозвать доступ пользователя ${pending.grant.userId}? Это окончательное действие через revoke.`,
          `Revoke access for user ${pending.grant.userId}? This is the final revoke action.`,
        )}
        {pending.kind === 'recovery-commit' && t(
          `Перенести ${pending.preview.moves.length} назначений с отказавшего адреса ${pending.input.failedAddressId} по digest ${pending.input.digest}? Затрагиваются только подтверждённые shared-pool назначения; после отправки дождитесь ACK агента.`,
          `Move ${pending.preview.moves.length} assignments from failed address ${pending.input.failedAddressId} using digest ${pending.input.digest}? Only confirmed shared-pool assignments are affected; wait for agent ACK after submission.`,
        )}
      </Confirm>}
    </section>
  )
}
