import { useRef, type KeyboardEvent } from 'react'
import type { SubscriptionFormat } from '@/lib/old/srr'
import { Icon } from '@/ui/Icon/Icon'
import { Popover } from '@/ui/Popover/Popover'
import styles from './delivery.module.css'

interface Props {
  id: string
  'aria-describedby'?: string
  value: SubscriptionFormat
  formats: readonly SubscriptionFormat[]
  descriptions: Partial<Record<string, string>>
  onChange: (value: SubscriptionFormat) => void
}

export function RuleFormatSelect({ id, value, formats, descriptions, onChange, ...a11y }: Props) {
  const trigger = useRef<HTMLButtonElement>(null)
  const list = useRef<HTMLDivElement>(null)
  const focusOnOpen = useRef(false)
  const listId = `${id}-formats`
  const selected = () => list.current?.querySelector<HTMLButtonElement>('[aria-selected="true"]')
  function navigate(event: KeyboardEvent<HTMLDivElement>, close: () => void) {
    if (event.key === 'Escape') {
      event.preventDefault()
      close()
      trigger.current?.focus()
      return
    }
    const options = [...(list.current?.querySelectorAll('button') ?? [])]
    const index = options.findIndex(option => option === document.activeElement)
    const next = { ArrowUp: index - 1, ArrowDown: index + 1, Home: 0, End: options.length - 1 }[event.key]
    if (next === undefined) return
    event.preventDefault()
    options[Math.max(0, Math.min(options.length - 1, next))]?.focus()
  }
  return (
    <div className={styles.format}>
      <Popover fitViewport look="field" gap={3} trigger={props => (
        <button {...a11y} {...props} ref={trigger} id={id} type="button" role="combobox"
          aria-controls={props['aria-expanded'] ? listId : undefined} aria-haspopup="listbox"
          className={styles.formatButton}
          onKeyDown={event => {
            if (event.key === 'Escape' && props['aria-expanded']) {
              event.preventDefault()
              props.onClick()
            }
            if (event.key !== 'ArrowDown' && event.key !== 'ArrowUp') return
            event.preventDefault()
            if (props['aria-expanded']) {
              selected()?.focus()
            } else {
              focusOnOpen.current = true
              props.onClick()
            }
          }}>
          <code>{value}</code><Icon name="chevronDown" size="sm" />
        </button>
      )}>{close => (
        <div ref={element => {
          list.current = element
          if (element && focusOnOpen.current) {
            focusOnOpen.current = false
            selected()?.focus()
          }
        }} id={listId} role="listbox" aria-labelledby={id} className={styles.formatOptions}
          onKeyDown={event => navigate(event, close)}
          onBlur={event => {
            if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget) && event.relatedTarget !== trigger.current) close()
          }}>
          {formats.map(format => (
            <button type="button" key={format} role="option" aria-selected={format === value} tabIndex={format === value ? 0 : -1} onClick={() => {
              onChange(format)
              close()
              trigger.current?.focus({ preventScroll: true })
            }}>
              <span><code>{format}</code><small>{descriptions[format]}</small></span>
              {format === value && <Icon name="check" size="md" />}
            </button>
          ))}
        </div>
      )}</Popover>
    </div>
  )
}
