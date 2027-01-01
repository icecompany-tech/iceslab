import { useOpenSteps } from '@/ui/Step/useOpenSteps'
import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { getInstallCores, installInventoryKey } from '@/lib/domain/nodeCoreInstall'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { NodeCountry } from '@/contours/nodes/components/NodeCountry'
import { AddressInventory } from '@/contours/nodes/components/AddressInventory'
import { useDraftLeave } from '@/ui/Dialog/useDraftLeave'
import { NodeRoutes } from '@/contours/nodes/components/NodeRoutes'
import { NodeCoreInstallation } from '@/contours/nodes/components/NodeCoreInstallation'
import { CoreVersions } from '@/contours/nodes/components/CoreVersions'
import { CoresStep, EgressStep, HostsBlock, PolicyStep, ServiceStep } from '@/contours/nodes/components/NodeSteps'
import { coreVersionRefusal } from '@/lib/old/coreVersions'
import { SystemStrip } from '@/contours/nodes/components/SystemStrip'
import styles from '@/contours/nodes/components/nodes.module.css'
import { DICT } from '@/contours/nodes/dict'
import { useCascades, useDeleteNode, useNode, useNodeHosts, useRegions, useSyncStatus, useUpdateNode } from '@/contours/nodes/hooks/useNodes'
import { lastHostCheck, useSquads } from '@/lib/domain/squads'
import { draftErrors, draftOfNode, hostChanged, nodeUpdateBody, type NodeDraft } from '@/contours/nodes/lib/nodeBody'
import { nodeDeleteFacts } from '@/contours/nodes/lib/nodeDelete'
import { nodeHealth } from '@/lib/domain/overview'
import { useDict, useLocale } from '@/lib/i18n'
import { guardedLeave } from '@/lib/leaveGuard'
import { isApiError } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { hostSelectionRequired } from '@/lib/net/removalRefusal'
import { cascadeMemberships } from '@/lib/old/cascadeMembership'
import type { Node } from '@/lib/old/nodes'
import { policyFitRefusal } from '@/lib/old/nodePolicies'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { Command } from '@/ui/Command/Command'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Icon } from '@/ui/Icon/Icon'
import { Field, Input } from '@/ui/Field/Field'
import { QueryFailed, QueryFailedLine, QueryLoading } from '@/ui/QueryState/QueryState'
import { Segmented } from '@/ui/Segmented/Segmented'
import { Select } from '@/ui/Select/Select'
import { Step } from '@/ui/Step/Step'
import { useToast } from '@/ui/Toast/useToast'

const UNINSTALL = 'bash <(curl -fsSL https://raw.githubusercontent.com/icecompany-tech/iceslab/main/scripts/install-iceslab-node.sh) --uninstall'

type Tab = 'settings' | 'routes'
type StepId = 'cores' | 'egress' | 'policy' | 'limits' | 'service'

function NodeForm({ node }: { node: Node }) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const toast = useToast()
  const navigate = useNavigate()
  const update = useUpdateNode(node.id)
  const remove = useDeleteNode()
  const regions = useRegions()
  const cascades = useCascades()
  const health = nodeHealth(node.status)
  const sync = useSyncStatus(node.id, true)
  const [initial, setInitial] = useState<NodeDraft>(() => draftOfNode(node))
  const [draft, setDraft] = useState<NodeDraft>(initial)
  const [tab, setTab] = useState<Tab>('settings')
  const steps = useOpenSteps<StepId>()
  const inventory = useQuery({ queryKey: installInventoryKey(locale), queryFn: () => getInstallCores(locale),
    enabled: steps.isOpen('cores'), retry: false })
  const [refusal, setRefusal] = useState<string | null>(null)
  const [versionsRefused, setVersionsRefused] = useState<string[] | null>(null)
  const [asking, setAsking] = useState(false)
  const [removeRefusal, setRemoveRefusal] = useState<string | null>(null)
  const patch = (next: Partial<NodeDraft>) => setDraft((d) => ({ ...d, ...next }))
  const body = nodeUpdateBody(initial, draft, node)
  const errors = draftErrors(draft)
  const changed = Object.keys(body).length > 0
  const member = cascadeMemberships(cascades.data?.cascades ?? []).get(node.id)
  const directDeleteFacts = nodeDeleteFacts(node)
  const blocked = directDeleteFacts?.blocked ?? (member ? [member.cascade.name] : [])
  const cascadeUnknown = directDeleteFacts === null && (!cascades.data || cascades.isError)
  const nodeHosts = useNodeHosts(node.id)
  const squads = useSquads()
  const lastOf = lastHostCheck(nodeHosts.data?.hosts.map((h) => h.id), squads.data)
  const currentSync = sync.isSuccess && health === 'ok' && sync.data.online ? sync.data : null
  const leave = useDraftLeave(changed || update.isPending, update.isPending)
  const degraded = node.status === 'degraded'
  const linkDown = health === 'problem' && !degraded
  const coreError = (health === 'ok' || degraded) ? node.lastInboundSyncError : null
  const regionWarning = regions.isPending
    ? words.regionsLoading
    : regions.isError
      ? <>{words.regionsFailed}. <button type="button" className={styles.textButton} onClick={() => void regions.refetch()}>{words.retry}</button></>
      : undefined
  const knownRegion = regions.data?.regions.some((region) => region.id === draft.regionId) ?? false
  const regionOptions = [
    { value: '', label: words.regionNone },
    ...(draft.regionId && !knownRegion ? [{ value: draft.regionId, label: draft.regionId }] : []),
    ...(regions.data?.regions ?? []).map((region) => ({ value: region.id, label: region.name })),
  ]

  const save = () => {
    setRefusal(null)
    setVersionsRefused(null)
    update.mutate(body, {
      onSuccess: () => {
        setInitial(draft)
        toast.show(words.saved)
      },
      onError: (err) => {
        const lines = coreVersionRefusal(err)
        if (lines) {
          setVersionsRefused(lines)
          steps.reveal('cores')
        } else {
          const policy = policyFitRefusal(err)
          const policyMismatch = policy ?? (isApiError(err) && err.status === 409 && err.code === 'POLICY_DOES_NOT_FIT_NODE' ? { message: null } : null)
          if (policyMismatch) {
            steps.reveal('policy')
            setRefusal(policyMismatch.message ?? words.policyFitRefused)
          } else setRefusal(failureText(err, locale))
        }
      },
    })
  }

  return (
    <div className={styles.page}>
      <header className={styles.createHead}>
        <Button aria-label={words.prevPage} onClick={() => guardedLeave(() => void navigate('/nodes'))}><Icon name="chevronLeft" /></Button>
        <h1 className={styles.pageTitle}>{node.name}</h1>
        <span className={styles.subhead}>{node.address}</span>
        <div className={styles.actions}>
          <Segmented<Tab> label={words.tabLabel} value={tab} onChange={setTab} options={[{ value: 'settings', label: words.tabs.settings }, { value: 'routes', label: words.tabs.routes }]} />
          {tab === 'settings' && <>
            <Button size="md" onClick={() => { setDraft(initial); setRefusal(null); setVersionsRefused(null) }} disabled={!changed || update.isPending}>{words.cancel}</Button>
            <Button size="md" variant="primary" disabled={!changed || Object.keys(errors).length > 0} loading={update.isPending} onClick={save}>{words.save}</Button>
          </>}
        </div>
      </header>
      {tab === 'routes' ? (
        <NodeRoutes node={node} />
      ) : (
        <>
          <SystemStrip node={node} />
            <AddressInventory key={node.id} nodeId={node.id} />
          <NodeCoreInstallation node={node} />
          {linkDown && <Banner tone="danger" title={words.statusWord[node.status] ?? node.status}>{node.lastStatusMessage ? words.unreachableBody(node.lastStatusMessage) : words.unreachableNoMessage}</Banner>}
          {linkDown && <p className={styles.note}>{words.linkDownBody}</p>}
          {health === 'unverified' && <Banner title={words.unverifiedTitle}>{words.unverifiedBody}</Banner>}
          {degraded && !coreError && <Banner title={words.statusWord.degraded}>{node.lastStatusMessage}</Banner>}
          {coreError && (
            <Banner tone="danger" title={words.coreRefusedTitle}>
              {words.coreRefusedBody}
              <pre className={styles.coreAnswer}>{coreError.message}</pre>
            </Banner>
          )}
          {sync.isError && <QueryFailedLine retryLabel={words.retry} onRetry={() => void sync.refetch()}>{words.syncUnknown}</QueryFailedLine>}
          {currentSync && !coreError && (currentSync.applied
            ? <p className={styles.note} role="status">{words.syncApplied}</p>
            : <Banner title={words.notApplied}>{words.notAppliedBody}</Banner>)}
          <section className={styles.editBasics + " " + styles.panel}>
            <h2 className={styles.panelTitle}>{words.basics}</h2>
            <div className={styles.formRow}>
              <Field label={words.name} error={errors.name ? words.nameRequired : undefined}>{(a11y) => <Input {...a11y} value={draft.name} onChange={(e) => patch({ name: e.target.value })} />}</Field>
              <NodeCountry value={draft.countryCode} onChange={(countryCode) => patch({ countryCode })} />
              <Field label={words.host} error={errors.host ? words.hostRequired : undefined}>{(a11y) => <Input {...a11y} value={draft.host} onChange={(e) => patch({ host: e.target.value })} />}</Field>
              <Field label={words.port} error={errors.port ? words.portBad : undefined}>{(a11y) => <Input {...a11y} inputMode="numeric" value={draft.port} onChange={(e) => patch({ port: e.target.value })} />}</Field>
            </div>
            {hostChanged(initial, draft) && <Banner title={words.addressChange}>{words.addressChangeBody}</Banner>}
          </section>
          <section className={styles.createSettings}>
          <header><h2 className={styles.panelTitle}>{words.nodeSettings}</h2><p className={styles.note}>{words.editSteps}</p></header>
          <Step title={words.coresTitle} open={steps.isOpen('cores')} onToggle={() => steps.toggle('cores')} value={(node.engines ?? node.intendedEngines ?? []).join(', ') || '-'}>
            <CoresStep node={node} versions={draft.coreVersions}>{selected => <>
              {node.coreVersions !== undefined && selected !== 'tproxy-server' && <CoreVersions selected={selected} value={draft.coreVersions}
                onChange={(coreVersions) => patch({ coreVersions })} refusal={versionsRefused} arch={node.cores?.arch} />}
              {inventory.data?.some(row => row.id === selected && row.capabilities?.recipe) && <Button onClick={() => guardedLeave(() =>
                void navigate('/core-releases/' + selected + '?node=' + encodeURIComponent(node.id)))}>{locale === 'ru' ? 'Рецепт для этой ноды' : 'Recipe for this node'}</Button>}
            </>}
            </CoresStep>
          </Step>
          <EgressStep node={node} open={steps.isOpen('egress')} onToggle={() => steps.toggle('egress')} memberName={member?.cascade.name ?? null} cascadesKnown={cascades.data !== undefined} />
          <PolicyStep node={node} value={draft.policyId} onChange={(policyId) => patch({ policyId })} open={steps.isOpen('policy')} onToggle={() => steps.toggle('policy')} />
          <Step optional title={words.limits} open={steps.isOpen('limits')} onToggle={() => steps.toggle('limits')} value={draft.domain || '-'}>
            <div className={styles.limitFields}>
              <Field label={words.domain} error={errors.domain ? words.domainBad : undefined} hint={words.domainHint}>{(a11y) => <Input {...a11y} value={draft.domain} onChange={(e) => patch({ domain: e.target.value })} />}</Field>
              <Field label={words.region} hint={regionWarning ?? words.regionHint} warning={regionWarning}>{(a11y) => <Select {...a11y} value={draft.regionId} onChange={(e) => patch({ regionId: e.target.value })} options={regionOptions} />}</Field>
              <Field label={words.multiplier} error={errors.multiplier === 'required' ? words.multiplierRequired : errors.multiplier ? words.multiplierBad : undefined} hint={words.multiplierHint}>{(a11y) => <Input {...a11y} inputMode="decimal" value={draft.multiplier} onChange={(e) => patch({ multiplier: e.target.value })} />}</Field>
              <Field label={words.maxUsers} error={errors.maxUsers ? words.maxUsersBad : undefined} hint={words.maxUsersHint}>{(a11y) => <Input {...a11y} inputMode="numeric" value={draft.maxUsers} onChange={(e) => patch({ maxUsers: e.target.value })} />}</Field>
            </div>
          </Step>
          <Step optional title={words.service} open={steps.isOpen('service')} onToggle={() => steps.toggle('service')}>
            <ServiceStep node={node} />
          </Step>
          </section>
          <HostsBlock node={node} />
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.deleteTitle}</h2>
            {blocked.length > 0 ? (
              <Banner title={words.deleteRun} action={member ? <Link className={styles.linkPlain} to={`/cascades/${member.cascade.id}`}>{words.openCascade}</Link> : undefined}>
                {words.deleteLocked(blocked.join(', '))}
              </Banner>
            ) : cascadeUnknown ? (
              cascades.isError
                ? <QueryFailedLine retryLabel={words.retry} onRetry={() => void cascades.refetch()}>{words.deleteCascadesUnknown}</QueryFailedLine>
                : <Banner>{words.deleteCascadesUnknown}</Banner>
            ) : lastOf === null ? (
              <Banner title={words.deleteRun}>{words.deleteSquadsUnknown}</Banner>
            ) : lastOf.length > 0 ? (
              <Banner title={words.deleteRun}>{words.deleteLastHost(lastOf.join(', '))}</Banner>
            ) : (
              <div>
                <Button variant="danger" onClick={() => setAsking(true)}>
                  {words.deleteRun}
                </Button>
              </div>
            )}
          </section>
          {refusal && <Banner tone="danger" title={words.policyRefused}>{refusal}</Banner>}

        </>
      )}
      {leave}
      {asking && (
        <Confirm
          title={words.deleteConfirmTitle(node.name)}
          labels={{ confirm: words.deleteRun, cancel: words.cancel }}
          state={{ busy: remove.isPending, error: removeRefusal ?? (remove.error ? failureText(remove.error, locale) : null) }}
          onClose={() => { if (!remove.isPending) { setRemoveRefusal(null); setAsking(false) } }}
          onConfirm={() => {
            setRemoveRefusal(null)
            remove.mutate(node.id, {
              onSuccess: () => {
                toast.show(words.deleted(node.name))
                void navigate('/nodes')
              },
              onError: (err) => {
                const affected = hostSelectionRequired(err)
                if (affected) {
                  const labels = affected.map((id) => squads.data?.find((squad) => squad.id === id)?.name ?? id).join(', ')
                  setRemoveRefusal(words.deleteLastHost(labels))
                }
              },
            })
          }}
        >
          {words.deleteConfirmBody}
          <Command text={UNINSTALL} copyLabel={words.copy} copiedLabel={words.copied} />
        </Confirm>
      )}
    </div>
  )
}

export default function NodeEditPage() {
  const { id = '' } = useParams()
  const words = useDict(DICT)
  const { locale } = useLocale()
  const navigate = useNavigate()
  const node = useNode(id)
  if (node.isPending) return <QueryLoading label={words.loading} />
  if (node.isError && !node.data) return <QueryFailed title={words.failedTitle} body={failureText(node.error, locale)} retryLabel={words.retry} onRetry={() => void node.refetch()} />
  if (!node.data) return <QueryFailed title={words.goneTitle} body={words.goneBody} retryLabel={words.backToList} onRetry={() => void navigate('/nodes')} />
  return <>
    {node.isRefetchError && <QueryFailedLine retryLabel={words.retry} onRetry={() => void node.refetch()}>{words.nodeStale}</QueryFailedLine>}
    <NodeForm key={node.data.id} node={node.data} />
  </>
}
