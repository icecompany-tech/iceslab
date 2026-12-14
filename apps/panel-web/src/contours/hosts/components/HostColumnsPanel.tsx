import { useState } from 'react'
import styles from '@/contours/hosts/components/hosts.module.css'
import { DICT } from '@/contours/hosts/dict'
import { HOST_COLUMNS, type HostColumnId } from '@/contours/hosts/lib/columns'
import { useDict } from '@/lib/i18n'
import { Icon } from '@/ui/Icon/Icon'

export function HostColumnsPanel({ order, onChange }: { order: HostColumnId[]; onChange: (next: HostColumnId[]) => void }) {
  const words = useDict(DICT)
  const [dragged, setDragged] = useState<HostColumnId | null>(null)
  const move = (source: HostColumnId, target: HostColumnId | undefined) => {
    if (!target || source === target) return
    const next = order.filter((id) => id !== source)
    next.splice(next.indexOf(target), 0, source)
    onChange(next)
  }
  return (
    <div className={styles.columnsPanel}>
      <div className={styles.columnsHead}>
        <b>{words.columns}</b>
        <button type="button" className={styles.textButton} onClick={() => onChange([...HOST_COLUMNS])}>{words.resetColumns}</button>
      </div>
      <ul className={styles.columnsList}>
        {order.map((id, index) => {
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
                  move(id, order[index + (event.key === 'ArrowUp' ? -1 : 1)])
                  const handle = event.currentTarget
                  requestAnimationFrame(() => handle.focus({ preventScroll: true }))
                }}
              >
                <Icon name="grip" size="md" />
              </button>
              <span>{name}</span>
            </li>
          )
        })}
      </ul>
    </div>
  )
}
