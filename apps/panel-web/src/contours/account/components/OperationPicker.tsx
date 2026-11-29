import { useState } from 'react'
import { useLocale } from '@/lib/i18n'
import { Check } from '@/ui/Check/Check'
import { Input } from '@/ui/Field/Field'
import styles from './account.module.css'

export interface TokenOperation { id:string; scope:string }

export function OperationPicker({catalog, enabled, selected, onChange}: {
  catalog:readonly TokenOperation[]; enabled:readonly string[]; selected:readonly string[] | null
  onChange:(next:string[], addedScope?:string) => void
}) {
  const {locale} = useLocale()
  const ru = locale === 'ru'
  const [search, setSearch] = useState('')
  const [checkedOnly,setCheckedOnly] = useState(false)
  const permitted = new Set(selected ?? enabled)
  const find = search.trim().toLowerCase()
  const groups = new Map<string,TokenOperation[]>()
  for (const operation of catalog) {
    if (checkedOnly && !permitted.has(operation.id)) continue
    if (!(operation.id+' '+operation.scope).toLowerCase().includes(find)) continue
    const resource = operation.scope.split(':')[0]!
    const group = groups.get(resource) ?? []
    group.push(operation)
    groups.set(resource, group)
  }
  const toggle = (op:TokenOperation,on:boolean) => {
    const next = new Set(permitted)
    if (on) next.add(op.id)
    else next.delete(op.id)
    onChange([...next], on && !enabled.includes(op.id) ? op.scope : undefined)
  }
  return <section className={styles.panel}>
    <h2 className={styles.panelTitle}>{ru ? 'Какие запросы можно' : 'Allowed requests'}</h2>
    <div className={styles.actions}>
      <Input type="search" value={search} aria-label={ru ? 'Поиск по операциям' : 'Search operations'} placeholder={ru ? 'Путь, метод или раздел' : 'Path, method or section'} onChange={e => setSearch(e.target.value)} />
      <label><input type="checkbox" checked={checkedOnly} onChange={e => setCheckedOnly(e.target.checked)} /> {ru ? 'Включённые' : 'Enabled'}</label>
    </div>
    {[...groups].map(([group,ops]) => <details key={group} open={find ? true : undefined} className={styles.operationGroup}>
      <summary>{group} <small>{ops.filter(op=>permitted.has(op.id)).length} / {ops.length}</small></summary>
      {ops.map(op => <label key={op.id}><code>{op.id}</code><Check label={op.id} checked={permitted.has(op.id)} onChange={on=>toggle(op,on)} /></label>)}
    </details>)}
    {!groups.size && <p className={styles.note}>{ru ? 'Подходящих операций нет' : 'No matching operations'}</p>}
  </section>
}
