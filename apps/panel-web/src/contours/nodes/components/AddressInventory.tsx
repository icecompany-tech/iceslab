import { useState } from 'react'
import styles from '@/contours/nodes/components/nodes.module.css'
import { DICT } from '@/contours/nodes/dict'
import { useDedicatedNodePreview, useNodeAddressChecks, useNodeAddressInventory, usePutNodeAddressCheck, useSetNodeAddressExpectation } from '@/contours/nodes/hooks/useNodes'
import { useSession } from '@/lib/auth/session'
import { useDict, useLocale } from '@/lib/i18n'
import { useNow } from '@/lib/clock'
import { isApiError } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { Button } from '@/ui/Button/Button'
import { NODE_ADDRESS_CHECKS, type AddressInventoryState, type AddressInventoryStatus, type NodeAddressCheck } from '@/lib/old/nodes'

const statusKey: Record<AddressInventoryStatus, 'ready' | 'stale' | 'unsupported' | 'unknown'> = {
  ready: 'ready', stale: 'stale', unsupported: 'unsupported', unknown: 'unknown',
}
const stateKey: Record<AddressInventoryState, 'confirmed' | 'unverified' | 'conflict' | 'excluded'> = {
  confirmed: 'confirmed', unverified: 'unverified', conflict: 'conflict', excluded: 'excluded',
}

export function AddressInventory({ nodeId }: { nodeId: string }) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const now = useNow()
  const session = useSession()
  const inventory = useNodeAddressInventory(nodeId)
  const preview = useDedicatedNodePreview(nodeId)
  const [previewRequested, setPreviewRequested] = useState(false)
  const updateExpectation = useSetNodeAddressExpectation(nodeId)
  const [checkAddressId, setCheckAddressId] = useState<string | null>(null)
  const [checkKind, setCheckKind] = useState<NodeAddressCheck>('e4.nat_ip.v1')
  const [checkDraft, setCheckDraft] = useState({ timeoutMs: '5000', ttlSeconds: '3600', country: '' })
  const [checkFrozenVersions, setCheckFrozenVersions] = useState<{ generation: string; revision: string; expectationVersion: string } | null>(null)
  const [checkFrozenHistoryVersion, setCheckFrozenHistoryVersion] = useState<number | null>(null)
  const checks = useNodeAddressChecks(nodeId, checkAddressId, checkKind, checkAddressId !== null)
  const saveCheck = usePutNodeAddressCheck(nodeId, checkAddressId, checkKind)
  const historyVersion = checkFrozenHistoryVersion ?? (checks.isSuccess ? checks.data?.versions[0]?.version ?? 0 : null)
  const beginCheckEdit = () => {
    if (checkFrozenHistoryVersion === null && checks.isSuccess) setCheckFrozenHistoryVersion(checks.data?.versions[0]?.version ?? 0)
  }
  const [drafts, setDrafts] = useState<Record<string, string>>({})
  const [clearRequests, setClearRequests] = useState<Record<string, boolean>>({})
  const [frozenVersions, setFrozenVersions] = useState<{ generation: string; revision: string; expectationVersion: string } | null>(null)
  const [hasEdited, setHasEdited] = useState(false)
  const [editingAddress, setEditingAddress] = useState<string | null>(null)
  const cancelDraft = () => {
    setDrafts({})
    setClearRequests({})
    setFrozenVersions(null)
    setHasEdited(false)
    setEditingAddress(null)
    updateExpectation.reset()
  }
  const closeCheck = () => {
    setCheckAddressId(null)
    setCheckFrozenVersions(null)
    setCheckFrozenHistoryVersion(null)
    saveCheck.reset()
  }
  const hasDraft = hasEdited || editingAddress !== null || Object.keys(drafts).length > 0 || Object.keys(clearRequests).length > 0
  const previewBlock = session.data?.role === 'admin' ? (
    <div className={styles.addressInventoryPreview} aria-labelledby="dedicated-preview-title">
      <h3 id="dedicated-preview-title" className={styles.subTitle}>{words.dedicatedPreviewTitle}</h3>
      <div className={styles.actions}>
        <Button disabled={preview.isFetching} onClick={() => { setPreviewRequested(true); void preview.refetch() }}>
          {preview.data ? words.dedicatedPreviewRefresh : words.dedicatedPreviewButton}
        </Button>
      </div>
      {previewRequested && preview.isPending && <QueryLoading label={words.addressInventoryLoading} />}
      {previewRequested && preview.isError && <div role="alert" className={styles.note}>{words.dedicatedPreviewError}</div>}
      {previewRequested && preview.isSuccess && preview.data && (
        <>
          <p className={styles.note}>{words.dedicatedPreviewHint}</p>
          <p className={styles.note}>{words.dedicatedPreviewScope}</p>
          <div className={styles.addressInventoryMeta} data-status={preview.data.inventoryStatus}>
            <strong>{words.addressInventoryStatus[preview.data.inventoryStatus]}</strong>
          </div>
          <div className={styles.addressInventoryPreviewCounts}>
            {(['confirmedIPs', 'ordinaryBindings', 'sharedAddresses', 'otherLeases', 'dedicatedLeases', 'cascades', 'nativeLinks'] as const).map((key) => (
              <div key={key} className={styles.addressInventoryMeta} data-preview={key} aria-label={`${words.dedicatedPreviewCounts[key]}: ${preview.data[key]}`}>
                <span>{words.dedicatedPreviewCounts[key]}</span><strong>{preview.data[key]}</strong>
              </div>
            ))}
          </div>
        </>
      )}
    </div>
  ) : null

  if (inventory.isPending) return <section className={`${styles.panel} ${styles.addressInventory}`}><h2 className={styles.panelTitle}>{words.addressInventoryTitle}</h2><QueryLoading label={words.addressInventoryLoading} />{previewBlock}</section>
  if (inventory.isError) return <section className={`${styles.panel} ${styles.addressInventory}`}><h2 className={styles.panelTitle}>{words.addressInventoryTitle}</h2><QueryFailedLine retryLabel={words.retry} onRetry={() => void inventory.refetch()}>{failureText(inventory.error, locale)}</QueryFailedLine>{hasDraft && <div role="alert" className={styles.note}>{words.addressInventoryDraftUnavailable}<Button onClick={cancelDraft}>{words.addressInventoryCancel}</Button></div>}{previewBlock}</section>
  const data = inventory.data
  if (!data) return null
  const currentVersions = data.generation && data.revision && data.expectationVersion ? { generation: data.generation, revision: data.revision, expectationVersion: data.expectationVersion } : null
  const versions = frozenVersions ?? currentVersions
  const addresses = Array.isArray(data.addresses) ? data.addresses : []
  const editable = session.data?.role === 'admin' && data.status === 'ready' && versions !== null
  const changed = isApiError(updateExpectation.error) && updateExpectation.error.code === 'ADDRESS_INVENTORY_CHANGED'
  const draftAddressAvailable = editingAddress !== null && addresses.some((address) => address.id === editingAddress && address.state !== 'excluded')
  const refreshSnapshot = async () => {
    const result = await inventory.refetch()
    if (result.isSuccess && result.data) {
      cancelDraft()
      closeCheck()
    }
  }
  const saveExpectation = (addressId: string) => {
    if (!versions || updateExpectation.isPending) return
    const expectedIp = drafts[addressId] ?? ''
    if (expectedIp === '' && !clearRequests[addressId]) return
    updateExpectation.mutate({ addressId, input: { ...versions, expectedIp } }, {
      onSuccess: () => {
        setDrafts({})
        setClearRequests({})
        setFrozenVersions(null)
        setHasEdited(false)
        setEditingAddress(null)
      },
    })
  }
  const saveAddressCheck = () => {
    const address = addresses.find((item) => item.id === checkAddressId)
    if (!address || !checkFrozenVersions || historyVersion === null || !checks.isSuccess || data.status !== 'ready' || address.state !== 'confirmed' || !address.up || checks.isPending || saveCheck.isPending) return
    const timeoutMs = Number(checkDraft.timeoutMs)
    const ttlSeconds = Number(checkDraft.ttlSeconds)
    if (!Number.isInteger(timeoutMs) || timeoutMs < 1000 || timeoutMs > 30000 || !Number.isInteger(ttlSeconds) || ttlSeconds < 60 || ttlSeconds > 86400 || (checkKind === 'e4.country.v1' && !/^[A-Z]{2}$/.test(checkDraft.country))) return
    saveCheck.mutate({ expectedVersion: historyVersion, ...checkFrozenVersions, timeoutMs, ttlSeconds, ...(checkKind === 'e4.country.v1' ? { country: checkDraft.country } : {}) }, {
      onSuccess: (snapshot) => setCheckFrozenHistoryVersion(snapshot.versions[0]?.version ?? 0),
    })
  }
  return (
    <section className={`${styles.panel} ${styles.addressInventory}`} aria-labelledby="address-inventory-title">
      <h2 id="address-inventory-title" className={styles.panelTitle}>{words.addressInventoryTitle}</h2>
      <p className={styles.note}>{words.addressInventoryHint}</p>
      {previewBlock}
      <div className={styles.addressInventoryMeta} data-status={data.status}>
        <strong>{words.addressInventoryStatus[statusKey[data.status] ?? 'unknown']}</strong>
        {data.observedAt && <time dateTime={data.observedAt}>{words.addressInventoryObservedAt(data.observedAt)}</time>}
      </div>
      {hasDraft && (!editable || !draftAddressAvailable) && <div role="alert" className={styles.note}>
        {words.addressInventoryDraftUnavailable}
        <Button onClick={cancelDraft}>{words.addressInventoryCancel}</Button>
      </div>}
      {updateExpectation.error && <div role="alert" className={styles.note}>
        {changed ? words.addressInventoryChanged : failureText(updateExpectation.error, locale)}
        {changed && <Button disabled={inventory.isFetching} onClick={() => void refreshSnapshot()}>{words.addressInventoryRefresh}</Button>}
      </div>}
      {addresses.length === 0 ? <p className={styles.note} role="status">{words.addressInventoryEmpty}</p> : (
        <div className={styles.addressInventoryTable} role="table" aria-label={words.addressInventoryTitle}>
          <div className={styles.addressInventoryRow + ' ' + styles.addressInventoryHead} role="row">
            <span role="columnheader">{words.addressInventoryInterface}</span><span role="columnheader">{words.addressInventoryLocal}</span><span role="columnheader">{words.addressInventoryPublic}</span><span role="columnheader">{words.addressInventoryState}</span>
          </div>
          {addresses.map((address) => (
            <div className={styles.addressInventoryRow} role="row" key={address.id}>
              <span role="cell"><strong>{address.interface}</strong> · {words.addressInventoryKinds[address.kind] ?? words.addressInventoryKinds.unknown} · /{address.prefixLength} · {address.up ? words.addressInventoryUp : words.addressInventoryDown}<small> {words.addressInventoryId}: {address.id}</small></span>
              <span role="cell">{address.localIp || words.addressInventoryUnknown}</span>
              <span role="cell">{address.publicIp || words.addressInventoryUnknown}{address.expectedIp ? ` · ${words.addressInventoryExpected}: ${address.expectedIp}` : ''}</span>
              <span role="cell"><b data-state={address.state}>{words.addressInventoryStates[stateKey[address.state] ?? 'unverified']}</b>{address.reason ? ` — ${words.addressInventoryReasons[address.reason as keyof typeof words.addressInventoryReasons] ?? words.addressInventoryReasonUnknown}` : ''}
                {editable && address.state === 'confirmed' && address.up && <Button onClick={() => { setCheckAddressId(address.id); setCheckKind('e4.nat_ip.v1'); setCheckDraft({ timeoutMs: '5000', ttlSeconds: '3600', country: '' }); setCheckFrozenVersions(currentVersions); setCheckFrozenHistoryVersion(null); saveCheck.reset() }}>{words.addressInventoryChecks}</Button>}
                {editable && address.state !== 'excluded' && (editingAddress === null || editingAddress === address.id) && <span className={styles.addressInventoryEditor}>
                  <label>{words.addressInventoryExpectedIp}<input value={drafts[address.id] ?? address.expectedIp} disabled={updateExpectation.isPending} onChange={(event) => {
                    if (!hasEdited) { setFrozenVersions(currentVersions); setHasEdited(true); setEditingAddress(address.id) }
                    setClearRequests((current) => ({ ...current, [address.id]: false }))
                    setDrafts((current) => ({ ...current, [address.id]: event.target.value }))
                  }} /></label>
                  {(drafts[address.id] ?? address.expectedIp) !== '' && <Button disabled={updateExpectation.isPending} onClick={() => {
                    if (!hasEdited) { setFrozenVersions(currentVersions); setHasEdited(true); setEditingAddress(address.id) }
                    setClearRequests((current) => ({ ...current, [address.id]: true }))
                    setDrafts((current) => ({ ...current, [address.id]: '' }))
                  }}>{words.addressInventoryClear}</Button>}
                  {editingAddress === address.id && hasEdited && <Button disabled={updateExpectation.isPending} onClick={cancelDraft}>{words.addressInventoryCancel}</Button>}
                  <Button loading={updateExpectation.isPending} disabled={updateExpectation.isPending || changed || (drafts[address.id] ?? address.expectedIp) === address.expectedIp || ((drafts[address.id] ?? address.expectedIp) === '' && !clearRequests[address.id])} onClick={() => saveExpectation(address.id)}>{words.addressInventorySave}</Button>
                </span>}
              </span>
            </div>
          ))}
        </div>
      )}
      {checkAddressId && (() => {
        const address = addresses.find((item) => item.id === checkAddressId)
        if (!address || !editable || data.status !== 'ready' || address.state !== 'confirmed' || !address.up) return <div role="alert" className={styles.note}>{words.addressInventoryCheckChanged}<Button onClick={closeCheck}>{words.addressInventoryCheckClose}</Button></div>
        const changedCheck = isApiError(saveCheck.error) && saveCheck.error.code === 'IP_CHECK_CHANGED'
        const liveVersionsChanged = checkFrozenVersions !== null && currentVersions !== null && (checkFrozenVersions.generation !== currentVersions.generation || checkFrozenVersions.revision !== currentVersions.revision || checkFrozenVersions.expectationVersion !== currentVersions.expectationVersion)
        const liveHistoryVersion = checks.data?.versions[0]?.version ?? null
        const historyChanged = checkFrozenHistoryVersion !== null && liveHistoryVersion !== null && liveHistoryVersion !== checkFrozenHistoryVersion
        const timeoutMs = Number(checkDraft.timeoutMs)
        const ttlSeconds = Number(checkDraft.ttlSeconds)
        const invalid = !checks.isSuccess || historyVersion === null || liveVersionsChanged || historyChanged || !Number.isInteger(timeoutMs) || timeoutMs < 1000 || timeoutMs > 30000 || !Number.isInteger(ttlSeconds) || ttlSeconds < 60 || ttlSeconds > 86400 || (checkKind === 'e4.country.v1' && !/^[A-Z]{2}$/.test(checkDraft.country))
        return <section className={styles.panel} aria-labelledby="address-check-title">
          <h3 id="address-check-title" className={styles.panelTitle}>{words.addressInventoryCheckTitle} · {address.id}</h3>
          <p className={styles.note}>{words.addressInventoryCheckHint}</p>
          {changedCheck && <div role="alert" className={styles.note}>{words.addressInventoryCheckChanged}<Button disabled={inventory.isFetching} onClick={() => void refreshSnapshot()}>{words.addressInventoryRefresh}</Button></div>}
          {checks.isError && <div role="alert" className={styles.note}>{failureText(checks.error, locale)}</div>}
          <div className={styles.formRow}>
            <label>{words.addressInventoryCheckType}<select value={checkKind} disabled={saveCheck.isPending || !checks.isSuccess} onChange={(event) => { setCheckKind(event.target.value as NodeAddressCheck); setCheckDraft((current) => ({ ...current, country: '' })); setCheckFrozenHistoryVersion(null); saveCheck.reset() }}>{NODE_ADDRESS_CHECKS.map((kind) => <option key={kind} value={kind}>{kind}</option>)}</select></label>
            <label>{words.addressInventoryCheckTimeout}<input type="number" min={1000} max={30000} step={1} value={checkDraft.timeoutMs} disabled={saveCheck.isPending || !checks.isSuccess} onChange={(event) => { beginCheckEdit(); setCheckDraft((current) => ({ ...current, timeoutMs: event.target.value })) }} /></label>
            <label>{words.addressInventoryCheckTtl}<input type="number" min={60} max={86400} step={1} value={checkDraft.ttlSeconds} disabled={saveCheck.isPending || !checks.isSuccess} onChange={(event) => { beginCheckEdit(); setCheckDraft((current) => ({ ...current, ttlSeconds: event.target.value })) }} /></label>
            {checkKind === 'e4.country.v1' && <label>{words.addressInventoryCheckCountry}<input value={checkDraft.country} maxLength={2} disabled={saveCheck.isPending || !checks.isSuccess} onChange={(event) => { beginCheckEdit(); setCheckDraft((current) => ({ ...current, country: event.target.value.toUpperCase() })) }} /></label>}
          </div>
          {checks.data?.versions[0] && <Button disabled={!checks.isSuccess || saveCheck.isPending} onClick={() => {
            if (!checks.isSuccess || !checks.data?.versions[0]) return
            beginCheckEdit()
            setCheckDraft({ timeoutMs: String(checks.data.versions[0].timeoutMs), ttlSeconds: String(checks.data.versions[0].ttlSeconds), country: checks.data.versions[0].country ?? '' })
          }}>{words.addressInventoryCheckCopy}</Button>}
          {(liveVersionsChanged || historyChanged) && <div role="alert" className={styles.note}>{words.addressInventoryCheckChanged}<Button disabled={inventory.isFetching} onClick={() => void refreshSnapshot()}>{words.addressInventoryRefresh}</Button></div>}
          <div className={styles.versions}>
            <h4 className={styles.subTitle}>{words.addressInventoryCheckVersions}</h4>
            {!checks.isPending && checks.data?.versions.length === 0 && <p className={styles.note}>{words.addressInventoryCheckEmpty}</p>}
            {checks.data?.versions.map((version) => {
              const lastRun = version.lastRun
              const lastRunStatus = lastRun?.status === 'pass' && Date.parse(lastRun.expiresAt) <= now() ? 'stale' : lastRun?.status
              return <div className={styles.versionRow} key={version.version}><span>v{version.version} · {version.timeoutMs} ms · {version.ttlSeconds} s{version.country ? ` · ${version.country}` : ''}</span><small>{words.addressInventoryCheckObserve}</small>{lastRun && lastRunStatus && <small>{words.addressInventoryCheckLastRun(lastRunStatus, lastRun.observedAt, lastRun.expiresAt, lastRun.durationMs)}</small>}</div>
            })}
          </div>
          {invalid && <p className={styles.danger}>{words.addressInventoryCheckInvalid}</p>}
          <div className={styles.actions}><Button onClick={closeCheck}>{words.addressInventoryCheckClose}</Button><Button variant="primary" loading={saveCheck.isPending} disabled={invalid || saveCheck.isPending || checks.isPending || changedCheck || !checkFrozenVersions} onClick={saveAddressCheck}>{words.addressInventoryCheckSave}</Button></div>
        </section>
      })()}
    </section>
  )
}
