import { useId, useLayoutEffect, useRef, useState, type ComponentProps, type KeyboardEvent, type ReactNode } from 'react'
import { Button, useFilter } from 'react-aria-components'

interface SearchOption {
  id: string
  text: string
}

interface SearchListProps<T extends SearchOption> {
  options: readonly T[]
  texts: { label: string; search: string; empty: string; clear?: string }
  selection: { ids: readonly string[]; multiple?: boolean; onSelect: (id: string) => void }
  render: {
    option: (item: T, query: string) => ReactNode
    groupLabel?: (item: T) => string
    beforeInput?: ReactNode
    footer?: (query: string, found: number) => ReactNode
  }
  classes: Partial<Record<'search' | 'input' | 'list' | 'option' | 'empty' | 'group' | 'clear', string | undefined>>
}

/** Native buttons handle Space and Enter; a select also opens on vertical arrow keys. */
export function SearchTrigger(props: ComponentProps<typeof Button>) {
  return <Button {...props} onKeyDown={event => {
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      event.preventDefault()
      event.currentTarget.click()
    }
  }} />
}

/** The search field keeps focus while arrow keys move the active option in its controlled list. */
export function SearchList<T extends SearchOption>({ options, texts, selection, render, classes }: SearchListProps<T>) {
  const { label, search: searchLabel, empty, clear: clearLabel } = texts
  const { ids: selected, multiple, onSelect } = selection
  const { option: renderOption, groupLabel, beforeInput, footer } = render
  const [query, setQuery] = useState('')
  const [active, setActive] = useState<string | null>(multiple ? null : selected[0] ?? null)
  const list = useRef<HTMLDivElement>(null)
  const input = useRef<HTMLInputElement>(null)
  const listId = useId()
  const { contains } = useFilter({ sensitivity: 'base' })
  const term = query.trim()
  const found = term ? options.filter((item) => contains(item.text, term)) : options
  const index = found.findIndex((item) => item.id === active)
  const rowId = (id: string) => listId + '-' + encodeURIComponent(id)
  const activeRowId = index < 0 || active === null ? undefined : rowId(active)
  const groups = new Map<string, T[]>()
  for (const item of found) {
    const name = term ? '' : groupLabel?.(item) ?? ''
    const rows = groups.get(name)
    if (rows) rows.push(item)
    else groups.set(name, [item])
  }

  // Only scroll the options. Moving focus through a dialog must leave the form in place.
  useLayoutEffect(() => {
    const box = list.current
    const row = activeRowId && document.getElementById(activeRowId)
    if (!box || !row) return
    const bounds = box.getBoundingClientRect()
    const item = row.getBoundingClientRect()
    if (item.top < bounds.top) box.scrollTop -= bounds.top - item.top
    else if (item.bottom > bounds.bottom) box.scrollTop += item.bottom - bounds.bottom
  }, [activeRowId])

  function search(value: string) {
    setQuery(value)
    setActive(null)
  }

  function navigate(event: KeyboardEvent<HTMLInputElement>) {
    if (event.nativeEvent.isComposing || event.altKey || event.metaKey || event.ctrlKey || event.shiftKey || !found.length) return
    let next: number
    switch (event.key) {
      case 'ArrowDown': next = Math.min(index + 1, found.length - 1); break
      case 'ArrowUp': next = index < 0 ? found.length - 1 : Math.max(0, index - 1); break
      case 'Home':
      case 'End':
        if (index < 0 && term) return
        next = event.key === 'Home' ? 0 : found.length - 1
        break
      case 'Enter':
        event.preventDefault()
        if (index >= 0 || found.length === 1) onSelect(found[Math.max(index, 0)]!.id)
        return
      default: return
    }
    event.preventDefault()
    setActive(found[next]!.id)
  }

  return <>
    <div className={classes.search}>
      {beforeInput}
      <input autoFocus ref={input} type="search" className={classes.input} aria-label={searchLabel}
        aria-controls={listId} aria-autocomplete="list" aria-activedescendant={activeRowId}
        placeholder={searchLabel} value={query} onChange={e => search(e.target.value)} onKeyDown={navigate} />
      {query && clearLabel && <button type="button" className={classes.clear} aria-label={clearLabel}
        onClick={() => { search(''); input.current?.focus() }}>×</button>}
    </div>
    <div ref={list} id={listId} role="listbox" aria-label={label} aria-multiselectable={multiple || undefined} className={classes.list}>
      {Array.from(groups, ([name, items]) => (
        <div key={name} role={name ? 'group' : 'presentation'} aria-label={name || undefined}>
          {name && <div aria-hidden="true" className={classes.group}>{name}</div>}
          {items.map(item => <div key={item.id} role="option" id={rowId(item.id)} className={classes.option}
            aria-selected={selected.includes(item.id)} data-selected={selected.includes(item.id) || undefined}
            data-focused={item.id === active || undefined} onMouseDown={e => e.preventDefault()} onClick={() => onSelect(item.id)}>
            {renderOption(item, term)}
          </div>)}
        </div>
      ))}
      {found.length === 0 && <div className={classes.empty} role="status">{empty}</div>}
    </div>
    {footer?.(term, found.length)}
  </>
}
