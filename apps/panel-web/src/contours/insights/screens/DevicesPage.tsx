import { HWID_DEVICE_RETENTION_DAYS } from '@iceslab/shared'
import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { fmtDateTime } from '@/lib/format'
import { requestVoid } from '@/lib/net/client'
import { Chip } from '@/ui/Chip/Chip'
import { Button } from '@/ui/Button/Button'
import { Confirm } from '@/ui/Dialog/Confirm'
import { devices, type Device } from '@/contours/insights/lib/details'
import { useQuery } from '@tanstack/react-query'
import { request } from '@/lib/net/client'
import { RegistryRows } from '@/contours/insights/components/RegistryRows'
import { Input } from '@/ui/Field/Field'
import { PAGE_SIZE, oldServer } from '@/contours/insights/lib/details'
import { Link } from 'react-router-dom'
import { BarRow } from '@/contours/insights/components/BarRow'
import styles from '@/contours/insights/components/insights.module.css'
import { DICT } from '@/contours/insights/dict'
import { useInsights } from '@/contours/insights/hooks/useInsights'
import { shareOf } from '@/contours/insights/lib/requests'
import { fmtNumber } from '@/lib/format'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import { Banner } from '@/ui/Banner/Banner'
import { QueryFailed, QueryLoading } from '@/ui/QueryState/QueryState'
import { StatCard } from '@/ui/StatCard/StatCard'

const SNAPSHOT_DAYS = 7
const AVG_DIGITS = 2

export default function DevicesPage() {
  const words = useDict(DICT)
  const { locale } = useLocale()
  const [search, setSearch] = useState('')
  const [atLimit, setAtLimit] = useState(false)
  const [offset, setOffset] = useState(0)
  const [selected, setSelected] = useState<Device | null>(null)
  const client = useQueryClient()
  const list = useQuery({queryKey:['device-registry', search, atLimit, offset], retry:false,
    queryFn:() => request('/api/hwid-devices', devices, {params:{search, atLimit, offset, limit:PAGE_SIZE}})})
  const legacy = oldServer(list.error)
  const aggregate = useInsights(SNAPSHOT_DAYS, legacy)
  const query = legacy ? aggregate : list
  const registry = list.data
  const data = registry ? {totalDevices:registry.total, usersWithDevices:registry.users,
    avgDevicesPerUser:registry.users ? registry.total / registry.users : 0,
    atOrOverLimit:registry.atLimit, distribution:registry.distribution} : legacy ? aggregate.data?.hwid : undefined
  const reset = useMutation({
    mutationFn:(id:string) => requestVoid('/api/hwid-devices/'+encodeURIComponent(id), {method:'DELETE'}),
    onSuccess:() => {
      setSelected(null)
      if (registry?.rows.length === 1) setOffset(Math.max(0,offset-PAGE_SIZE))
      void client.invalidateQueries({queryKey:['device-registry']})
      void client.invalidateQueries({queryKey:['insights']})
    },
  })
  const ru = locale === 'ru'
  const resetLabel = ru ? 'Сбросить' : 'Reset'
  const filterLabel = ru ? 'На лимите' : 'At limit'
  const searchLabel = ru ? 'Юзер, устройство или HWID' : 'User, device or HWID'
  const top = data ? Math.max(0, ...data.distribution.map((d) => d.users)) : 0
  const failure = query.isError && <QueryFailed fullPage title={words.failedTitle} body={failureText(query.error, locale)} retryLabel={words.retry} onRetry={() => void query.refetch()} />

  if (!search && !atLimit && offset === 0) {
    if (!data && failure) return failure
    if (data?.totalDevices === 0 && !query.isError) return (
      <section className={`${styles.empty} ${styles.devicesEmpty}`}>
        <h1 className={styles.emptyTitle}>{words.noDevices}</h1>
        <p>{words.noDevicesBody}</p>
      </section>
    )
  }

  return (
    <div className={styles.page}>
      <div>
        <h1 className={styles.pageTitle}>{words.devicesTitle}</h1>
        <p className={styles.note}>{words.devicesHint}</p>
      </div>
      {!legacy && <div className={styles.toolbar}>
        <Chip label={filterLabel} active={atLimit} onClick={() => {setAtLimit(!atLimit); setOffset(0)}} />
        <Input type="search" aria-label={searchLabel} placeholder={searchLabel} maxLength={160} value={search} onChange={e => {setSearch(e.target.value); setOffset(0)}} />
      </div>}
      {query.isPending && <QueryLoading label={words.loading} />}
      {failure}
      {data && (
        <div className={styles.stats}>
          <StatCard label={words.statTracked} icon="phone" value={fmtNumber(data.totalDevices, locale)} />
          <StatCard label={words.statWithDevices} icon="users" value={fmtNumber(data.usersWithDevices, locale)} />
          <StatCard label={words.statAvg} icon="overview" value={data.avgDevicesPerUser.toFixed(AVG_DIGITS)} />
          <StatCard label={legacy ? words.statAtLimit : filterLabel} icon="warn" value={fmtNumber(data.atOrOverLimit, locale)}>
            <p className={styles.note}>{legacy ? words.limitNote : (ru ? "Учитывается действующий лимит юзера или сквада." : "Includes the effective user or squad limit.")}</p>
          </StatCard>
        </div>
      )}
      {data && data.atOrOverLimit > 0 && (
        <Banner tone="warn">
          {words.atLimit(data.atOrOverLimit)} {legacy && words.atLimitNote}
        </Banner>
      )}
      {data && data.totalDevices === 0 && (
        <div className={styles.empty}>
          <h2 className={styles.emptyTitle}>{search || atLimit ? (ru ? 'Нет подходящих устройств' : 'No matching devices') : words.noDevices}</h2>
          {!search && !atLimit && <p>{words.noDevicesBody}</p>}
        </div>
      )}
      {data && data.totalDevices > 0 && (
        <div className={styles.columns}>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.perUser}</h2>
            {data.distribution.map((d, i) => (
              <BarRow key={d.bucket} label={words.bucket(d.bucket)} value={words.usersCount(d.users)} percent={shareOf(d.users, top)} tone={i === data.distribution.length - 1 ? 'amber' : 'accent'} />
            ))}
          </section>
          <section className={styles.panel}>
            <h2 className={styles.panelTitle}>{words.howTitle}</h2>
            <p className={styles.note}>{words.how(HWID_DEVICE_RETENTION_DAYS)}</p>
            <Link className={styles.link} to="/users">
              {words.openUsers}
            </Link>
          </section>
        </div>
      )}
      {registry && (registry.total > 0 || offset > 0) && <RegistryRows columns={ru ? ['Юзер','Устройство','HWID','Клиент','Впервые','Последний раз','Мест','Действия'] : ['User','Device','HWID','Client','First seen','Last seen','Slots','Actions']}
        total={registry.total} offset={offset} limit={PAGE_SIZE} move={setOffset}>
        {registry.rows.map(row => <tr key={row.id}>
          <th scope="row">{row.username}</th><td>{row.label || '—'}</td><td>{row.hwid}</td><td>{row.client || '—'}</td>
          <td>{fmtDateTime(row.firstSeenAt,locale)}</td><td>{fmtDateTime(row.lastSeenAt,locale)}</td><td>{row.used} / {row.cap ?? '∞'}</td>
          <td><Button size="sm" onClick={() => {reset.reset(); setSelected(row)}}>{resetLabel}</Button></td>
        </tr>)}
      </RegistryRows>}
      {selected && <Confirm title={resetLabel+' '+(selected.label || selected.hwid)+(ru ? ' у ' : ' · ')+selected.username+'?'}
        labels={{confirm:resetLabel,cancel:ru ? 'Отмена' : 'Cancel'}} state={{busy:reset.isPending,error:reset.isError ? failureText(reset.error,locale) : null}}
        onClose={() => {if (!reset.isPending) setSelected(null)}} onConfirm={() => reset.mutate(selected.id)}>
        <p className={styles.deviceResetCopy}>{ru ? 'Освободится 1 место'+(selected.cap ? ' из '+selected.cap : '')+'. Следующий запрос с этого устройства займёт его снова.' : 'This frees one slot'+(selected.cap ? ' out of '+selected.cap : '')+'. The next request from this device will use it again.'}</p>
      </Confirm>}
    </div>
  )
}
