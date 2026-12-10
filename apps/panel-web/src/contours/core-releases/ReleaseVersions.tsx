import { useRef, useState } from 'react'
import { Button } from '@/ui/Button/Button'
import { Chip } from '@/ui/Chip/Chip'
import { Icon } from '@/ui/Icon/Icon'
import { Popover } from '@/ui/Popover/Popover'
import { Box } from './Primitives'
import { reason, useText } from './api'
import { visibilities, type Visibility } from './hooks/catalogApi'
import s from './releases.module.css'

export type VersionRow = {
  id: string
  label: string
  origin: string
  visibility: Visibility
  recommended: boolean
  visible: boolean
  canRecommend: boolean
  canShow: boolean
  assets: { arch: string; verified: boolean; issue?: string | null }[]
}

function useVisibilityLabels() {
  const t = useText()
  return {
    always: [t('Всегда показывать', 'Always show'), t('Оставить в списке после выхода новых релизов.', 'Keep in the list when newer releases arrive.')],
    auto: [t('По правилу', 'By rule'), t('Учитывать настройки автоимпорта.', 'Use the auto-import visibility rule.')],
    hidden: [t('Скрыть', 'Hide'), t('Убрать из выбора для новых установок.', 'Remove from the choices for new installations.')],
  }
}

function VisibilityMenu({ row, pending, onChange }: { row: VersionRow; pending: boolean; onChange: (visibility: Visibility) => void }) {
  const t = useText()
  const labels = useVisibilityLabels()
  const opener = useRef<HTMLSpanElement>(null)
  return <span ref={opener}><Popover fitViewport trigger={props =>
    <Button {...props} size="sm" aria-disabled={pending || undefined} onClick={() => { if (!pending) props.onClick() }} aria-label={row.label + ' · ' + t('Видимость в мастере', 'Wizard visibility')}>
      {labels[row.visibility][0]} <Icon name="chevronDown" size="sm" />
    </Button>}>
    {close => <div className={s.visibilityMenu} aria-label={t('Видимость в мастере', 'Wizard visibility')}>
      <strong>{row.label} · {t('видимость в мастере', 'wizard visibility')}</strong>
      {visibilities.map(value => <button key={value} type="button" aria-pressed={value === row.visibility}
        disabled={pending || (value === 'hidden' ? row.recommended : !row.canShow)} onClick={() => {
          opener.current?.querySelector('button')?.focus({ preventScroll: true })
          if (value !== row.visibility) onChange(value)
          close()
        }}>
        <b>{labels[value][0]}</b><small>{labels[value][1]}</small>
      </button>)}
      <small>{t('На нодах с закреплённой версией выбор сохранится.', 'Nodes with a pinned version keep their selection.')}</small>
    </div>}
  </Popover></span>
}

export function ReleaseVersions({ rows, pending, setVisibility, recommend, addAssetUrl }: {
  rows: VersionRow[]
  pending: boolean
  setVisibility: (row: VersionRow, visibility: Visibility) => void
  recommend: (row: VersionRow) => void
  addAssetUrl?: (version: string, arch: string, button: HTMLButtonElement) => void
}) {
  const t = useText()
  const [filter, setFilter] = useState('all')
  const visible = rows.filter(row => row.visible).length
  const shown = rows.filter(row => filter === 'all' || (filter === 'visible') === row.visible)
  const headings = [
    t('Версия', 'Version'), t('Файлы для Linux', 'Linux files'), t('Данные для установки', 'Install metadata'),
    t('Видимость в мастере', 'Wizard visibility'), t('По умолчанию', 'Default'),
  ]
  return <Box title={t('Версии в каталоге', 'Catalogue versions')} className={s.versionsBox} extra={<div className={s.actions}>
    {[['all', t('Все', 'All'), rows.length], ['visible', t('В мастере', 'In wizard'), visible], ['hidden', t('Скрытые', 'Hidden'), rows.length - visible]].map(([id, label, count]) =>
      <Chip key={id} label={label + ' ' + count} active={filter === id} onClick={() => setFilter(String(id))} />)}
  </div>}>
    <div className={s.table + ' ' + s.versionTable}><table><thead><tr>{headings.map(title => <th key={title} scope="col">{title}</th>)}</tr></thead>
      <tbody>{shown.map(row => {
        const available = row.assets.filter(asset => asset.verified)
        const issues = row.assets.filter(asset => asset.issue)
        return <tr key={row.id}>
          <th scope="row"><code>{row.label}</code><small>{row.origin}</small></th>
          <td data-label={headings[1]}>{row.assets.map(asset => asset.arch).join(' · ') || '—'}</td>
          <td data-label={headings[2]}>{available.length > 0 && <span className={s.verified}>{t('Ссылка и SHA-256', 'URL and SHA-256')}</span>}
            {issues.map(asset => <small key={asset.arch} className={s.warn}>{asset.arch} · {reason(asset.issue!, t)}
              {(asset.issue === 'ARTIFACT_URL_REQUIRED' || asset.issue === 'ARTIFACT_URL_INVALID') && addAssetUrl && <Button size="sm" disabled={pending} aria-label={t('Добавить ссылку', 'Add URL') + ' · ' + row.label + ' · ' + asset.arch}
                onClick={event => addAssetUrl(row.id, asset.arch, event.currentTarget)}>{t('Добавить ссылку', 'Add URL')}</Button>}
            </small>)}
            {!available.length && !issues.length && t('Нет данных', 'No metadata')}</td>
          <td data-label={headings[3]}>{!row.canShow && row.visibility === 'hidden' ? t('Скрыта', 'Hidden') :
            <VisibilityMenu row={row} pending={pending} onChange={visibility => setVisibility(row, visibility)} />}</td>
          <td data-label={headings[4]}>{row.recommended ? t('Выбрана', 'Selected') : row.canRecommend
            ? <Button size="sm" disabled={pending} onClick={() => recommend(row)} aria-label={t('Выбрать ', 'Select ') + row.label}>{t('Выбрать', 'Select')}</Button> : '—'}</td>
        </tr>
      })}</tbody>
    </table></div>
    {shown.length === 0 && <p role="status">{t('Нет версий для этого фильтра', 'No versions for this filter')}</p>}
  </Box>
}
