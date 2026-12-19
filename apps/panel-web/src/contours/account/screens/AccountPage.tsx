import { PasswordCard } from '@/contours/account/components/PasswordCard'
import { TokensCard } from '@/contours/account/components/TokensCard'
import { TwoFactorCard } from '@/contours/account/components/TwoFactorCard'
import styles from '@/contours/account/components/account.module.css'
import { DICT } from '@/contours/account/dict'
import { useSession } from '@/lib/auth/session'
import { use2faStatus, useTokens } from '@/contours/account/hooks/useAccount'
import { useLocale, useDict } from '@/lib/i18n'
import { fmtDateTime } from '@/lib/format'
import { Link } from 'react-router-dom'

export default function AccountPage() {
  const words = useDict(DICT)
  const {locale} = useLocale()
  const admin = useSession()
  const lastLogin = admin.data?.lastSuccessfulLoginAt
  const status = use2faStatus()
  const tokens = useTokens()
  return (
    <div className={styles.page}>
      <h1 className={styles.pageTitle}>{words.title}</h1>
      <div className={styles.formColumns}>
        <div className={styles.left}><PasswordCard /><TwoFactorCard /><TokensCard /></div>
        <aside className={styles.panel}>
          <h2 className={styles.panelTitle}>{locale === 'ru' ? 'Сводка учётки' : 'Account summary'}</h2>
          <dl className={styles.summary}>
            <dt>{locale === 'ru' ? 'Оператор' : 'Operator'}</dt><dd>{admin.data?.username ?? '—'}</dd>
            <dt>{locale === 'ru' ? 'Роль' : 'Role'}</dt><dd>{admin.data?.role ?? '—'}</dd>
            <dt>{locale === 'ru' ? 'Последний успешный вход' : 'Last successful sign-in'}</dt>
            <dd>{lastLogin ? <time dateTime={lastLogin}>{fmtDateTime(lastLogin, locale)}</time>
              : lastLogin === null ? (locale === 'ru' ? 'Нет записи' : 'No record') : '—'}</dd>
            <dt>2FA</dt><dd>{status.data ? (status.data.enabled ? (locale === 'ru' ? 'Вкл.' : 'On') : (locale === 'ru' ? 'Выкл.' : 'Off')) : '—'}</dd>
            <dt>{words.tokensTitle}</dt><dd>{tokens.data?.tokens.length ?? '—'}</dd>
          </dl>
          <p className={styles.note}>{locale === 'ru' ? 'По сохранённым записям журнала.' : 'Based on the retained audit log.'}{' '}
            <Link className={styles.link} to="/audit">{locale === 'ru' ? 'Открыть журнал' : 'Open audit log'}</Link>
          </p>
        </aside>
      </div>
    </div>
  )
}
