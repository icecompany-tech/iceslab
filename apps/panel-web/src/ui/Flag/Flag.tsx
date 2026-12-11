import { FLAGS } from '@/ui/Flag/flags'
import styles from '@/ui/Flag/Flag.module.css'

const CROSS_AT = 5

/** Drawn when the flag is known; any other country reads as its code. */
export function Flag({ code }: { code: string | null }) {
  if (!code) return <span className={styles.flag} aria-hidden="true" />
  const upper = code.toUpperCase()
  const flag = FLAGS[upper] ?? FLAGS[upper === 'USA' ? 'US' : upper]
  if (!flag) return <span className={`${styles.flag} ${styles.code}`}>{upper}</span>
  const n = flag.colors.length
  return (
    <svg className={styles.flag} viewBox="0 0 18 13" preserveAspectRatio="none" role="img" aria-label={upper}>
      {flag.kind === 'kz' ? (
        <>
          <rect width="18" height="13" fill={flag.colors[0]} />
          <circle cx="10" cy="6.5" r="2.8" fill={flag.colors[1]} />
          <rect x="1.5" width="1.5" height="13" fill={flag.colors[1]} />
        </>
      ) : flag.kind === 'us' ? (
        <>
          {Array.from({ length: 13 }, (_, i) => (
            <rect key={`stripe-${i}`} y={i} width="18" height="1" fill={i % 2 === 0 ? flag.colors[0] : flag.colors[1]} />
          ))}
          <rect width="7.6" height="7" fill={flag.colors[2]} />
          {Array.from({ length: 9 }, (_, row) =>
            Array.from({ length: 6 }, (_, column) => (
              <circle
                key={`star-${row}-${column}`}
                cx={0.8 + column * 1.2 + (row % 2 ? 0.6 : 0)}
                cy={0.8 + row * 0.75}
                r="0.16"
                fill={flag.colors[1]}
              />
            )),
          )}
        </>
      ) : flag.kind === 'cross' ? (
        <>
          <rect width="18" height="13" fill={flag.colors[0]} />
          <rect x={CROSS_AT} width="3" height="13" fill={flag.colors[1]} />
          <rect y="5" width="18" height="3" fill={flag.colors[1]} />
        </>
      ) : (
        flag.colors.map((color, i) =>
          flag.kind === 'h' ? <rect key={i} y={(13 * i) / n} width="18" height={13 / n} fill={color} /> : <rect key={i} x={(18 * i) / n} width={18 / n} height="13" fill={color} />,
        )
      )}
    </svg>
  )
}
