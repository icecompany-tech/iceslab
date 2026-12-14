import { useState } from 'react'
import styles from '@/contours/hosts/components/hosts.module.css'
import { DICT } from '@/contours/hosts/dict'
import { HOST_COLUMNS, type HostColumnId } from '@/contours/hosts/lib/columns'
import { useDict } from '@/lib/i18n'
import { Icon } from '@/ui/Icon/Icon'
import { Switch } from '@/ui/Switch/Switch'

type HostColumnView = { order: HostColumnId[]; hidden: HostColumnId[] }

export function HostColumnsPanel({ view, onChange }: { view: HostColumnView; onChange: (next: HostColumnView) => void }) {
  const words = useDict(DICT)
  const [dragged, setDragged] = useState<HostColumnId | null>(null)
  const move = (source: HostColumnId, target: HostColumnId | undefined) => {
    if (!target || source === target) return
    const next = view.order.filter((id) => id !== source)
    next.splice(next.indexOf(target), 0, source)
    onChange({ ...view, order: next })
  }
  const shown = view.order.length - view.hidden.length
  return (
    <div className={styles.columnsPanel}>
      <div className={styles.columnsHead}>
        <b>{words.columns}</b><span className={styles.columnsCount}>{words.columnsCount(shown, view.order.length)}</span>
      </div>
      <div className={styles.columnsLinks}>
        <button type="button" className={styles.textButton} onClick={() => onChange({ ...view, order: [...HOST_COLUMNS], hidden: [] })}>{words.resetColumns}</button>
        <button type="button" className={styles.textButton} onClick={() => onChange({ ...view, hidden: view.order.filter((id) => id !== 'host') })}>{words.hideAll}</button>
        <button type="button" className={styles.textButton} onClick={() => onChange({ ...view, hidden: [] })}>{words.showAll}</button>
      </div>
      <ul className={styles.columnsList}>
        {view.order.map((id, index) => {
          const name = words.col[id]
          return (
            <li key={id} className={styles.columnsRow}
              onDragOver={(event) => { if (dragged) event.preventDefault() }}
              onDrop={(event) => {
                if (!dragged) return
                event.preventDefault()
                move(dragged, id)
                setDragged(null)
              }}
            >
              <button type="button" className={styles.grip} title={words.moveColumn(name)} aria-label={words.moveColumn(name)} aria-keyshortcuts="ArrowUp ArrowDown" draggable
                onDragStart={(event) => {
                  event.dataTransfer.effectAllowed = 'move'
                  event.dataTransfer.setData('text/plain', id)
                  setDragged(id)
                }}
                onDragEnd={() => setDragged(null)}
                onKeyDown={(event) => {
                  if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return
                  event.preventDefault()
                  move(id, view.order[index + (event.key === 'ArrowUp' ? -1 : 1)])
                  const handle = event.currentTarget
                  requestAnimationFrame(() => handle.focus({ preventScroll: true }))
                }}
              >
                <Icon name="grip" size="md" />
              </button>
              <span className={styles.columnsSwitch}>
                <Switch
                  label={name}
                  checked={!view.hidden.includes(id)}
                  lockedReason={id === 'host' ? words.hostColumnLocked : undefined}
                  onChange={(on) => onChange({ ...view, hidden: on ? view.hidden.filter((hidden) => hidden !== id) : [...view.hidden, id] })}
                />
              </span>
            </li>
          )
        })}
      </ul>
    </div>
  )
}
