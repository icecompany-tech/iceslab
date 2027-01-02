import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useInsights } from '@/contours/insights/hooks/useInsights'
import { BarRow } from '@/contours/insights/components/BarRow'
import { DICT } from '@/contours/insights/dict'
import { perUserPerDay, shareOf } from '@/contours/insights/lib/requests'
import { HourBars } from '@/ui/HourBars/HourBars'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import { Segmented } from '@/ui/Segmented/Segmented'
import { StatCard } from '@/ui/StatCard/StatCard'
import { fmtNumber } from '@/lib/format'
import { failureText } from '@/lib/net/messages'
import { useDict, useLocale } from '@/lib/i18n'
import styles from '@/contours/insights/components/insights.module.css'

type Window = '7' | '30' | '90'
const WINDOWS: readonly Window[] = ['7', '30', '90']
const PER_DAY_DIGITS = 1
const AVG_DIGITS = 2

export default function InsightsPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const [windowDays, setWindowDays] = useState<Window>('7')
  const days = Number(windowDays)
  const query = useInsights(days)
  const data = query.data
  const requests = data?.subRequests
  const devices = data?.hwid
  const perDay = requests ? perUserPerDay(requests.total, requests.uniqueUsers, days) : null
  const requestLeader = Math.max(1, ...(requests?.byClient.map((item) => item.count) ?? []))
  const deviceLeader = Math.max(1, ...(devices?.distribution.map((item) => item.users) ?? []))
  const empty = data !== undefined && requests?.total === 0 && devices?.totalDevices === 0

  return (
    <div className={`${styles.page} ${styles.requests}`}>
      <div className={styles.toolbar}>
        <div>
          <h1 className={styles.pageTitle}>{locale === 'ru' ? 'Инсайты' : 'Insights'}</h1>
          <p className={styles.note}>{locale === 'ru' ? 'История запросов подписки и снимок HWID.' : 'Subscription request history and the HWID snapshot.'}</p>
        </div>
        <Segmented<Window> label={words.periodLabel} value={windowDays} onChange={setWindowDays} options={WINDOWS.map((value) => ({ value, label: words.days(Number(value)) }))} />
        <nav aria-label={locale === 'ru' ? 'Подробности' : 'Details'}>
          <Link className={styles.link} to="/requests">{locale === 'ru' ? 'Запросы' : 'Requests'}</Link>{' · '}
          <Link className={styles.link} to="/devices">{locale === 'ru' ? 'Устройства' : 'Devices'}</Link>
        </nav>
      </div>

      {query.isPending && <QueryLoading label={words.loading} />}
      {query.isError && <QueryFailed fullPage title={words.failedTitle} body={failureText(query.error, locale)} retryLabel={words.retry} onRetry={() => void query.refetch()} />}
      {empty && <section className={`${styles.empty} ${styles.devicesEmpty}`}><h2 className={styles.emptyTitle}>{locale === 'ru' ? 'Данных пока нет' : 'No data yet'}</h2><p>{locale === 'ru' ? 'Запросы подписки и устройства появятся после первого обращения клиента.' : 'Requests and devices appear after the first client fetch.'}</p></section>}
      {data && !empty && requests && devices && (
        <>
          <div className={styles.stats}>
            <StatCard label={words.statRequests} icon="routes" value={fmtNumber(requests.total, locale)} />
            <StatCard label={words.statUsers} icon="users" value={fmtNumber(requests.uniqueUsers, locale)} />
            <StatCard label={words.statPerDay} icon="overview" value={perDay === null ? '—' : perDay.toFixed(PER_DAY_DIGITS)} />
            <StatCard label={words.statTracked} icon="phone" value={fmtNumber(devices.totalDevices, locale)} />
            <StatCard label={words.statWithDevices} icon="users" value={fmtNumber(devices.usersWithDevices, locale)} />
            <StatCard label={words.statAvg} icon="overview" value={devices.avgDevicesPerUser.toFixed(AVG_DIGITS)} />
            <StatCard label={words.statAtLimit} icon="warn" value={fmtNumber(devices.atOrOverLimit, locale)} />
          </div>
          <div className={styles.columns}>
            <section className={styles.panel}>
              <h2 className={styles.panelTitle}>{words.requestsTitle}</h2>
              <p className={styles.note}>{words.requestsHint}</p>
              {requests.total === 0 ? <div className={styles.empty}><h3 className={styles.emptyTitle}>{words.noRequests}</h3><p>{words.noRequestsBody}</p></div> : <>
                {requests.byClient.slice(0, 8).map((item) => <BarRow key={item.client} label={item.client} value={fmtNumber(item.count, locale)} percent={shareOf(item.count, requestLeader)} />)}
                <HourBars label={words.byHour} values={requests.byHourUtc} title={words.hourTitle} />
              </>}
            </section>
            <section className={styles.panel}>
              <h2 className={styles.panelTitle}>{words.devicesTitle}</h2>
              <p className={styles.note}>{words.devicesHint}</p>
              {devices.totalDevices === 0 ? <div className={styles.empty}><h3 className={styles.emptyTitle}>{words.noDevices}</h3><p>{words.noDevicesBody}</p></div> : <>
                {devices.distribution.map((item, index) => <BarRow key={item.bucket} label={words.bucket(item.bucket)} value={words.usersCount(item.users)} percent={shareOf(item.users, deviceLeader)} tone={index === devices.distribution.length - 1 ? 'amber' : 'accent'} />)}
                <p className={styles.note}>{words.atLimit(devices.atOrOverLimit)}</p>
              </>}
            </section>
          </div>
        </>
      )}
    </div>
  )
}
