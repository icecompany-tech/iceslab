import { useState } from 'react'
import { Button } from '@/ui/Button/Button'
import { Switch } from '@/ui/Switch/Switch'
import { fmtDateTime } from '@/lib/format'
import { useLocale } from '@/lib/i18n'
import { reason, useText } from './api'
import type { Architecture, ManagedCatalog, ManagedSettings } from './hooks/catalogApi'
import { Box, Choice, TextField } from './Primitives'
import s from './releases.module.css'

export function SourceForm({ initial, arches, pending, save, scan }: {
  arches: readonly Architecture[]
  initial: ManagedSettings; pending: boolean; save: (settings: ManagedSettings, saved: (stored: ManagedSettings) => void) => void; scan: () => void
}) {
  const t = useText()
  const [value, set] = useState(initial)
  const patch = (patch: Partial<ManagedSettings>) => set(previous => ({ ...previous, ...patch }))
  const selectedArches = value.arches.filter(arch => arches.includes(arch))
  const dirty = JSON.stringify(value) !== JSON.stringify(initial)
  const toggleArch = (arch: Architecture, selected: boolean) =>
    patch({ arches: selected ? [...value.arches, arch] : value.arches.filter(item => item !== arch) })
  return <Box title={t('Автоимпорт релизов', 'Automatic release import')} className={s.sourceBox + ' ' + s.sourceForm} extra={
    <div className={s.actions}><small>{value.enabled ? t('Включён', 'Enabled') : t('Выключен', 'Disabled')}</small>
      <Switch label={t('Включить автоимпорт', 'Enable auto-import')} labelHidden disabled={pending} checked={value.enabled} onChange={enabled => patch({ enabled })} />
    </div>
  }>
    <TextField label={t('Репозиторий GitHub', 'GitHub repository')} value={value.repository ?? ''} mono disabled={pending} change={repository => patch({ repository })} />
    <div className={s.split}>
      <Choice label={t('Канал', 'Channel')} value={String(value.prereleases)} disabled={pending} change={v => patch({ prereleases: v === 'true' })}
        values={[[ 'false', t('Стабильные релизы', 'Stable releases') ], [ 'true', t('Включая предварительные', 'Include prereleases') ]]} />
      <Choice label={t('Проверять источник', 'Check source')} value={String(value.intervalHours)} disabled={pending} change={v => patch({ intervalHours: Number(v) })}
        values={[[ '1', t('Каждый час', 'Hourly') ], [ '6', t('Каждые 6 часов', 'Every 6 hours') ], [ '24', t('Раз в сутки', 'Daily') ]]} />
    </div>
    <div><fieldset disabled={pending} className={s.checklist}>
      <legend>{t('Добавлять релизы для Linux', 'Add releases for Linux')}</legend>
      <div className={s.actions}>{arches.map(arch => <label key={arch}>
        <input type="checkbox" checked={value.arches.includes(arch)} onChange={e => toggleArch(arch, e.target.checked)} />{arch}
      </label>)}</div>
    </fieldset></div>
    <div className={s.dialogNote}>
      <strong>{t('Версии с видимостью «По правилу»', 'Versions with “By rule” visibility')}</strong>
      <p>{t('Показывать последнюю версию со ссылкой и SHA-256 для архитектуры. При установке нода скачает файл и проверит сумму.',
        'Show the latest version with a URL and SHA-256 for the architecture. The node downloads and verifies the file at installation.')}</p>
    </div>
    <div className={s.actions}>
      <Button variant="primary" disabled={!dirty || pending || !value.repository?.trim() || !selectedArches.length}
        onClick={() => save({ ...value, arches: selectedArches, repository: value.repository?.trim() ?? null }, set)}>{t('Сохранить настройки', 'Save settings')}</Button>
      <Button disabled={dirty || pending || !initial.repository} onClick={scan}>{t('Проверить сейчас', 'Check now')}</Button>
    </div>
  </Box>
}

export function LastCheck({ data, pending, retry }: {
  data: ManagedCatalog; pending: boolean; retry: (version: string, arch: Architecture) => void
}) {
  const t = useText()
  const { locale } = useLocale()
  const inspected = data.lastRun?.releases ?? []
  const failed = inspected.flatMap(release => release.assets.flatMap(asset => asset.issue
    ? [{ version: release.version, asset, issue: asset.issue }] : []))
  const showDate = (date: string | null) => date ? fmtDateTime(date, locale) : '—'
  return <Box title={t('Последняя проверка', 'Last check')} className={s.sourceBox}>
    <div className={s.checkMetadata}><strong>{showDate(data.lastRun?.at ?? data.checkedAt)}</strong>
      {data.nextCheckAt && <small>{t('Следующая проверка', 'Next check')} · {showDate(data.nextCheckAt)}</small>}
    </div>
    {data.lastError && !failed.some(item => item.issue === data.lastError) && <p role="alert" className={s.error}>{reason(data.lastError, t)}</p>}
    {failed.map(({ version, asset, issue }) => {
      const fallback = data.releases.find(row => row.visibleArches.includes(asset.arch))
      return <div className={s.dialogNote} key={version + ':' + asset.arch}>
        <strong role="alert" className={s.warn}>{version} · {t('ошибка импорта', 'import failed')} {asset.arch}</strong>
        <p>{asset.file} · {reason(issue, t)}</p>
        {fallback && <p>{t('В мастере доступна версия', 'Available in the wizard')} {fallback.version} · {asset.arch}</p>}
        <div><Button disabled={pending} onClick={() => retry(version, asset.arch)}>{t('Повторить для ', 'Retry for ') + asset.arch}</Button></div>
      </div>
    })}
    {inspected.map(release => {
      const registered = release.assets.filter(asset => asset.verified)
      return registered.length > 0 && <p key={release.version}>
        <strong>{release.version} · {t('Добавлены в каталог', 'Added to catalogue')}</strong>{' '}
        {registered.map(asset => asset.arch).join(' · ')}
      </p>
    })}
    {data.checkedAt && !data.lastError && !inspected.length && <p>{t('Проверка завершена.', 'Check complete.')}</p>}
  </Box>
}
