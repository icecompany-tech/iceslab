import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { DeleteWindow, EntryAskWindow } from '@/contours/cascades/components/CascadeWindows'
import { EmptyCascadeFlow } from '@/contours/cascades/components/EmptyCascadeFlow'
import { EntryStep } from '@/contours/cascades/components/EntryStep'
import { ExitStep } from '@/contours/cascades/components/ExitStep'
import { LinkStep } from '@/contours/cascades/components/LinkStep'
import { PushPanel, SubscribersPanel, TunnelsPanel } from '@/contours/cascades/components/SidePanels'
import RegionalPoolPanel from '@/contours/cascades/components/RegionalPoolPanel'
import { TransitStep } from '@/contours/cascades/components/TransitStep'
import styles from '@/contours/cascades/components/cascades.module.css'
import { DICT } from '@/contours/cascades/dict'
import { useCascadeForm, type CascadeForm, type StepId } from '@/contours/cascades/hooks/useCascadeForm'
import { useCascadeStatus, useCascadesList, useFleet } from '@/contours/cascades/hooks/useCascades'
import { MAX_LINKS, MAX_POSITIONS, directionEmpty, directionVia, chainEntryList } from '@/contours/cascades/lib/cascadeForm'
import { exitSelection, type Blocker } from '@/contours/cascades/lib/draft'
import { buildFlow } from '@/contours/cascades/lib/flow'
import { refusalCount } from '@/contours/cascades/lib/refusal'
import { useDict, useLocale } from '@/lib/i18n'
import { useSession } from '@/lib/auth/session'
import { failureText } from '@/lib/net/messages'
import { cascadeStatusView } from '@/lib/old/cascadeStatus'
import type { Cascade } from '@/lib/old/cascades'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { CascadeFlow } from '@/ui/CascadeFlow/CascadeFlow'
import { Field, Input, RequiredHint } from '@/ui/Field/Field'
import { Icon } from '@/ui/Icon/Icon'
import { HopMeter } from '@/ui/HopMeter/HopMeter'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import { Step } from '@/ui/Step/Step'
import { Switch } from '@/ui/Switch/Switch'

function blockerWords(blocker: Blocker, words: typeof DICT.ru): string {
  switch (blocker.kind) {
    case 'name':
      return words.blockerName
    case 'distinct':
      return words.blockerDistinct
    case 'entry':
      return words.blockerEntry
    case 'transit':
      return words.blockerTransit
    case 'direction':
      return words.blockerDirection
    case 'emptyDirection':
      return words.directionEmpty(blocker.direction)
    case 'outboundTaken':
      return words.outboundTaken(blocker.direction)
    case 'links':
      return words.tooManyLinks(blocker.links, MAX_LINKS)
    case 'legacy':
      return words.blockerLegacy(blocker.node, blocker.values.join(', '))
    case 'notCarried':
      return words.entryNotCarried(blocker.protocol, chainEntryList())
  }
}

function RefusalTop({ form }: { form: CascadeForm }) {
  const words = useDict(DICT)
  const { refusal, failure } = form
  if (failure) return <Banner tone="danger">{failure}</Banner>
  if (!refusal) return null
  switch (refusal.kind) {
    case 'otherCascade':
      return (
        <Banner
          tone="danger"
          action={
            refusal.taken.cascadeId ? (
              <Link className={styles.link} to={`/cascades/${refusal.taken.cascadeId}`}>
                {words.otherCascadeOpen}
              </Link>
            ) : undefined
          }
        >
          {words.otherCascade(refusal.taken.nodeName, refusal.taken.cascadeName)}
        </Banner>
      )
    case 'moved':
      return <Banner tone="danger">{words.positionMoved(refusal.position, refusal.stored)}</Banner>
    case 'shape':
      return <Banner tone="danger">{refusal.message}</Banner>
    case 'cells':
    case 'direction':
    case 'entryChain':
    case 'entryChange':
    case 'entryNodes':
    case 'policyGone':
    case 'ports':
    case 'tags':
    case 'underlay':
      return <Banner tone="danger">{words.refusalTop(refusalCount(refusal))}</Banner>
    case 'gre':
      return <Banner tone="danger">{words.greRefusal(refusal.code)}</Banner>
  }
}

function Steps({ form }: { form: CascadeForm }) {
  const words = useDict(DICT)
  const { draft, refusal } = form
  const step = (id: StepId) => ({ open: form.isStepOpen(id), onToggle: () => form.toggleStep(id) })
  const refusedAt = (kinds: readonly string[]) => (refusal && kinds.includes(refusal.kind) ? <span className={styles.danger}>{words.refusalTop(refusalCount(refusal))}</span> : null)
  const entryNames = form.entryIds.map(form.nodeName).join(', ')
  const countries = draft.directions.map((d) => d.countryCode).filter(Boolean).join(', ') || words.notPicked
  const legs = draft.pools.length + draft.directions.filter((d) => !directionEmpty(d)).length - 1
  const { missing, policy, autoAvailable } = exitSelection(draft.pools, draft.directions)
  const entryMissing = form.cascade === null && form.entryIds.length === 0
  const exitMissing = form.cascade === null && draft.directions.some(directionEmpty)
  const autoSummary = policy ? words.exitAutoPolicy : draft.autoProfile ? autoAvailable && draft.enabled ? words.summaryOn : words.summarySaved : words.summaryOff
  const autoHint = policy ? words.autoPolicyOnly : missing === 'entry' ? words.autoNeedsEntry : missing === 'transit' ? words.blockerTransit : autoAvailable ? words.autoProfileHint : words.autoNeedsTwo
  const exitNames = draft.directions.flatMap((d) => d.nodeIds).filter(Boolean).map(form.nodeName).join(', ')
  return (
    <>
      <Step title={words.stepEntry} value={refusedAt(['entryChain', 'policyGone']) ?? (entryMissing ? <RequiredHint /> : entryNames ? `${entryNames}, ${draft.pools[0]?.entryProtocol ?? ''}` : words.notPicked)} {...step('entry')}>
        {entryMissing && <RequiredHint />}
        <EntryStep form={form} />
      </Step>
      <Step optional title={words.stepTransit} value={draft.pools.length > 1 ? words.summaryHops(draft.pools.length - 1) : words.noTransitSummary} {...step('transit')}>
        <TransitStep form={form} />
      </Step>
      <Step title={words.stepExit} value={refusedAt(['direction', 'tags']) ?? (exitMissing ? <RequiredHint /> : countries)} {...step('exit')}>
        {exitMissing && <RequiredHint />}
        <ExitStep form={form} />
      </Step>
      <Step optional title={words.stepLink} value={refusedAt(['cells', 'ports', 'underlay']) ?? words.summaryLegs(Math.max(legs, 0))} {...step('link')}>
        <LinkStep form={form} />
      </Step>
      <Step optional title={words.stepSubscription} value={autoSummary} {...step('subscription')}>
        <div className={styles.switches}>
          {form.cascade === null && <Switch label={words.stateLabel} checked={draft.enabled} onChange={enabled => form.patch({enabled})} />}
          <Switch label={words.hideHops} checked={draft.hideHops} onChange={(hideHops) => form.patch({ hideHops })} />
          <p className={styles.note}>{exitNames ? words.hideHopsNamed(exitNames) : words.hideHopsHint}</p>
          {!policy && <Switch label={words.autoProfile} checked={draft.autoProfile} disabled={!autoAvailable && !draft.autoProfile} onChange={(autoProfile) => form.patch({ autoProfile })} />}
          <p className={styles.note}>{autoHint}</p>
        </div>
      </Step>
    </>
  )
}

function Form({ cascade, cascades, fields, nodes }: Parameters<typeof useCascadeForm>[0]) {
  const words = useDict(DICT)
  const session = useSession()
  const navigate = useNavigate()
  const form = useCascadeForm({ cascade, cascades, fields, nodes })
  const [deleting, setDeleting] = useState(false)
  const { draft } = form
  const status = useCascadeStatus(cascade?.id ?? '', cascade !== null && cascade.enabled)
  const push = cascadeStatusView(status.data)
  const flow = buildFlow({ pools: draft.pools, directions: draft.directions, enabled: draft.enabled, autoProfile: draft.autoProfile, nodeById: form.nodeById, outboundById: form.outbounds.data ? new Map(form.outbounds.data.outbounds.map((o) => [o.id, o])) : null, ...(status.data ? { hops: status.data.hops } : {}) }, words)
  const hops = draft.pools.filter(pool => pool.nodeIds.some(Boolean)).length + Number(draft.directions.some(d => !directionEmpty(d)))
  const [exit] = draft.directions
  const emptyPath = cascade === null && hops === 0 && draft.pools.length === 1 &&
    draft.pools[0]?.entryProtocol === 'xray' && draft.directions.length === 1 &&
    exit && !exit.countryCode && directionVia(exit) === 'pool' && flow.links[0]?.tone === 'pending'
  const saveWord = cascade === null ? words.create : draft.enabled ? words.saveLive : words.saveOff
  return (
    <div className={`${styles.page} ${styles.formPage}`}>
      <div className={styles.toolbar}>
        <div className={styles.chips}>
          <Link className={styles.back} to="/cascades" aria-label={words.crumbs} title={words.crumbs}><Icon name="chevronLeft" /></Link>
          <h1 className={styles.pageTitle}>{cascade?.name ?? words.newTitle}</h1>
          <span className={styles.note}>{words.formHint}</span>
        </div>
        <div className={styles.actions}>
          {!form.untouched && cascade !== null && <span className={styles.amber}>{words.unsaved}</span>}
          {cascade !== null && (
            <Button variant="danger" onClick={() => setDeleting(true)}>
              {words.deleteAction}
            </Button>
          )}
          <Button size="md" onClick={() => void navigate('/cascades')}>{words.cancel}</Button>
          <Button size="md" icon={cascade === null ? <Icon name="plus" /> : undefined} variant="primary" loading={form.saving} disabled={form.blocker !== null || form.untouched || form.serverChanged} onClick={form.save}>
            {saveWord}
          </Button>
        </div>
      </div>

      <RefusalTop form={form} />
      {push.kind === 'broken' && <Banner tone="danger" title={words.brokenBanner}>{push.broken}</Banner>}
      {cascade !== null && !draft.enabled && <Banner tone="info">{words.offNote}</Banner>}
      <section className={styles.scheme} data-empty={emptyPath ? true : undefined}>
        <header><h2>{words.scheme}</h2><HopMeter size={emptyPath ? 'md' : 'sm'} count={hops} max={MAX_POSITIONS} label={words.hopMeter(hops, MAX_POSITIONS)} /><small>{words.chainHint}</small></header>
        {emptyPath && flow.links[0] ? (
          <EmptyCascadeFlow label={words.flowLabel(draft.name)} protocol={flow.links[0].over} />
        ) : (
          <CascadeFlow label={words.flowLabel(draft.name)} columns={flow.columns} links={flow.links} {...(flow.legend ? { legend: flow.legend } : {})} />
        )}
      </section>
      <div className={styles.columns}>
        <div className={styles.left}>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.basics}</h2>
            <Field requiredValue={cascade === null ? draft.name : undefined} label={words.name} hint={words.nameHint}>{(a11y) => <Input {...a11y} autoFocus={cascade === null} value={draft.name} onChange={(e) => form.patch({ name: e.target.value })} />}</Field>
            {cascade !== null && <><Switch label={words.stateLabel} checked={draft.enabled} onChange={(enabled) => form.patch({ enabled })} />
            <p className={styles.note}>{words.stateHint}</p></>}
          </section>
          <section className={styles.chainSteps}><header><h2>{words.chainTitle}</h2><p className={styles.note}>{words.chainHelp}</p></header><Steps form={form} /></section>
          {form.serverChanged && <p className={styles.formBlocker}>{words.serverChanged}</p>}
          {form.blocker && draft.name.trim() && !form.untouched && <p className={styles.formBlocker}>{blockerWords(form.blocker, words)}</p>}
        </div>
        <div className={styles.right}>
          <SubscribersPanel form={form} />
          {cascade !== null && session.data?.role === 'admin' && <RegionalPoolPanel cascade={cascade} nodes={nodes} editable={form.untouched} />}
          {cascade !== null && <PushPanel form={form} cascade={cascade} />}
          {cascade !== null && <TunnelsPanel form={form} cascade={cascade} />}
        </div>
      </div>
      <EntryAskWindow form={form} />
      {deleting && cascade !== null && <DeleteWindow cascade={cascade} onClose={() => setDeleting(false)} onDeleted={() => void navigate('/cascades')} />}
    </div>
  )
}

export default function CascadeFormPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const { id } = useParams()
  const cascades = useCascadesList()
  const fleet = useFleet()
  if (cascades.isError) return <QueryFailed title={words.failedTitle} body={failureText(cascades.error, locale)} retryLabel={words.retry} onRetry={() => void cascades.refetch()} />
  if (fleet.isError) return <QueryFailed title={words.nodesFailedTitle} body={failureText(fleet.error, locale)} retryLabel={words.retry} onRetry={() => void fleet.refetch()} />
  if (!cascades.data || !fleet.data) return <QueryLoading label={words.loading} />
  const list: readonly Cascade[] = cascades.data.cascades
  const cascade = id ? (list.find((c) => c.id === id) ?? null) : null
  if (id && !cascade) {
    return (
      <div className={styles.empty}>
        <h2 className={styles.emptyTitle}>{words.gone}</h2>
        <p>{words.goneBody}</p>
        <Link className={styles.link} to="/cascades">
          {words.backToList}
        </Link>
      </div>
    )
  }
  return <Form key={id ?? 'new'} cascade={cascade} cascades={list} fields={cascades.data.fields} nodes={fleet.data.nodes} />
}
