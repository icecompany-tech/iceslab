import { type ReactNode } from 'react'
import { useLocale } from '@/lib/i18n'
import { Button } from '@/ui/Button/Button'
import styles from './http.module.css'

export function RegistryRows({ columns, children, total, offset, limit, move }: {
  columns: string[]; children: ReactNode; total: number; offset: number; limit: number; move: (offset: number) => void
}) {
  const { locale } = useLocale()
  return <>
    <div className={styles.scroll}>
      <table><thead><tr>{columns.map(col => <th key={col} scope="col">{col}</th>)}</tr></thead><tbody>{children}</tbody></table>
    </div>
    {(offset > 0 || total > limit) && <div className={styles.toolbar}>
      <Button size="sm" disabled={offset === 0} onClick={() => move(Math.max(0, offset-limit))}>{locale === 'ru' ? 'Назад' : 'Previous'}</Button>
      <span>{Math.min(offset+1,total)}–{Math.min(offset+limit,total)} / {total}</span>
      <Button size="sm" disabled={offset+limit >= total} onClick={() => move(offset+limit)}>{locale === 'ru' ? 'Дальше' : 'Next'}</Button>
    </div>}
  </>
}
