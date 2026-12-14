import { useState } from 'react'
import { Icon } from '@/ui/Icon/Icon'
import { Switch } from '@/ui/Switch/Switch'
import { registryColumnDrag } from '@/lib/registry/columns'
import { moveRegistryColumn } from '@/lib/registry/columns'

export interface RegistryColumnView<Id extends string> { order: Id[]; hidden: Id[] }
interface Classes { panel?: string; head?: string; links?: string; list?: string; row?: string; grip?: string; field?: string; count?: string; action?: string }
interface Texts { title?: string; count?: (shown: number, total: number) => string; reset?: string; showAll?: string; hideAll?: string; move: (name: string) => string | undefined; required?: string }
export interface RegistryColumnsConfig<Id extends string, View extends RegistryColumnView<Id>> {
  columns: readonly Id[]
  labels: Record<Id, string>
  defaultView: View
  requiredColumn: Id
  texts: Texts
  classes: Classes
  control?: 'checkbox' | 'switch'
  swapOnKeyboard?: boolean
}

interface Props<Id extends string, View extends RegistryColumnView<Id>> { view: View; config: RegistryColumnsConfig<Id, View>; onChange: (next: View) => void }

export function RegistryColumnsPanel<Id extends string, View extends RegistryColumnView<Id>>({ view, config, onChange }: Props<Id, View>) {
  const { columns, labels, defaultView, requiredColumn, texts, classes, control = 'checkbox', swapOnKeyboard = false } = config
  const [dragged, setDragged] = useState<Id | null>(null)
  const move = (source: Id, target: Id | undefined) => {
    if (!target || source === target) return
    onChange({ ...view, order: moveRegistryColumn(view, source, target).order })
  }
  const swap = (source: Id, target: Id | undefined) => {
    if (!target || source === target) return
    const order = [...view.order]
    const sourceIndex = order.indexOf(source)
    const targetIndex = order.indexOf(target)
    if (sourceIndex < 0 || targetIndex < 0) return
    order[sourceIndex] = target
    order[targetIndex] = source
    onChange({ ...view, order })
  }
  const hidden = new Set(view.hidden)
  const shown = view.order.length - hidden.size
  const reset = () => onChange({ ...defaultView, order: [...defaultView.order], hidden: [...defaultView.hidden] })
  return <div className={classes.panel}>
    <div className={classes.head}><b>{texts.title ?? ''}</b>{texts.count && <span className={classes.count}>{texts.count(shown, columns.length)}</span>}</div>
    <div className={classes.links}>
      <button type="button" className={classes.action} onClick={reset}>{texts.reset ?? ''}</button>
      {texts.hideAll && <button type="button" className={classes.action} onClick={() => onChange({ ...view, hidden: view.order.filter((id) => id !== requiredColumn) })}>{texts.hideAll}</button>}
      {texts.showAll && <button type="button" className={classes.action} onClick={() => onChange({ ...view, hidden: [] })}>{texts.showAll}</button>}
    </div>
    <div className={classes.list}>{view.order.map((id, index) => {
      const label = labels[id]
      const locked = id === requiredColumn
      const dragProps = registryColumnDrag(id, dragged, setDragged, move)
      return <div key={id} className={classes.row} onDragOver={(event) => { if (dragged) event.preventDefault() }} onDrop={(event) => { event.preventDefault(); if (dragged) move(dragged, id); setDragged(null) }}>
        <button type="button" className={classes.grip} aria-label={texts.move(label) ?? label} title={texts.move(label) ?? label} aria-keyshortcuts="ArrowUp ArrowDown" {...dragProps}
          onKeyDown={(event) => {
            if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return
            event.preventDefault()
            const target = view.order[index + (event.key === 'ArrowUp' ? -1 : 1)]
            if (swapOnKeyboard) swap(id, target); else move(id, target)
            const handle = event.currentTarget
            requestAnimationFrame(() => handle.focus({ preventScroll: true }))
          }}><Icon name="grip" size="md" /></button>
        {control === 'switch' ? <span className={classes.field}><Switch label={label} checked={!hidden.has(id)} lockedReason={locked ? texts.required : undefined} onChange={(next) => onChange({ ...view, hidden: next ? view.hidden.filter((value) => value !== id) : [...view.hidden, id] })} /></span>
          : <label className={classes.field}><input type="checkbox" checked={!hidden.has(id)} disabled={locked} onChange={(event) => onChange({ ...view, hidden: event.target.checked ? view.hidden.filter((value) => value !== id) : [...view.hidden, id] })} />{label}</label>}
      </div>
    })}</div>
  </div>
}
