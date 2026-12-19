import { useId, useRef, useState } from 'react'
import { Dialog, DialogTrigger, Popover } from 'react-aria-components'
import { SearchList, SearchTrigger } from '@/ui/Select/SearchList'
import { useDialogPortal } from '@/ui/Dialog/useDialogPortal'
import { Icon } from '@/ui/Icon/Icon'
import styles from '@/ui/SquadSelect/SquadSelect.module.css'

// The frame ui/SquadSelect/много: three tags, the rest as +N.
const VISIBLE_TAGS = 3

export interface SquadOption {
  id: string
  name: string
  hint?: string
}

export interface SquadSelectTexts {
  placeholder: string
  search: string
  empty: string
  allGroup: string
  clearAll: string
  clearSearch: string
  remove: string
  selectedGroup: (count: number) => string
  selectedFooter: (count: number, total: number) => string
  foundFooter: (count: number, total: number) => string
}

export interface SquadSelectProps {
  label: string
  options: readonly SquadOption[]
  value: readonly string[]
  onChange: (next: string[]) => void
  texts: SquadSelectTexts
}

function Marked({ text, query }: { text: string; query: string }) {
  const at = query ? text.toLowerCase().indexOf(query.toLowerCase()) : -1
  if (at < 0) return <>{text}</>
  return (
    <>
      {text.slice(0, at)}
      <span className={styles.match}>{text.slice(at, at + query.length)}</span>
      {text.slice(at + query.length)}
    </>
  )
}

export function SquadSelect({ label, options, value, onChange, texts }: SquadSelectProps) {
  const { attach, container } = useDialogPortal()
  const labelId = useId()
  const trigger = useRef<HTMLButtonElement>(null)
  const tags = useRef<HTMLUListElement>(null)
  const [pinned, setPinned] = useState<readonly string[]>(value)
  const byId = new Map(options.map(o => [o.id, o]))
  const chosen = value.flatMap(id => byId.get(id) ?? [])
  const top = options.filter(o => pinned.includes(o.id))
  const ordered = [...top, ...options.filter(o => !pinned.includes(o.id))].map(o => ({ ...o, text: o.name }))
  function toggle(id: string) {
    onChange(value.includes(id) ? value.filter(key => key !== id) : [...value, id])
  }
  function remove(id: string, at: number) {
    const buttons = tags.current?.querySelectorAll('button')
    const next = buttons?.[at + 1] ?? buttons?.[at - 1] ?? trigger.current
    next?.focus({ preventScroll: true })
    onChange(value.filter(key => key !== id))
  }
  return <div ref={attach} className={styles.root}>
    <div className={styles.select}>
      <span id={labelId} className={styles.label}>{label}</span>
      <DialogTrigger onOpenChange={open => { if (open) setPinned(value) }}>
        <SearchTrigger ref={trigger} className={styles.trigger} aria-label={[label, ...chosen.map(o => o.name)].join(', ')}>
          <span className={styles.chevron}><Icon name="chevronDown" size="md" /></span>
        </SearchTrigger>
        <Popover UNSTABLE_portalContainer={container} className={styles.popover} placement="bottom start" offset={6}>
          <Dialog className={styles.dialog} aria-label={label}>
            <SearchList options={ordered} texts={{ label, search: texts.search, empty: texts.empty, clear: texts.clearSearch }}
              selection={{ ids: value, multiple: true, onSelect: toggle }}
              classes={{ search: styles.search, input: styles.searchInput, list: styles.list, option: styles.row, empty: styles.empty, group: styles.group, clear: styles.searchClear }}
              render={{
                beforeInput: <span className={styles.searchIcon}><Icon name="search" /></span>,
                groupLabel: item => pinned.includes(item.id) ? texts.selectedGroup(top.length) : texts.allGroup,
                option: (o, query) => <>
                  <span className={styles.check} aria-hidden="true"><Icon name="check" size="sm" /></span>
                  <span className={styles.name}><Marked text={o.name} query={query} /></span>
                  {o.hint && <span className={styles.hint}>{o.hint}</span>}
                </>,
                footer: (term, found) => <div className={styles.footer}>
                  <span aria-live="polite">{term ? texts.foundFooter(found, options.length) : texts.selectedFooter(value.length, options.length)}</span>
                  {!term && value.length > 0 && <button type="button" className={styles.clear} onClick={() => onChange([])}>{texts.clearAll}</button>}
                </div>,
              }} />
          </Dialog>
        </Popover>
      </DialogTrigger>
    </div>
    <div className={styles.over}>
      {chosen.length === 0 ? <span className={styles.placeholder}>{texts.placeholder}</span> : <div className={styles.tags}>
        <ul aria-labelledby={labelId} className={styles.tagList} ref={tags}>
          {chosen.slice(0, VISIBLE_TAGS).map((o, at) => <li key={o.id} className={styles.tag}>
            {o.name}<button type="button" className={styles.tagRemove} aria-label={texts.remove + ' ' + o.name}
              onClick={() => remove(o.id, at)} onKeyDown={event => {
                const buttons = tags.current?.querySelectorAll('button')
                if (event.key === 'ArrowLeft') buttons?.[at - 1]?.focus()
                else if (event.key === 'ArrowRight') buttons?.[at + 1]?.focus()
                else if (event.key === 'Delete' || event.key === 'Backspace') remove(o.id, at)
                else return
                event.preventDefault()
              }}><Icon name="close" size="sm" /></button>
          </li>)}
        </ul>
        {chosen.length > VISIBLE_TAGS && <span className={styles.more}>+{chosen.length - VISIBLE_TAGS}</span>}
      </div>}
    </div>
  </div>
}
