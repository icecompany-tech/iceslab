import type { ReactNode } from 'react'
import styles from './routingScreens.module.css'
import { Icon } from '@/ui/Icon/Icon'

export function RoutingState({ title, body, error, children }: { title: string; body?: string; error?: boolean; children?: ReactNode }) {
  return <section className={styles.state} role={error ? 'alert' : undefined}>
    <Icon name={error ? 'warn' : 'routes'} size="xl" />
    <h2>{title}</h2>
    {body && <p className={styles.muted}>{body}</p>}
    {children}
  </section>
}
