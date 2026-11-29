import { useDict } from '@/lib/i18n'
import { DICT } from '@/contours/cascades/dict'
import styles from '@/contours/cascades/components/EmptyCascadeFlow.module.css'

export function EmptyCascadeFlow({ label, protocol }: { label: string; protocol: string }) {
  const words = useDict(DICT)
  function endpoint(number: number, title: string) {
    return (
      <div className={styles.endpoint}>
        <span className={styles.heading}><span>{number}</span> {title.toLowerCase()}</span>
        <svg width="10" height="10" viewBox="0 0 10 10" aria-hidden="true">
          <circle cx="5" cy="5" r="4.25" fill="none" stroke="currentColor" strokeWidth="1.5" />
        </svg>
        <span className={styles.value}>{words.notPicked.toLowerCase()}</span>
      </div>
    )
  }
  return (
    <figure aria-label={label} className={styles.figure}>
      <div className={styles.track}>
        {endpoint(1, words.stepEntry)}
        <div className={styles.link}>
          <span>{protocol.toLowerCase()}</span>
          <svg width="100%" height="2" aria-hidden="true">
            <line x1="0" x2="100%" y1="1" y2="1" stroke="currentColor" strokeWidth="1.5" strokeDasharray="3 3" />
          </svg>
        </div>
        {endpoint(2, words.stepExit)}
      </div>
    </figure>
  )
}
