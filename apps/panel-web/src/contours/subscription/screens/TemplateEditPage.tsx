import { useQuery } from '@tanstack/react-query'
import { useRef, useState } from 'react'
import { Link, useLocation, useNavigate, useParams } from 'react-router-dom'
import styles from '@/contours/subscription/components/subscription.module.css'
import { DICT } from '@/contours/subscription/dict'
import { useTemplateRevisions } from '@/contours/subscription/hooks/useTemplateRevisions'
import { runDryRun, useDeleteTemplate, useDryRun, useRestoreTemplate, useRules, useSaveTemplate, useTemplates } from '@/contours/subscription/hooks/useSubscription'
import { dryRunFacts, dryRunForBody, nodesInNoGroup, rulesUsingTemplate, saveAfterRun, singleFlight, templateActions, templateEditGate, templateEditorFacts, templateSavePatch, type ImportFacts } from '@/contours/subscription/lib/templateFacts'
import { fmtDateTime } from '@/lib/format'
import { useDict, useLocale } from '@/lib/i18n'
import { isApiError } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { isNotImplemented, listTemplates, readTemplatePreview, templateBodyLanguage, templateFormat, templateRefusal, type SubscriptionTemplate, type TemplateDryRun, type TemplateType } from '@/lib/old/subscriptionTemplates'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { Editor } from '@/ui/CodeArea/Editor'
import { Icon } from '@/ui/Icon/Icon'
import view from '@/contours/subscription/components/templates.module.css'
import { TEMPLATE_WORDS, templateOrder, templateStarter } from '@/contours/subscription/templateWords'
import { Confirm } from '@/ui/Dialog/Confirm'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import { useToast } from '@/ui/Toast/useToast'

type Ask = 'restore' | 'delete' | 'reload' | null

function Form({ template, imported }: { template: SubscriptionTemplate | null; imported: ImportFacts | null }) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const t = useDict(TEMPLATE_WORDS)
  const codePanel = useRef<HTMLElement>(null)
  const [showDefaultHistory, setShowDefaultHistory] = useState(false)
  const historyPanel = useRef<HTMLDivElement>(null)
  const toast = useToast()
  const navigate = useNavigate()
  const isNew = template === null
  const [type, setType] = useState<TemplateType | null>(template?.type ?? (imported ? imported.type : 'xray-json-array'))
  const [name, setName] = useState(template?.name ?? imported?.name ?? '')
  const [body, setBody] = useState(template?.body ?? imported?.body ?? templateStarter('xray-json-array'))
  const [stored, setStored] = useState<SubscriptionTemplate | null>(template)
  const [invalid, setInvalid] = useState<{ line: number | null; column: number | null; message: string } | null>(null)
  const [nameTaken, setNameTaken] = useState(false)
  const [failure, setFailure] = useState<string | null>(null)
  const [conflict, setConflict] = useState(false)
  const [run, setRun] = useState<{ type: TemplateType; body: string; result: TemplateDryRun } | null>(imported?.checked && imported.type ? { type: imported.type, body: imported.body, result: imported.checked } : null)
  const [saving, setSaving] = useState(false)
  const [once] = useState(() => singleFlight())
  const [ask, setAsk] = useState<Ask>(null)
  const [askError, setAskError] = useState<string | null>(null)
  const dryRun = useDryRun()
  const save = useSaveTemplate(stored?.id ?? null, type ?? 'mihomo')
  const restore = useRestoreTemplate(stored?.id ?? '')
  const remove = useDeleteTemplate(stored?.id ?? '')
  const rules = useRules()

  const dirty = isNew ? name.trim() !== '' || (type !== null && body !== templateStarter(type)) : stored !== null && (name.trim() !== stored.name || body !== stored.body)
  const facts = templateEditorFacts({ isNew, isDefault: stored?.isDefault ?? false, name, body, dirty })
  const currentRun = run?.type === type ? dryRunForBody(run.result, run.body, body) : null
  const dry = dryRunFacts(currentRun)
  const sample = useQuery({
    queryKey: ['template-sample', stored?.id, stored?.currentRevision],
    queryFn: () => readTemplatePreview(stored!.id),
    enabled: Boolean(stored?.currentRevision && body === stored.body && !currentRun),
    retry: false,
  })
  const rendered = dry ? dry.rendered : stored && body === stored.body && sample.data?.currentRevision === stored.currentRevision ? sample.data?.rendered : undefined
  const formBusy = saving || dryRun.isPending || restore.isPending || remove.isPending
  const actions = templateActions({ isDefault: stored?.isDefault ?? false })
  const usedBy = stored ? rulesUsingTemplate(stored, rules.isError ? undefined : rules.data?.rules) : null

  const clear = () => {
    setInvalid(null)
    setFailure(null)
  }
  const applySaved = (fresh: SubscriptionTemplate) => {
    setName(fresh.name)
    setBody(fresh.body)
    setStored(fresh)
    setNameTaken(false)
    setConflict(false)
    setRun(null)
    clear()
  }
  const history = useTemplateRevisions(stored?.id, dirty, formBusy || ask !== null, applySaved)
  const busy = formBusy || history.restoring || Boolean(history.preview)
  const canSave = facts.canSave && !busy && !nameTaken && !invalid && !conflict && type !== null && dry?.canSave !== false && (imported === null || dry !== null)
  const stale = (error: unknown) => {
    if (!isApiError(error) || error.code !== 'TEMPLATE_REVISION_CONFLICT') return false
    setConflict(true)
    history.refresh()
    return true
  }
  const runNow = () => {
    if (busy || !type) return
    clear()
    setRun(null)
    dryRun.mutate(
      { type, body },
      {
        onSuccess: (result) => setRun({ type, body, result }),
        onError: (err) => {
          const refusal = templateRefusal(err)
          if (refusal?.code === 'TEMPLATE_INVALID') {
            setInvalid({ line: refusal.line ?? null, column: refusal.column ?? null, message: refusal.message ?? words.invalidNoMessage })
            return
          }
          setFailure(isNotImplemented(err) ? words.dryRunAbsent : `${words.dryRunFailed}: ${failureText(err, locale)}`)
        },
      },
    )
  }
  const attemptSave = () => {
    if (!canSave || !type) return
    clear()
    // One run and one save per press, a double click included.
    void once(async () => {
      setSaving(true)
      try {
        const outcome = await saveAfterRun({
          shown: currentRun,
          runDry: () => runDryRun({ type, body }),
          onRun: (result) => setRun({ type, body, result }),
          notImplemented: isNotImplemented,
          save: () => {
            const patch = templateSavePatch(stored, name, body) ?? {}
            return save.mutateAsync({ ...patch, fullName: name.trim(), fullBody: body, ...(stored?.currentRevision === undefined ? {} : { expectedCurrentRevision: stored.currentRevision }) })
          },
        })
        // Refused by the run: nothing went, the verdict and its reason are on screen.
        if (outcome.kind === 'refused') return
        const note = outcome.note === 'not-here' ? words.savedNoRunHere : outcome.note === 'no-answer' ? words.savedRunNoAnswer : words.saved
        toast.show(note, outcome.note ? 'partial' : 'done')
        if (isNew) void navigate(`/subscription/templates/${outcome.result.id}`, { replace: true })
        else {
          setName(outcome.result.name)
          setBody(outcome.result.body)
          setStored(outcome.result)
          history.refresh()
        }
      } catch (err) {
        if (stale(err)) return
        const refusal = templateRefusal(err)
        // A contract refusal stays at its place: the line by the body, a taken name by the name.
        if (refusal?.code === 'TEMPLATE_INVALID') setInvalid({ line: refusal.line ?? null, column: refusal.column ?? null, message: refusal.message ?? words.invalidNoMessage })
        else if (refusal?.code === 'TEMPLATE_NAME_TAKEN') setNameTaken(true)
        else if (refusal?.code === 'TEMPLATE_DEFAULT_PROTECTED') setFailure(words.defaultKeepsName)
        else setFailure(failureText(err, locale))
      } finally {
        setSaving(false)
      }
    })
  }
  const confirmRestore = () => {
    setAskError(null)
    restore.mutate(stored?.currentRevision, {
      onSuccess: (fresh) => {
        applySaved(fresh)
        setAsk(null)
        history.refresh()
        toast.show(words.restored)
      },
      onError: (err) => {
        if (stale(err)) setAsk(null)
        else setAskError(templateRefusal(err)?.code === 'TEMPLATE_NOT_DEFAULT' ? words.notDefault : failureText(err, locale))
      },
    })
  }
  const confirmReload = async () => {
    setAskError(null)
    setSaving(true)
    try {
      const latest = (await listTemplates()).templates.find(t => t.id === stored?.id)
      if (!latest) { setAskError(words.templateGone); return }
      applySaved(latest)
      history.refresh()
      setAsk(null)
    } catch (error) {
      setAskError(failureText(error, locale))
    } finally {
      setSaving(false)
    }
  }
  const confirmDelete = () => {
    setAskError(null)
    remove.mutate(undefined, {
      onSuccess: () => {
        toast.show(words.templateDeleted)
        void navigate('/subscription/templates')
      },
      onError: (err) => setAskError(templateRefusal(err)?.code === 'TEMPLATE_DEFAULT_PROTECTED' ? words.defaultProtected : failureText(err, locale)),
    })
  }
  const lineWords = invalid ? (invalid.line && invalid.column ? words.invalidAtLineColumn(invalid.line, invalid.column) : invalid.line ? words.invalidAtLine(invalid.line) : words.invalid) : ''
  const verdictWords = dry?.verdict === 'checked' ? words.checkOk : dry?.verdict === 'unchecked' ? words.checkSkipped : words.checkFailed
  const storedCheck = template && stored?.body === template.body && body === template.body ? template.lastCheck : null
  return (
    <div className={view.page} onKeyDown={event => {
      if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 's') {
        event.preventDefault()
        attemptSave()
      }
    }}>
      <header className={view.editHead}>
        <div className={view.actions}>
          <Link className={view.back} to="/subscription/templates" aria-label={words.templateBack}><Icon name="chevronLeft" /></Link>
          <h1>{isNew ? words.templateNew : stored?.name}</h1>
          {stored && <span className={view.muted}>{t.asType} {stored.type}</span>}
        </div>
        <div className={view.actions}>
          {nameTaken && <small className={view.error}>{t.taken}</small>}
          {(facts.blocker === 'name' || facts.blocker === 'body') && <small className={view.muted}>{facts.blocker === 'name' ? words.blockerName : words.blockerBody}</small>}
          {dry?.verdict === 'refused' && <small className={view.error}>{words.blockerRefused}</small>}
          {stored && actions.canRestore && <Button size="md" disabled={busy || conflict} onClick={() => setAsk('restore')}>{words.restoreAction}</Button>}
          <Button size="md" disabled={formBusy} onClick={() => void navigate('/subscription/templates')}>{words.cancel}</Button>
          <Button size="md" variant="primary" loading={saving} disabled={!canSave} onClick={attemptSave}>{isNew ? words.templateCreate : words.save}</Button>
        </div>
      </header>
      {failure && <Banner tone="danger">{failure}</Banner>}
      {conflict && <Banner tone="warn" action={<Button disabled={formBusy || history.restoring} onClick={() => { setAskError(null); setAsk('reload') }}>{words.templateReload}</Button>}>{words.templateChanged}</Banner>}
      {imported && <Banner tone="info">{words.migrateHint} {dry === null ? words.importNeedsDryRun : dry.canSave ? words.importReady : ''} {type === null && words.importNeedsType}</Banner>}
      <div className={view.columns}>
        <div className={view.stack}>
          <section className={view.card}>
            <label className={view.nameField}>{stored?.isDefault ? words.nameDefaultLocked : t.nameLabel}
              <input aria-label={words.name} aria-invalid={nameTaken} aria-describedby={nameTaken ? 'template-name-note' : undefined}
                placeholder={t.example} disabled={busy || !facts.canRename} maxLength={64} value={name}
                onChange={event => { setNameTaken(false); setName(event.target.value) }} />
              {nameTaken && <small className={view.error} id="template-name-note" role="alert">{words.templateNameTaken}</small>}
            </label>
          </section>
          {isNew && <section className={view.card}><div className={view.types}>
            <h2 id="template-types">{words.type}</h2><p>{t.typeInfo}</p>
            <div className={view.typeList} role="radiogroup" aria-labelledby="template-types">
              {templateOrder.map((choice,index) => <label className={view.radio} key={choice}>
                <input type="radio" name="template-type" disabled={busy} aria-label={choice} checked={choice === type} onChange={() => {
                  clear()
                  setNameTaken(false)
                  if (!imported && type && body === templateStarter(type)) setBody(templateStarter(choice))
                  setType(choice)
                }} /><code>{choice}</code><span>{t.types[index]}</span>
              </label>)}
            </div>
          </div></section>}
          {history.preview || <section className={view.card} ref={codePanel}>
            <header className={view.codeHead}><strong>{isNew ? t.starter : t.body}</strong>
              <div className={view.actions}><span className={view.fileName}>template.{type ? templateBodyLanguage(type) : 'txt'}</span>
                {!isNew && <button className={view.iconButton} title={t.history} aria-label={t.history} onClick={() => { setShowDefaultHistory(true); requestAnimationFrame(() => historyPanel.current?.focus()) }}><Icon name="rotateLeft" /></button>}
                {!isNew && <button className={view.iconButton} title={t.copy} aria-label={t.copy} onClick={async () => {
                  try { await navigator.clipboard.writeText(body); toast.show(t.copied) } catch { toast.show(t.copyFail,'partial') }
                }}><Icon name="copy" /></button>}
                {!isNew && document.fullscreenEnabled && <button className={view.iconButton} title={t.fullscreen} aria-label={t.fullscreen} onClick={() => {
                  const change = document.fullscreenElement ? document.exitFullscreen() : codePanel.current?.requestFullscreen()
                  void change?.catch(error => setFailure(failureText(error,locale)))
                }}><Icon name="fullscreen" /></button>}
              </div>
            </header>
            <div className={view.codeScroll} data-default={stored?.isDefault}><Editor template fileName={words.body} text={body} saved={body} readOnly={busy}
              error={invalid?.line ? {line:invalid.line,column:invalid.column ?? 1,reason:invalid.message} : null} edit={next => { clear(); setBody(next) }} /></div>

            <footer className={view.codeFoot}>
              <span className={view.verdict} data-tone={invalid ? 'bad' : dry ? dry.verdict === 'checked' ? 'ok' : dry.verdict === 'refused' ? 'bad' : 'warn' : storedCheck?.ok === true ? 'ok' : storedCheck?.ok === false ? 'bad' : undefined}>
                <span role={invalid ? 'alert' : undefined}>{invalid ? `${words.invalid} ${lineWords} ${invalid.message}` : dry ? verdictWords : storedCheck ? storedCheck.ok === true ? words.checkOk : storedCheck.ok === false ? t.failed : words.checkSkipped : t.onSave}</span>
                {!invalid && dry?.verdict !== 'refused' && dry?.check.message && <span>{dry.check.message}</span>}
              </span>
              {!isNew && <small><kbd>Ctrl+S</kbd> {t.shortcut}</small>}
              <button className={view.textAction} disabled={busy || !type || !body.trim()} onClick={runNow}>{words.dryRun}</button>
            </footer>
          </section>}
          {!invalid && dry?.verdict === 'refused' && <section className={view.refusal} role="alert">
            <h2>{words.warnings}</h2>
            {dry.warnings.map(warning => <p className={view.reason} key={warning.message}>{warning.message}</p>)}
            {dry.check.message && <p className={view.reason}>{dry.check.message}</p>}
            <p className={view.muted}>{dry.warnings.length ? words.warningsBlock : t.refusalHint}</p>
            {nodesInNoGroup(dry.warnings) && <p>{words.migrateHint}</p>}
          </section>}
          {!invalid && dry?.verdict !== 'refused' && (!isNew || dry) && <section className={view.output}>
            <header><h2>{words.rendered}</h2><p>{words.renderedHint}</p></header>
            {rendered !== undefined ? <pre className={view.previewCode} tabIndex={0} aria-label={words.rendered}>{rendered}</pre> :
              <p className={view.previewHint}>{t.saveFirst}</p>}
          </section>}
        </div>
        <aside className={view.stack}>
          {stored ? <section className={view.card}>
            <h2 className={view.cardTitle}>{words.templateSummary}</h2>
            <dl>{[[words.type,stored.type],[t.format,templateFormat(stored.type)],[t.used,usedBy ?? words.rulesUnknown],[t.edited,fmtDateTime(stored.updatedAt,locale)]].map(([label,value]) =>
              <div className={view.summaryRow} key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
          </section> : <section className={view.card}><div className={view.info}>
            <h2>{words.templateAbout}</h2><p>{words.bodyHint}</p><p>{t.verifyInfo}</p><p>{words.migrateHint}</p>
          </div></section>}
          {stored && (!stored.isDefault || showDefaultHistory) && <div tabIndex={-1} ref={historyPanel}>{history.rail}</div>}
          {stored && actions.canDelete && <button className={view.secondaryDelete} disabled={busy} onClick={() => setAsk('delete')}><Icon name="trash" />{words.deleteAction}</button>}
        </aside>
      </div>
      {ask === 'restore' && (
        <Confirm title={words.restoreTitle} labels={{ confirm: words.restoreConfirm, cancel: words.cancel }} tone="danger" state={{ busy: restore.isPending, error: askError }} onConfirm={confirmRestore} onClose={() => setAsk(null)}>
          <p className={`${view.confirmCopy} ${view.restoreCopy}`}>{stored?.currentRevision === undefined ? words.restoreBody : words.restoreBodyWithHistory}</p>
        </Confirm>
      )}
      {ask === 'delete' && (
        <Confirm title={words.deleteTemplateTitle(name)} labels={{ confirm: words.deleteAction, cancel: words.cancel }} tone="danger" state={{ busy: remove.isPending, error: askError }} onConfirm={confirmDelete} onClose={() => setAsk(null)}>
          <p className={view.confirmCopy}>{words.deleteTemplateBody(usedBy === null ? '?' : String(usedBy))}</p>
        </Confirm>
      )}
      {ask === 'reload' && (
        <Confirm title={words.templateReload} tone="warn" labels={{ confirm: words.templateReload, cancel: words.cancel }} state={{ busy: saving, error: askError }} onConfirm={() => void confirmReload()} onClose={() => { if (!saving) setAsk(null) }}>
          <p>{words.templateReloadDetail}</p>
        </Confirm>
      )}
      {history.dialog}
    </div>
  )
}

function isImport(state: unknown): state is { imported: ImportFacts } {
  return typeof state === 'object' && state !== null && 'imported' in state
}

export default function TemplateEditPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const { id } = useParams()
  const { state } = useLocation()
  const query = useTemplates()
  const imported = isImport(state) ? state.imported : null
  const template = query.data?.templates.find((t) => t.id === id) ?? null
  const gate = templateEditGate(id === undefined, query, isNotImplemented(query.error), template !== null)
  switch (gate) {
    case 'failed':
      return <QueryFailed title={words.templatesLoadFailed} body={failureText(query.error, locale)} retryLabel={words.retry} onRetry={() => void query.refetch()} />
    case 'loading':
      return <QueryLoading label={words.loading} />
    case 'unavailable':
      return (
        <div className={styles.empty}>
          <h2 className={styles.emptyTitle}>{words.templatesAbsent}</h2>
          <p>{words.templatesAbsentBody}</p>
        </div>
      )
    case 'gone':
      return (
        <div className={styles.empty}>
          <h2 className={styles.emptyTitle}>{words.templateGone}</h2>
          <Link className={styles.link} to="/subscription/templates">
            {words.templateBack}
          </Link>
        </div>
      )
    case 'ready':
      return <Form key={id ?? 'new'} template={template} imported={imported} />
  }
}
