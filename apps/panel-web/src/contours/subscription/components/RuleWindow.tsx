import { useEffect, useId, useRef, useState } from 'react'
import styles from '@/contours/subscription/components/subscription.module.css'
import delivery from './delivery.module.css'
import { RuleFormatSelect } from './RuleFormatSelect'
import { DICT } from '@/contours/subscription/dict'
import { useSaveRule, useTemplates } from '@/contours/subscription/hooks/useSubscription'
import { draftOfRule, priorityValid, ruleCreateBody, ruleUpdateBody, type RuleDraft } from '@/contours/subscription/lib/srrBody'
import { CASCADE_AWARE_FORMATS, DELIVERY_FORMATS } from '@/contours/subscription/lib/srrFormats'
import { compilePattern, isCatchAll, patternCompiles, shadowedBy } from '@/contours/subscription/lib/srrMatch'
import { srrTemplateChoices } from '@/contours/subscription/lib/srrTemplate'
import { useDict, useLocale } from '@/lib/i18n'
import { isApiError } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import { isRecord } from '@/lib/net/parse'
import { srrTemplateRefusal, type SrrRule, type SrrTemplateRefusal, type SubscriptionFormat } from '@/lib/old/srr'
import { isNotImplemented } from '@/lib/old/subscriptionTemplates'
import { Banner } from '@/ui/Banner/Banner'
import { Button } from '@/ui/Button/Button'
import { Check } from '@/ui/Check/Check'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Field, Input } from '@/ui/Field/Field'
import { Icon } from '@/ui/Icon/Icon'
import { QueryFailedLine } from '@/ui/QueryState/QueryState'
import { Select } from '@/ui/Select/Select'
import { useToast } from '@/ui/Toast/useToast'

const UA_MAX = 256
const DEFAULT_TEMPLATE = ''

export interface RuleWindowProps {
  rule: SrrRule | null
  rules: readonly SrrRule[]
  onClose: () => void
  onDelete: (opener: HTMLButtonElement) => void
}

/** A rule is edited in a window over the table (F-V1), the refusals at their fields; the form stays. */
export function RuleWindow({ rule, rules, onClose, onDelete }: RuleWindowProps) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const toast = useToast()
  const save = useSaveRule(rule?.id ?? null)
  const templates = useTemplates()
  const [draft, setDraft] = useState<RuleDraft>(() => draftOfRule(rule, rules))
  const [sample, setSample] = useState('')
  const [nameTaken, setNameTaken] = useState(false)
  const [patternRefused, setPatternRefused] = useState(false)
  const [templateRefused, setTemplateRefused] = useState<SrrTemplateRefusal | null>(null)
  const templateErrorId = useId()
  const [failure, setFailure] = useState<string | null>(null)
  const fields = useRef<HTMLDivElement>(null)
  useEffect(() => {
    if (!rule) fields.current?.querySelector('input')?.focus({ preventScroll: true })
  }, [rule])
  const patch = (next: Partial<RuleDraft>) => {
    setFailure(null)
    setNameTaken(false)
    setTemplateRefused(null)
    if (next.uaPattern !== undefined) setPatternRefused(false)
    setDraft((d) => ({ ...d, ...next }))
  }
  const nameOk = draft.name.trim() !== ''
  const patternOk = patternCompiles(draft.uaPattern)
  const priorityOk = priorityValid(draft.priority)
  const valid = nameOk && patternOk && priorityOk
  const body = rule && valid ? ruleUpdateBody(rule, draft) : null
  const untouched = rule !== null && body !== null && Object.keys(body).length === 0
  const priority = Number(draft.priority.trim())
  const templatesKnown = rule ? rule.templateName !== undefined : rules.every((r) => r.templateName !== undefined)
  const { takesTemplate, names } = srrTemplateChoices(draft.format, templates.data?.templates ?? [], draft.templateName)
  const formats: readonly SubscriptionFormat[] = DELIVERY_FORMATS.includes(draft.format) ? DELIVERY_FORMATS : [...DELIVERY_FORMATS, draft.format]

  const typed = sample.trim()
  const hits = typed !== '' && patternOk && (compilePattern(draft.uaPattern)?.test(typed.slice(0, UA_MAX)) ?? false)
  const shadow = valid ? shadowedBy([...rules], { uaPattern: draft.uaPattern, priority, enabled: draft.enabled }, typed, rule?.id) : null
  const tie = rules.find((r) => r.id !== rule?.id && r.enabled && r.priority === priority) ?? null

  const send = () => {
    setFailure(null)
    const input = rule ? (body ?? {}) : ruleCreateBody(draft)
    save.mutate(input, {
      onSuccess: () => {
        toast.show(rule ? words.ruleSaved : words.ruleCreated)
        onClose()
      },
      onError: (err) => {
        const refused = srrTemplateRefusal(err)
        if (refused) {
          setTemplateRefused(refused)
          return
        }
        if (isApiError(err) && err.status === 409) {
          setNameTaken(true)
          return
        }
        if (isApiError(err) && err.code === 'VALIDATION_ERROR' && isRecord(err.body) &&
          Array.isArray(err.body.issues) && err.body.issues.some(issue => isRecord(issue) && Array.isArray(issue.path) && issue.path[0] === 'uaPattern')) {
          setPatternRefused(true)
          return
        }
        setFailure(failureText(err, locale))
      },
    })
  }

  const templateError = templateRefused ? (templateRefused.code === 'SRR_TEMPLATE_NOT_FOR_FORMAT' ? words.templateNotForFormat(draft.format, draft.templateName ?? '') : words.templateNotFound(draft.templateName ?? '')) : undefined
  return (
    <div className={delivery.ruleHost}>
    <Dialog
      title={rule ? words.ruleEdit(rule.name) : words.ruleNew}
      closeLabel={words.close}
      onClose={onClose}
      footer={
        <>
          <label className={delivery.enabled}><Check label={words.fieldEnabled} checked={draft.enabled} onChange={enabled => patch({ enabled })} />{words.fieldEnabled}</label>
          {rule && <Button size="md" variant="danger" aria-label={words.deleteAction} title={words.deleteAction} icon={<Icon name="trash" size="md" />} onClick={e => onDelete(e.currentTarget)} />}
          <Button size="md" onClick={onClose}>{words.cancel}</Button>
          <Button size="md" variant="primary" aria-label={rule ? words.save : words.create} icon={<Icon name="check" size="md" />} loading={save.isPending} disabled={!valid || untouched || patternRefused} onClick={send}>
            {rule ? words.save : words.ruleCreateShort}
          </Button>
        </>
      }
    >
      <div className={delivery.ruleBody}>
        <div className={delivery.ruleIntro}>
          <p className={styles.note}>{rule ? words.rulePosition(rules.findIndex(item => item.id === rule.id) + 1) : words.ruleNewIntro}</p>
          <details className={styles.note}>
            <summary>{words.fieldPriority}</summary>
            <Field label={words.fieldPriority} requiredValue={rule ? undefined : draft.priority} hint={words.fieldPriorityHint} error={priorityOk ? undefined : words.priorityBad}>{a11y => <Input {...a11y} inputMode="numeric" value={draft.priority} onChange={e => patch({ priority: e.target.value })} />}</Field>
          </details>
        </div>
        {failure && <Banner tone="danger">{failure}</Banner>}
        <div ref={fields}>
          <Field label={words.ruleNameLong} requiredValue={rule ? undefined : draft.name} error={nameTaken ? words.nameTaken : nameOk || (rule === null && draft.name === '') ? undefined : words.nameRequired}>{(a11y) => <Input {...a11y} aria-label={words.fieldName} maxLength={64} autoFocus={rule === null} placeholder="Happ" value={draft.name} onChange={(e) => patch({ name: e.target.value })} />}</Field>
        </div>
        <Field label={words.rulePatternLong} requiredValue={rule ? undefined : draft.uaPattern} error={patternRefused ? words.patternServer : draft.uaPattern.length > 0 && !patternOk ? words.patternBad : undefined}>{(a11y) => <Input {...a11y} aria-label={words.fieldPattern} mono maxLength={512} placeholder="(?i)happ" value={draft.uaPattern} onChange={(e) => patch({ uaPattern: e.target.value })} />}</Field>
        {isCatchAll(draft.uaPattern) && <p className={styles.amber}>{words.catchAllWarn}</p>}
        <div className={delivery.ruleFields}>
          <Field label={words.fieldFormat}>{(a11y) => <RuleFormatSelect {...a11y} value={draft.format} formats={formats} descriptions={words.formatAbout} onChange={format => patch({ format })} />}</Field>
          {templatesKnown && !isNotImplemented(templates.error) && (
            <Field label={words.colTemplate}>
              {(a11y) => <Select {...a11y} aria-label={words.fieldTemplate} aria-invalid={templateError ? true : undefined}
                aria-describedby={templateError ? templateErrorId : undefined} disabled={!takesTemplate && draft.templateName === null}
                value={draft.templateName ?? DEFAULT_TEMPLATE} onChange={(e) => patch({ templateName: e.target.value === DEFAULT_TEMPLATE ? null : e.target.value })}
                options={[{ value: DEFAULT_TEMPLATE, label: 'Default' }, ...names.map((n) => ({ value: n, label: n }))]} />}
            </Field>
          )}
          {templateError && <p id={templateErrorId} role="alert" className={delivery.templateError}>{templateError}</p>}
        </div>
        {!templateError && CASCADE_AWARE_FORMATS.includes(draft.format) && !typed && <p className={styles.note}>{words.keepsExits}</p>}
        {templatesKnown && !isNotImplemented(templates.error) && templates.isError && <QueryFailedLine retryLabel={words.retry} onRetry={() => void templates.refetch()}>{words.templatesFailed}</QueryFailedLine>}
        <Field label={words.ruleTryNow} hint={typed && !shadow ? (!patternOk ? words.ruleTryWait : hits ? words.ruleHitClear : words.tryMiss) : undefined}>{(a11y) => <Input {...a11y} aria-label={words.tryTitle} mono placeholder="Happ/1.42.0 (iPhone; iOS 18.2)" value={sample} onChange={(e) => setSample(e.target.value)} />}</Field>
        {shadow && <p className={styles.amber}>{words.overlapShadowed(shadow.priority, shadow.name, shadow.uaPattern)}</p>}
        {tie && priorityOk && <p className={styles.amber}>{words.overlapTie(tie.name, priority)}</p>}
      </div>
    </Dialog>
    </div>
  )
}
