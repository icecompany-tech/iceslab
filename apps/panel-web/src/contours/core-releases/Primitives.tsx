import { type ReactNode } from 'react'
import { Field, Input } from '@/ui/Field/Field'
import { Select } from '@/ui/Select/Select'
import { Button } from '@/ui/Button/Button'
import { errorText, useText } from './api'
import s from './releases.module.css'

export function Box({ title, extra, children, className }: { title: string; extra?: ReactNode; children: ReactNode; className?: string }) {
  return <section className={className ? s.box + ' ' + className : s.box}><div className={s.boxHead}><h2>{title}</h2>{extra}</div>{children}</section>
}
export function TextField({ label, value, change, placeholder, mono = false, required = false, disabled = false }: {
  label: string; value: string; change: (v: string) => void; placeholder?: string; mono?: boolean; required?: boolean; disabled?: boolean
}) {
  return <Field label={label} requiredValue={required && !disabled ? value : undefined}>{a => <Input {...a} required={required} disabled={disabled} value={value} placeholder={placeholder} mono={mono} onChange={e => change(e.target.value)} />}</Field>
}
export function Choice({ label, value, values, change, disabled = false }: { label: string; value: string; values: [string, string][]; change: (v: string) => void; disabled?: boolean }) {
  return <Field label={label}>{a => <Select {...a} value={value} disabled={disabled} options={values.map(([v, text]) => ({ value: v, label: text }))} onChange={e => change(e.target.value)} />}</Field>
}
export function LoadState({ error, retry }: { error: unknown; retry: () => void }) {
  const t = useText()
  return <div className={s.box} role="status">{error ? <>{errorText(error, t)} <Button onClick={retry}>{t('Повторить', 'Retry')}</Button></> : t('Загрузка…', 'Loading…')}</div>
}
