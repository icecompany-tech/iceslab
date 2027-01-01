import { useEffect, useRef, useState } from 'react'
import { DICT } from '@/contours/users/dict'
import { readCardSnapshot } from '@/contours/users/hooks/useUsers'
import { downloadSubscriptionCard, subscriptionCard, validShutdownDate } from '@/contours/users/lib/subscriptionCard'
import { subscriptionUrl, withProtocol, type User } from '@/contours/users/lib/users'
import { useNow } from '@/lib/clock'
import { useDict, useLocale } from '@/lib/i18n'
import { Button } from '@/ui/Button/Button'
import { Field, Input } from '@/ui/Field/Field'
import styles from '@/contours/users/components/users.module.css'

interface Props {
  user: User
  link: string
  protocol: string | null
}

export function SubscriptionCard(props: Props) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const [open, setOpen] = useState(false)
  return (
    <>
      <Button size="md" wide aria-expanded={open} onClick={() => setOpen(!open)}>
        {open ? words.cardClose : words.cardOpen}
      </Button>
      {open && <CardForm key={JSON.stringify([locale, props.user.username])} {...props} />}
    </>
  )
}

function CardForm({ user, link, protocol }: Props) {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const now = useNow()
  const [day, setDay] = useState('')
  const [state, setState] = useState<'idle' | 'checking' | 'error' | 'ready'>('idle')
  const busy = state === 'checking'
  const pending = useRef<symbol | null>(null)
  useEffect(() => () => { pending.current = null }, [user.id, user.username, link, protocol, locale])

  const download = async () => {
    if (pending.current || !validShutdownDate(day)) return
    const attempt = Symbol()
    pending.current = attempt
    setState('checking')
    try {
      const { user: current, panel, endpoints } = await readCardSnapshot(user.id, protocol)
      if (pending.current !== attempt) return
      const url = subscriptionUrl(current.subscriptionToken, panel)
      if (current.id !== user.id || current.username !== user.username || current.subscriptionToken !== user.subscriptionToken ||
        current.status !== 'active' || current.subRevokedAt !== null ||
        (current.expireAt !== null && !(Date.parse(current.expireAt) > now())) ||
        (current.trafficLimitBytes !== null && current.trafficUsedBytes >= current.trafficLimitBytes) ||
        (protocol !== null && !endpoints?.some((entry) => entry.protocol === protocol)) ||
        !url || withProtocol(url, protocol) !== link) {
        setState('error')
        return
      }
      downloadSubscriptionCard(subscriptionCard(link, day, locale))
      setState('ready')
    } catch {
      if (pending.current === attempt) setState('error')
    } finally {
      if (pending.current === attempt) pending.current = null
    }
  }
  return (
    <>
      <div className={styles.grayLine}>{words.cardHelp}</div>
      <Field label={words.cardDay} hint={words.cardDayHint} requiredValue={day}>
        {(a11y) => <Input {...a11y} type="date" value={day} disabled={busy} onChange={(e) => { setDay(e.target.value); setState('idle') }} />}
      </Field>
      <Button size="md" wide loading={busy} disabled={!validShutdownDate(day)} onClick={() => void download()}>{words.cardDownload}</Button>
      {state === 'error' && <div role="alert">{words.cardFailed}</div>}
      {state === 'ready' && <div role="status">{words.cardReady}</div>}
    </>
  )
}
