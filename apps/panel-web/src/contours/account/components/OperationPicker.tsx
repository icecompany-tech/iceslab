import { Fragment, useState } from 'react'
import { DICT } from '@/contours/account/dict'
import { operationDescription, operationSections } from '@/contours/account/lib/operationLabels'
import { useDict, useLocale } from '@/lib/i18n'
import { Input } from '@/ui/Field/Field'
import { Icon } from '@/ui/Icon/Icon'
import styles from './OperationPicker.module.css'

export interface TokenOperation { id: string; scope: string }

function PermissionToggle({ label, checked, mixed = false, onChange }: {
  label: string; checked: boolean; mixed?: boolean; onChange: (value: boolean) => void
}) {
  return <label className={styles.toggle} title={label}>
    <input type="checkbox" aria-label={label} checked={checked}
      ref={input => { if (input) input.indeterminate = mixed }}
      onChange={event => onChange(event.target.checked)} />
  </label>
}

export function OperationPicker({ catalog, enabled, selected, onChange }: {
  catalog: readonly TokenOperation[]; enabled: readonly string[]; selected: readonly string[] | null
  onChange: (next: string[], addedScope?: string) => void
}) {
  const { locale } = useLocale()
  const words = useDict(DICT)
  const ru = locale === 'ru'
  const [search, setSearch] = useState('')
  const [checkedOnly, setCheckedOnly] = useState(false)
  const [expanded, setExpanded] = useState<Record<string, boolean>>({})
  const [searchExpanded, setSearchExpanded] = useState<Record<string, boolean>>({})
  const permitted = new Set(selected ?? enabled)
  const enabledCount = catalog.filter(op => permitted.has(op.id)).length
  const query = search.trim().toLowerCase()
  const groups = new Map<string, TokenOperation[]>()
  for (const op of catalog) {
    if (checkedOnly && !permitted.has(op.id)) continue
    const resource = op.scope.split(':')[0]!
    const haystack = [op.id, op.scope, words.resource[resource], operationDescription(op.id, locale)].join(' ')
    if (!haystack.toLowerCase().includes(query)) continue
    const group = groups.get(resource)
    if (group) group.push(op)
    else groups.set(resource, [op])
  }

  function toggle(ops: TokenOperation[], on: boolean) {
    const next = new Set(permitted)
    for (const op of ops) {
      if (on) next.add(op.id)
      else next.delete(op.id)
    }
    // The group controls each operate on a single resource and scope.
    onChange([...next], on ? ops.find(op => !enabled.includes(op.id))?.scope : undefined)
  }

  function renderGroup(resource: string) {
    const ops = groups.get(resource)
    if (!ops) return null
    const name = words.resource[resource] ?? resource
    const count = ops.filter(op => permitted.has(op.id)).length
    const open = query ? searchExpanded[resource] ?? true : expanded[resource] ?? false
    return <Fragment key={resource}>
      <tr className={styles.groupRow}>
        <th scope="row"><button type="button" aria-expanded={open} className={styles.disclosure}
          onClick={() => (query ? setSearchExpanded : setExpanded)(prev => ({ ...prev, [resource]: !open }))}>
          <Icon name={open ? 'chevronDown' : 'chevronRight'} size="md" />
          <span>{name} {name !== resource && <code>{resource}</code>}</span>
        </button></th>
        <td className={styles.count}>{count} {ru ? 'из' : 'of'} {ops.length}</td>
        {['read', 'write'].map(access => {
          const targets = ops.filter(op => op.scope === resource + ':' + access)
          const active = targets.filter(op => permitted.has(op.id)).length
          return <td key={access}>{targets.length > 0 &&
            <PermissionToggle label={name + ' · ' + (access === 'read' ? words.read : words.write)}
              checked={active === targets.length} mixed={active > 0 && active < targets.length}
              onChange={on => toggle(targets, on)} />}
          </td>
        })}
      </tr>
      {open && ops.map(op => {
        const [method, path] = op.id.split(' ')
        const control = <PermissionToggle label={op.id} checked={permitted.has(op.id)} onChange={on => toggle([op], on)} />
        return <tr className={styles.operation} key={op.id}>
          <th scope="row" colSpan={2}><div className={styles.request}>
            <code className={styles.method} data-method={method}>{method}</code>
            <code title={op.id}>{path?.replace(/^\/api\//, '/')}</code>
            <span className={styles.description}>{operationDescription(op.id, locale)}</span>
          </div></th>
          <td>{op.scope.endsWith(':read') && control}</td>
          <td>{op.scope.endsWith(':write') && control}</td>
        </tr>
      })}
    </Fragment>
  }

  const known = new Set(operationSections.flatMap(section => section.resources))
  const other = [...groups.keys()].filter(resource => !known.has(resource))
  const sections = [...operationSections, { ru: 'Другие разделы', en: 'Other sections', resources: other }]
  const title = ru ? 'Какие запросы можно' : 'Allowed requests'
  return <section className={styles.panel}>
    <div className={styles.intro}>
      <h2>{title}</h2>
      <p>{ru ? 'Раскройте группу для выбора отдельных запросов. Пути указаны от ' : 'Expand a group to choose individual requests. Paths are relative to '}<code>/api</code>.</p>
      <div className={styles.tools}>
        <Input type="search" value={search} aria-label={ru ? 'Поиск по операциям' : 'Search operations'}
          placeholder={ru ? 'Путь, метод или что делает' : 'Path, method or description'}
          onChange={event => { setSearch(event.target.value); setSearchExpanded({}) }} />
        <div className={styles.filters}>
          {[false, true].map(only => <button key={String(only)} type="button" aria-pressed={checkedOnly === only}
            onClick={() => setCheckedOnly(only)}>
            {only ? (ru ? 'Включённые' : 'Enabled') : (ru ? 'Все' : 'All')} <span>{only ? enabledCount : catalog.length}</span>
          </button>)}
        </div>
      </div>
    </div>
    {groups.size > 0 ? <div className={styles.tableBox}>
      <table aria-label={title}>
        <colgroup><col /><col className={styles.countCol} /><col className={styles.accessCol} span={2} /></colgroup>
        <thead><tr><th scope="col">{ru ? 'Группа' : 'Group'}</th><th scope="col">{ru ? 'Включено' : 'Enabled'}</th>
          <th scope="col">{words.read}</th><th scope="col">{words.write}</th></tr></thead>
        {sections.filter(section => section.resources.some(resource => groups.has(resource))).map(section =>
          <tbody key={section.en}>
            <tr className={styles.band}><th scope="rowgroup" colSpan={4}>{section[locale]}</th></tr>
            {section.resources.map(renderGroup)}
          </tbody>)}
      </table>
    </div> : <p className={styles.empty}>{ru ? 'Подходящих операций нет' : 'No matching operations'}</p>}
  </section>
}
