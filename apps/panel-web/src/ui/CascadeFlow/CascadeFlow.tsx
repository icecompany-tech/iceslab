import { Fragment } from 'react'
import styles from '@/ui/CascadeFlow/CascadeFlow.module.css'
import { useLocale } from '@/lib/i18n'
import { Flag } from '@/ui/Flag/Flag'

/** A point is a node, its colour the state; a ring is not a node: a named outbound has no leg of its own. */
export type FlowDot = 'ok' | 'down' | 'failed' | 'unknown' | 'off' | 'empty' | 'ring'

export interface FlowNode {
  key: string
  name: string
  address?: string
  country?: string | null
  version?: string | undefined
  dot: FlowDot
  note?: string
}

export interface FlowGroup {
  key: string
  title?: string
  code?: string | null
  /** A diamond and this word: the core picks among these nodes by measured latency. */
  balancer?: string
  nodes: readonly FlowNode[]
}

export interface FlowColumn {
  key: string
  title: string
  /** Who chooses at a fork. A diamond only when a balancer does, not when the client does. */
  caption?: string
  diamond?: boolean
  groups: readonly FlowGroup[]
}

export interface FlowLink {
  key: string
  over: string
  under: string
  tone?: 'danger' | 'pending'
}

export interface CascadeFlowProps {
  label: string
  columns: readonly FlowColumn[]
  links: readonly FlowLink[]
  legend?: string
}

const DOT = { ok: styles.ok, down: styles.down, failed: styles.failed, unknown: styles.unknown, off: styles.off, empty: styles.empty, ring: styles.ring } as const

function Hop({ column, step }: { column: FlowColumn; step: number }) {
  const { locale } = useLocale()
  const regions = new Intl.DisplayNames([locale], { type: 'region' })
  const pending = column.groups.every(group => group.nodes.every(node => node.dot === 'empty'))
  return (
    <div className={styles.hop} data-pending={pending}>
      <div className={styles.heading}>
        <span className={styles.step} aria-hidden>{String(step).padStart(2, '0')}</span>
        <span className={styles.hopTitle}>{column.title}</span>
        {column.diamond && <span className={styles.diamond} aria-hidden />}
      </div>
      {column.groups.map(group => (
        <div key={group.key} className={styles.group}>
          {(group.title || group.code || group.balancer) && (
            <div className={styles.groupLabel}>
              {group.code && <strong>{/^[A-Z]{2}$/.test(group.code) ? regions.of(group.code) : group.code}</strong>}
              {group.title && <span className={styles.tag}>{group.title}</span>}
              {group.balancer && <span className={styles.balancer}><span className={styles.diamond} aria-hidden />{group.balancer}</span>}
            </div>
          )}
          <ul className={styles.nodes}>
            {group.nodes.map(node => {
              const down = node.dot === 'down'
              const status = down ? (locale === 'ru' ? 'Нет связи' : 'Unreachable') : node.note
              const dot = <span className={`${styles.dot} ${DOT[node.dot]}`} aria-hidden />
              return (
                <li key={node.key} className={styles.node} data-state={node.dot}>
                  <div className={styles.nodeLine}>
                    {(!status || node.dot === 'ring') && dot}
                    {node.country && <Flag code={node.country} />}
                    <span className={styles.name}>{node.name}</span>
                  </div>
                  {node.address && <span className={styles.address}>{node.address}</span>}
                  {status && (
                    <div className={styles.details}>
                      <span className={styles.status} title={down ? node.note : undefined}>
                        {node.dot !== 'ring' && dot}
                        {down && <span className={styles.visuallyHidden}>{node.note}</span>}
                        <span aria-hidden={down}>{status}</span>
                      </span>
                      {node.dot === 'ok' && column.key !== 'exit' && node.version && <span>{node.version}</span>}
                    </div>
                  )}
                </li>
              )
            })}
          </ul>
        </div>
      ))}
      {column.caption && <div className={styles.caption}>{column.caption}</div>}
    </div>
  )
}

export function CascadeFlow({ label, columns, links, legend }: CascadeFlowProps) {
  return (
    <figure className={styles.flow} aria-label={label}>
      {legend && <figcaption className={styles.visuallyHidden}>{legend}</figcaption>}
      <div className={styles.line} tabIndex={0}>
        <div className={styles.track}>
          {columns.map((column, i) => {
            const link = links[i]
            return (
              <Fragment key={column.key}>
                <Hop column={column} step={i + 1} />
                {link && (
                  <div className={styles.link} data-tone={link.tone}>
                    <span className={styles.over}>{link.over}</span>
                    <span className={styles.wire} aria-hidden />
                    <span className={styles.under}>{link.under}</span>
                  </div>
                )}
              </Fragment>
            )
          })}
        </div>
      </div>
    </figure>
  )
}
