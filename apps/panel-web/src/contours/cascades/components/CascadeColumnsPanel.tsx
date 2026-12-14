import { useState } from 'react'
import styles from '@/contours/cascades/components/cascades.module.css'
import { DICT } from '@/contours/cascades/dict'
import { CASCADE_COLUMNS, DEFAULT_CASCADE_COLUMN_VIEW, type CascadeColumnId, type CascadeColumnView } from '@/contours/cascades/lib/columns'
import { useDict } from '@/lib/i18n'

interface Props {
  view: CascadeColumnView
  labels: Record<CascadeColumnId, string>
  onChange: (next: CascadeColumnView) => void
}

export function CascadeColumnsPanel({ view, labels, onChange }: Props) {
  const words = useDict(DICT)
  const [dragged, setDragged] = useState<CascadeColumnId | null>(null)
  const move = (source: CascadeColumnId, target: CascadeColumnId | undefined) => {
    if (!target || source === target) return
    const order = view.order.filter((id) => id !== source)
    const index = order.indexOf(target)
    order.splice(index < 0 ? order.length : index, 0, source)
    onChange({ ...view, order })
  }
  return (
    <div className={styles.columnPanel}>
      <div className={styles.columnPanelHead}>
        <button type="button" className={styles.textButton} onClick={() => onChange(DEFAULT_CASCADE_COLUMN_VIEW)}>{words.columnsDefault}</button>
        <span>{CASCADE_COLUMNS.length - view.hidden.length}/{CASCADE_COLUMNS.length}</span>
      </div>
      <div className={styles.columnPanelLinks}>
        <button type="button" className={styles.textButton} onClick={() => onChange({ ...view, hidden: [] })}>{words.columnsShowAll}</button>
        <button type="button" className={styles.textButton} onClick={() => onChange({ ...view, hidden: view.order.filter((id) => id !== 'cascade') })}>{words.columnsHideAll}</button>
        <button type="button" className={styles.textButton} onClick={() => onChange({ ...view, order: [...CASCADE_COLUMNS] })}>{words.columnsResetOrder}</button>
      </div>
      <ul className={styles.columnPanelList}>
        {view.order.map((id, index) => (
          <li
            key={id}
            className={styles.columnPanelRow}
            onDragOver={(event) => { if (dragged) event.preventDefault() }}
            onDrop={(event) => { event.preventDefault(); if (dragged) move(dragged, id); setDragged(null) }}
          >
            <button
              type="button"
              className={styles.columnGrip}
              draggable
              aria-label={words.moveColumn(labels[id])}
              aria-keyshortcuts="ArrowUp ArrowDown"
              onDragStart={(event) => { event.dataTransfer.effectAllowed = 'move'; event.dataTransfer.setData('text/plain', id); setDragged(id) }}
              onDragEnd={() => setDragged(null)}
              onKeyDown={(event) => {
                if (event.key !== 'ArrowUp' && event.key !== 'ArrowDown') return
                event.preventDefault()
                const nextIndex = index + (event.key === 'ArrowUp' ? -1 : 1)
                if (nextIndex >= 0 && nextIndex < view.order.length) {
                  const order = [...view.order]
                  const moved = order[index]!
                  order[index] = order[nextIndex]!
                  order[nextIndex] = moved
                  onChange({ ...view, order })
                }
              }}
            >↕</button>
            <label className={styles.columnPanelCheck}>
              <input type="checkbox" checked={!view.hidden.includes(id)} disabled={id === 'cascade'} onChange={(event) => onChange({ ...view, hidden: event.target.checked ? view.hidden.filter((hidden) => hidden !== id) : [...view.hidden, id] })} />
              {labels[id]}
            </label>
          </li>
        ))}
      </ul>
    </div>
  )
}
