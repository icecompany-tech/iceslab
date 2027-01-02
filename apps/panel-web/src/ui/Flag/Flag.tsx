import styles from '@/ui/Flag/Flag.module.css'
import { FLAG_ASSETS, TEXT_FALLBACK_CODES } from '@/ui/Flag/flagAssets'

/** Render a local flag-icons SVG; an unknown country remains readable as its code. */
export function Flag({ code }: { code: string | null }) {
  if (!code) return <span className={styles.flag} aria-hidden="true" />
  const upper = code.toUpperCase()
  const normalized = upper === 'USA' ? 'US' : upper
  const asset = TEXT_FALLBACK_CODES.has(normalized) ? undefined : FLAG_ASSETS[normalized]
  if (!asset) return <span className={`${styles.flag} ${styles.code}`}>{upper}</span>
  return <img className={styles.flag} src={asset} alt={upper} />
}
