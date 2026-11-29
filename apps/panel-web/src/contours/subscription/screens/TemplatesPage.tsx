import { useState } from 'react'
import { Link } from 'react-router-dom'
import styles from '@/contours/subscription/components/templates.module.css'
import { DICT } from '@/contours/subscription/dict'
import { TEMPLATE_WORDS, templateOrder } from '@/contours/subscription/templateWords'
import { TemplateImportWindow } from '@/contours/subscription/components/TemplateImportWindow'
import { useDeleteTemplate, useRules, useTemplates } from '@/contours/subscription/hooks/useSubscription'
import { rulesUsingTemplate, templatesScreenFacts } from '@/contours/subscription/lib/templateFacts'
import { useNow } from '@/lib/clock'
import { fmtAge, fmtDateTime } from '@/lib/format'
import { plural, useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { isNotImplemented, templateFormat, type SubscriptionTemplate } from '@/lib/old/subscriptionTemplates'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Confirm } from '@/ui/Dialog/Confirm'
import { Icon } from '@/ui/Icon/Icon'
import { QueryLoading } from '@/ui/QueryState/QueryState'

export default function TemplatesPage() {
  const words = useDict(DICT)
  const t = useDict(TEMPLATE_WORDS)
  const { locale } = useLocale()
  const now = useNow()
  const query = useTemplates()
  const rules = useRules()
  const [importing, setImporting] = useState(false)
  const [deleting, setDeleting] = useState<SubscriptionTemplate | null>(null)
  const [filter, setFilter] = useState<'all' | 'own' | 'unchecked'>('all')
  const [search, setSearch] = useState('')
  const [showDefaults, setShowDefaults] = useState(false)
  const remove = useDeleteTemplate(deleting?.id ?? '')
  const facts = templatesScreenFacts({ ...(query.data ? { templates: query.data.templates } : {}), notImplemented: isNotImplemented(query.error), failed: query.isError })
  const registryOrder = ['xray-json','xray-json-array',...templateOrder.slice(2)]
  const rows = [...query.data?.templates ?? []].sort((a,b) => Number(a.isDefault) - Number(b.isDefault) ||
    (a.isDefault && b.isDefault ? registryOrder.indexOf(a.type) - registryOrder.indexOf(b.type) : a.name.localeCompare(b.name, locale)))
  const own = rows.filter(row => !row.isDefault)
  const unchecked = rows.filter(row => row.lastCheck?.ok == null)
  const filtered = (filter === 'all' ? rows : filter === 'own' ? own : unchecked)
    .filter(row => row.name.toLocaleLowerCase(locale).includes(search.trim().toLocaleLowerCase(locale)))
  const usage = (row: SubscriptionTemplate) => rulesUsingTemplate(row, rules.isError ? undefined : rules.data?.rules)
  const actions = <div className={styles.actions}>
    <Button icon={<Icon name="arrowUp" />} onClick={() => setImporting(true)}>{words.templateImport}</Button>
    <Link className={styles.linkButton} to="/subscription/templates/new"><Icon name="plus" />{words.templateCreate}</Link>
  </div>
  const failed = facts.state === 'failed' || facts.state === 'unavailable'
  const empty = facts.state === 'empty' || (facts.state === 'list' && !own.length && !showDefaults)
  return <div className={styles.page}>
    <h1 className={styles.sr}>{words.templatesTitle}</h1>
    {facts.state === 'loading' ? <QueryLoading label={words.loading} /> : failed || empty ?
      <section className={styles.empty} role={failed ? 'alert' : undefined}>
        <span className={styles.emptyIcon}><Icon name={failed ? 'warn' : 'book'} size="xl" /></span>
        <h2>{facts.state === 'failed' ? words.templatesLoadFailed : facts.state === 'unavailable' ? words.templatesAbsent : words.templatesEmpty}</h2>
        <p>{failed ? facts.state === 'unavailable' ? words.templatesAbsentBody : t.emptyFailure : words.templatesEmptyBody}</p>
        {failed ? <Button onClick={() => void query.refetch()}>{words.retry}</Button> : actions}
        {empty && rows.length > 0 && <button className={styles.textAction} onClick={() => setShowDefaults(true)}>{t.defaults} · {rows.length}</button>}
      </section> : <>
        <div className={styles.toolbar}>
          <div className={styles.actions}>
            <Chip label={t.all} count={rows.length} active={filter === 'all'} onClick={() => setFilter('all')} />
            <Chip label={t.own} count={own.length} active={filter === 'own'} onClick={() => setFilter('own')} />
            <Chip label={t.unchecked} dot="amber" count={unchecked.length} active={filter === 'unchecked'} onClick={() => setFilter('unchecked')} />
          </div>
          <div className={styles.actions}><label className={styles.search}><Icon name="search" /><input type="search" aria-label={t.search} placeholder={t.search} value={search} onChange={e => setSearch(e.target.value)} /></label>{actions}</div>
        </div>
        <div className={styles.tableCard}>
          <div className={styles.caption}><strong>{filtered.length} {plural(locale,filtered.length,locale === 'ru' ? {one:'шаблон',few:'шаблона',many:'шаблонов'} : {one:'template',many:'templates'})}</strong><span>· {t.caption}</span></div>
          <div className={styles.scroll}><table className={styles.table} aria-label={t.rows}>
            <colgroup><col /><col /><col /><col /><col /><col /><col /></colgroup>
            <thead><tr>{[t.template,words.type,t.format,t.used,t.edited,t.check,''].map(h => <th key={h} scope="col">{h}</th>)}</tr></thead>
            <tbody>{filtered.map(row => {
              const count = usage(row)
              const check = row.lastCheck
              return <tr key={row.id}>
                <td><Link className={styles.rowLink} to={'/subscription/templates/'+row.id}>{row.name}</Link></td>
                <td data-label={words.type}><code>{row.type}</code></td><td data-label={t.format}><code>{templateFormat(row.type)}</code></td>
                <td data-label={t.used} title={count === null ? words.rulesUnknown : words.rulesUsing(count)}>{count ?? '—'}</td>
                <td data-label={t.edited} title={fmtDateTime(row.updatedAt,locale)}>{row.isBuiltIn ? t.builtIn : fmtAge((now() - Date.parse(row.updatedAt)) / 1000, locale) + (locale === 'ru' ? ' назад' : ' ago')}</td>
                <td><span className={styles.verdict} data-tone={check?.ok === true ? 'ok' : check?.ok === false ? 'bad' : check ? 'warn' : 'unknown'}>{check?.ok === true ? words.checkOk : check?.ok === false ? t.failed : check ? t.unchecked.toLocaleLowerCase(locale) : t.unknown}</span></td>
                <td>{!row.isDefault && <button className={styles.iconButton} aria-label={words.deleteTemplateTitle(row.name)} onClick={() => { remove.reset(); setDeleting(row) }}><Icon name="trash" /></button>}</td>
              </tr>
            })}</tbody>
          </table></div>
          {!filtered.length && <div className={styles.noResults}>{t.noMatches}<Button onClick={() => { setSearch(''); setFilter('all') }}>{t.clear}</Button></div>}
        </div>
      </>}
    {importing && <TemplateImportWindow onClose={() => setImporting(false)} />}
    {deleting && <Confirm title={words.deleteTemplateTitle(deleting.name)} labels={{ confirm:words.deleteAction, cancel:words.cancel }} state={{busy:remove.isPending,error:remove.error ? failureText(remove.error,locale) : null}}
      onClose={() => { if (!remove.isPending) setDeleting(null) }} onConfirm={() => remove.mutate(undefined,{onSuccess:()=>setDeleting(null)})}>
      <p className={styles.confirmCopy}>{words.deleteTemplateBody(String(usage(deleting) ?? '?'))}</p>
    </Confirm>}
  </div>
}
