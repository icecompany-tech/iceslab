import { templateTypeForFormat } from '@iceslab/shared'
import { Fragment, useMemo, useRef, useState } from 'react'
import { RuleWindow } from '@/contours/subscription/components/RuleWindow'
import styles from '@/contours/subscription/components/subscription.module.css'
import delivery from '@/contours/subscription/components/delivery.module.css'
import { DICT } from '@/contours/subscription/dict'
import { useRuleOrder } from '@/contours/subscription/hooks/useRuleOrder'
import { useDeleteRule, useRules, useToggleRule } from '@/contours/subscription/hooks/useSubscription'
import { fallsTo } from '@/contours/subscription/lib/srrBody'
import { DELIVERY_FORMATS } from '@/contours/subscription/lib/srrFormats'
import { isCatchAll, matchingRules } from '@/contours/subscription/lib/srrMatch'
import { useDict, useLocale } from '@/lib/i18n'
import { isApiError } from '@/lib/net/errors'
import { failureText } from '@/lib/net/messages'
import type { SrrRule } from '@/lib/old/srr'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Field, Input } from '@/ui/Field/Field'
import { Icon } from '@/ui/Icon/Icon'
import { Popover } from '@/ui/Popover/Popover'
import { QueryLoading } from '@/ui/QueryState/QueryState'
import { Switch } from '@/ui/Switch/Switch'
import { useToast } from '@/ui/Toast/useToast'

type Editing = { rule: SrrRule | null; opener: HTMLButtonElement } | null
type RuleFilter = 'all' | 'enabled' | 'disabled'

export default function DeliveryPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const toast = useToast()
  const query = useRules()
  const toggle = useToggleRule()
  const remove = useDeleteRule()
  const rules = useMemo(() => [...(query.data?.rules ?? [])].sort((a, b) => a.priority - b.priority), [query.data])
  const [editing, setEditing] = useState<Editing>(null)
  const [deleting, setDeleting] = useState<SrrRule | null>(null)
  const [deleteError, setDeleteError] = useState<string | null>(null)
  const deleteOpener = useRef<HTMLButtonElement | null>(null)
  const page = useRef<HTMLDivElement>(null)
  const [filter, setFilter] = useState<RuleFilter>('all')
  const [search, setSearch] = useState('')
  const [ua, setUa] = useState('')
  const [tested, setTested] = useState<string | null>(null)
  const available = query.data !== undefined && !query.isError
  const hits = available && tested ? matchingRules(rules, tested) : []
  const winner = hits[0] ?? null
  const name = (f: string) => words.formatNames[f] ?? f
  const templateLabel = (rule: SrrRule) => templateTypeForFormat(rule.format)
    ? rule.templateName === undefined ? words.ruleTemplateUnknown : rule.templateName ?? 'Default'
    : words.ruleTemplateUnused
  const term = search.trim().toLowerCase()
  const unfiltered = term === '' && filter === 'all'
  const order = useRuleOrder(rules, available && unfiltered && !editing && !deleting && !toggle.isPending)
  const enabled = rules.filter(rule => rule.enabled).length
  const dragged = rules.find(rule => rule.id === order.drag?.id)
  const preview = dragged && order.over && order.over.id !== dragged.id ? order.over : null
  const remaining = preview ? rules.filter(rule => rule.id !== dragged?.id) : rules
  const previewIndex = preview ? remaining.findIndex(rule => rule.id === preview.id) + Number(preview.after) : -1
  const visible = rules.filter(rule => (filter === 'all' || rule.enabled === (filter === 'enabled')) &&
    (!term || [rule.name, rule.uaPattern, rule.format, name(rule.format)].some(value => value.toLowerCase().includes(term))))
  const check = () => { if (available) setTested(ua.trim() || null) }
  const closeRule = () => {
    setEditing(null)
    requestAnimationFrame(() => editing?.opener.focus({ preventScroll: true }))
  }

  const flip = (rule: SrrRule, enabled: boolean) =>
    toggle.mutate({ id: rule.id, enabled }, { onError: (err) => toast.show(`${words.toggleFailed}: ${failureText(err, locale)}`, 'failed') })
  const openDelete = (rule: SrrRule, opener: HTMLButtonElement) => {
    deleteOpener.current = opener
    setDeleteError(null)
    setDeleting(rule)
  }
  const closeDelete = () => {
    setDeleting(null)
    requestAnimationFrame(() => (deleteOpener.current?.isConnected ? deleteOpener.current : page.current?.querySelector<HTMLButtonElement>('[data-create-rule]'))?.focus({ preventScroll: true }))
  }
  const confirmDelete = () => {
    if (!deleting) return
    setDeleteError(null)
    remove.mutate(deleting.id, {
      onSuccess: () => {
        closeDelete()
        if (editing) closeRule()
        toast.show(words.ruleDeleted)
      },
      onError: (err) => setDeleteError(failureText(err, locale)),
    })
  }
  const create = (opener: HTMLButtonElement) => setEditing({ rule: null, opener })
  const previewRow = dragged && preview && (
    <tr aria-hidden="true" className={delivery.moving} {...order.preview}>
      <td><div className={styles.priority}><Icon name="grip" size="sm" />{rules[previewIndex]?.priority}</div></td>
      <td><strong>{dragged.name}</strong></td>
      <td className={styles.mono}>{dragged.uaPattern}</td>
      <td><code>{dragged.format}</code></td>
      <td>{templateLabel(dragged)}</td>
      <td><span className={delivery.previewSwitch} data-checked={dragged.enabled} /></td>
      <td><Icon name="trash" size="sm" /></td>
    </tr>
  )
  const deleteWords = (rule: SrrRule) => {
    const to = fallsTo(rules, rule)
    switch (to.kind) {
      case 'catchAll':
        return words.deleteRuleCatchAll(to.name, name(to.format))
      case 'endpointDefault':
        return words.deleteRuleDefault
    }
  }

  return (
    <div className={`${styles.page} ${delivery.page}`} ref={page}>
      <h1 className={styles.deliveryTitle}>{words.deliveryTitle}</h1>
      {rules.length > 0 && !query.isError && <div className={styles.toolbar}>
        <div className={styles.actions} role="group" aria-label={words.ruleFilter}>
          {(['all', 'enabled', 'disabled'] as const).map((value, index) => (
            <button key={value} type="button" className={delivery.filter} aria-pressed={filter === value} onClick={() => setFilter(value)}>
              {value !== 'all' && <i data-enabled={value === 'enabled'} />}
              {[words.ruleAll, words.ruleEnabled, words.ruleDisabled][index]} <span>{[rules.length, enabled, rules.length - enabled][index]}</span>
            </button>
          ))}
        </div>
        <div className={`${styles.actions} ${delivery.tools}`}>
          <Field label={words.ruleSearch} labelHidden>{a11y => <div className={delivery.search}><Icon name="search" size="sm" /><Input {...a11y} className={styles.ruleSearch} fieldSize="sm" type="search" placeholder={words.ruleSearch} value={search} onChange={e => setSearch(e.target.value)} /></div>}</Field>
          <Button data-create-rule variant="primary" disabled={order.busy} icon={<Icon name="plus" size="md" />} onClick={e => create(e.currentTarget)}>{words.create}</Button>
        </div>
      </div>}
      {query.isPending && <QueryLoading label={words.loading} />}
      {(query.isError || (query.data && rules.length === 0)) && (
        <div className={delivery.state} role={query.isError ? 'alert' : undefined}>
          <span><Icon name={query.isError ? 'warn' : 'telegram'} size="xl" /></span>
          <h2 className={styles.emptyTitle}>{query.isError ? words.rulesFailed : words.rulesEmpty}</h2>
          <p title={query.isError ? failureText(query.error, locale) : undefined}>{query.isError ? isApiError(query.error) && query.error.status === 503 ? words.listReadHint : failureText(query.error, locale) : words.rulesEmptyBody}</p>
          {query.isError
            ? <Button onClick={() => void query.refetch()}>{words.retry}</Button>
            : <Button data-create-rule variant="primary" icon={<Icon name="plus" size="md" />} onClick={e => create(e.currentTarget)}>{words.create}</Button>}
        </div>
      )}
      {available && rules.length > 0 && visible.length === 0 && <p className={styles.empty}>{words.ruleNoHits}</p>}
      {(order.message || order.busy) && <p role="status" className={styles.note}>
        {order.busy ? words.ruleOrderPending : order.message}
      </p>}
      {available && visible.length > 0 && (
        <div className={styles.tableBox}>
          <table className={`${styles.table} ${delivery.table}`}>
            <colgroup>{['priority', 'name', 'pattern', 'formatColumn', 'template', 'enabledColumn', 'actions'].map(column => <col key={column} className={delivery[column]} />)}</colgroup>
            <caption><strong>{words.ruleCount(visible.length, visible.filter(rule => rule.enabled).length)}</strong> · {
              order.over ? words.ruleDropAt(order.over.after, rules.find(rule => rule.id === order.over?.id)?.name ?? '') :
                order.available ? words.ruleOrderHint : !unfiltered ? words.ruleOrderFiltered : words.deliverySubtitle
            }</caption>
            <thead>
              <tr>
                <th scope="col" aria-label={words.colPriority}>№</th>
                <th scope="col">{words.colName}</th>
                <th scope="col">{words.colPattern}</th>
                <th scope="col">{words.colFormat}</th>
                <th scope="col">{words.colTemplate}</th>
                <th scope="col">{words.colEnabled}</th>
                <th scope="col" aria-label={words.colActions} />
              </tr>
            </thead>
            <tbody>
              {visible.map((rule, index) => {
                const first = rules.find(peer => peer.priority === rule.priority && peer.enabled)
                const twin = rule.enabled && first?.id !== rule.id ? first : undefined
                const pinned = unfiltered && index >= order.boundary
                const moving = preview?.id === rule.id
                const displayIndex = previewIndex < 0 ? -1 : remaining.indexOf(rule)
                return (
                  <Fragment key={rule.id}>
                  {moving && !preview?.after && previewRow}
                  <tr
                    data-dragging={order.drag?.id === rule.id || undefined}
                    data-previewing={!!preview && order.drag?.id === rule.id || undefined}
                    data-enabled={rule.enabled}
                    data-drop={order.over?.id === rule.id && order.drag?.id !== rule.id ? order.over.after ? 'after' : 'before' : undefined}
                    {...order.row(rule.id, index)}>
                    <td>
                      <div className={styles.priority}>
                        {pinned && <span title={words.ruleFallbackLast} aria-label={words.ruleFallbackLast} role="img"><Icon name="lock" size="sm" /></span>}
                        {unfiltered && !pinned && order.boundary > 1 && <Popover fitViewport trigger={props => (
                          <button {...props} type="button" className={styles.ruleGrip} draggable={order.available && !order.busy}
                            aria-label={words.ruleMove(rule.name)} aria-disabled={!order.available || order.busy || undefined}
                            aria-keyshortcuts="ArrowUp ArrowDown" title={words.ruleMove(rule.name)}
                            onClick={() => { if (order.available && !order.busy) props.onClick() }}
                            onDragStart={event => order.start(event, rule.id)} onDragEnd={order.end}
                            onKeyDown={event => {
                              if (!order.available || (event.key !== 'ArrowUp' && event.key !== 'ArrowDown')) return
                              event.preventDefault()
                              order.step(rule.id, index, event.key === 'ArrowUp' ? -1 : 1)
                            }}>
                            <Icon name="grip" size="md" />
                          </button>
                        )}>{close => (
                          <div role="group" aria-label={words.ruleMove(rule.name)} className={styles.ruleMoves}>
                            {([-1, 1] as const).map(delta => (
                              <Button key={delta} disabled={index + delta < 0 || index + delta >= order.boundary || order.busy} onClick={event => {
                                const grip = event.currentTarget.closest('td')?.querySelector<HTMLButtonElement>('button[draggable]')
                                close()
                                grip?.focus({ preventScroll: true })
                                order.step(rule.id, index, delta)
                              }}>{delta < 0 ? words.ruleMoveUp : words.ruleMoveDown}</Button>
                            ))}
                          </div>
                        )}</Popover>}
                        <span>{displayIndex < 0 ? rule.priority : rules[displayIndex + Number(displayIndex >= previewIndex)]?.priority}</span>
                      </div>
                      {twin && <p className={styles.amber}>{words.samePriority(twin.name)}</p>}
                    </td>
                    <td>
                      <button type="button" className={delivery.ruleName} aria-label={`${words.edit} «${rule.name}»`} disabled={order.busy} onClick={e => setEditing({ rule, opener: e.currentTarget })}>{rule.name}</button>
                    </td>
                    <td className={styles.mono}>{rule.uaPattern}{isCatchAll(rule.uaPattern) && <span className={delivery.catchAll}>{words.catchAll}</span>}</td>
                    <td><code>{rule.format}</code></td>
                    <td>{templateLabel(rule)}</td>
                    <td>
                      <Switch labelHidden label={words.enabledLabel(rule.name)} checked={rule.enabled} disabled={order.busy} onChange={(on) => flip(rule, on)} />
                    </td>
                    <td>
                      {!pinned && <button type="button" className={delivery.delete} aria-label={words.deleteAction} disabled={order.busy} onClick={e => openDelete(rule, e.currentTarget)}><Icon name="trash" size="sm" /></button>}
                    </td>
                  </tr>
                  {moving && preview?.after && previewRow}
                  </Fragment>
                )
              })}
            </tbody>
          </table>
        </div>
      )}
      {available && rules.length > 0 && <div className={`${styles.columns} ${styles.deliveryColumns} ${delivery.columns}`}>
        <div className={styles.left}>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.testTitle}</h2>
            <p className={styles.note}>{words.testHint}</p>
            <Field label={words.testField}>{a11y => (
              <div className={styles.probeControls}>
                <Input {...a11y} mono placeholder="Happ/1.42.0 (iPhone; iOS 18.2)" value={ua} onChange={e => setUa(e.target.value)} onKeyDown={e => e.key === 'Enter' && check()} />
                <Button size="md" disabled={!available || ua.trim() === ''} onClick={check}>{words.testButton}</Button>
              </div>
            )}</Field>
            {tested === null && <p className={styles.note}>{words.testNone}</p>}
            {tested !== null && winner && <div className={`${styles.probeResult} ${delivery.verdict}`}>
              <p className={delivery.winner}>{words.testMatch(winner.priority, winner.name)}</p>
              {hits.length > 1 && <p className={styles.note}>{words.testShadowed(hits.length - 1)}</p>}
              <dl><div><dt>{words.colFormat}</dt><dd><code>{winner.format}</code></dd></div><div><dt>{words.colTemplate}</dt><dd>{templateLabel(winner)}</dd></div></dl>
            </div>}
            {tested !== null && !winner && <div className={`${styles.probeResult} ${delivery.verdict}`} data-fallback>
              <p className={delivery.winner}>{words.testNoEnabledMatch}</p>
              <p className={styles.note}>{words.testNoMatch}</p>
            </div>}
          </section>
        </div>
        <div className={styles.right}>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.howTitle}</h2>
            <p className={styles.note}>{words.how1}</p>
            <p className={styles.note}>{words.how2}</p>
            <p className={styles.note}>{words.scopeNote}</p>
          </section>
          <div className={delivery.formats} data-secondary-hidden={Boolean(dragged || (tested !== null && !winner)) || undefined}>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.formatsTitle}</h2>
            <p className={styles.note}>{words.formatsIntro}</p>
            <ul className={styles.plainList}>
              {DELIVERY_FORMATS.filter((f) => words.formatAbout[f] !== undefined).map((f) => (
                <li key={f} className={styles.formatRow}>
                  <code>{f}</code>
                  <span className={styles.note}>{words.formatAbout[f]}</span>
                </li>
              ))}
            </ul>
          </section>
          </div>
        </div>
      </div>}
      {editing && <RuleWindow rule={editing.rule} rules={rules} onClose={closeRule} onDelete={opener => {
        if (editing.rule) openDelete(editing.rule, opener)
      }} />}
      {deleting && (
        <div className={delivery.deleteHost}>
        <Dialog title={words.deleteRuleTitle(deleting.name)} closeLabel={words.cancel} onClose={closeDelete} footer={
          <>
            <Button onClick={closeDelete}>{words.cancel}</Button>
            <Button variant="danger" icon={<Icon name="trash" size="sm" />} loading={remove.isPending} onClick={confirmDelete}>{words.deleteAction}</Button>
          </>
        }>
          <p>{deleteWords(deleting)}</p>
          {deleteError && <p role="alert" className={styles.danger}>{deleteError}</p>}
        </Dialog>
        </div>
      )}
    </div>
  )
}
