import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Link, useNavigate } from 'react-router-dom'
import { Button } from '@/ui/Button/Button'
import { Icon } from '@/ui/Icon/Icon'
import { Switch } from '@/ui/Switch/Switch'
import { InstallationNote } from './ArtifactLink'
import { Box, Choice, LoadState, TextField } from './Primitives'
import { catalogKey, choicesKey, inventoryKey, errorText, reason, useText, type Release, type Settings } from './api'
import { useCatalog, write } from './hooks/useCatalog'
import s from './releases.module.css'

function SourceForm({ initial, save, busy, checkedAt }: { initial: Settings; save: (v: Settings) => void; busy: boolean; checkedAt: string | null }) {
  const t = useText()
  const [form, set] = useState(initial)
  const patch = (v: Partial<Settings>) => set(prev => ({ ...prev, ...v }))
  return <Box title={t('Автоимпорт', 'Auto-import')} extra={<Switch label={t('Включить автоимпорт', 'Enable auto-import')} labelHidden checked={form.enabled} onChange={enabled => patch({ enabled })} />}>
    <TextField label={t('Источник GitHub', 'GitHub repository')} value={form.repository} mono change={repository => patch({ repository })} />
    <Choice label={t('Канал', 'Channel')} value={String(form.prereleases)} values={[
      ['false', t('Стабильные релизы', 'Stable releases')], ['true', t('Включая предварительные', 'Include prereleases')],
    ]} change={v => patch({ prereleases: v === 'true' })} />
    <Choice label={t('Проверять источник', 'Check source')} value={String(form.intervalHours)} values={[
      ['1', t('Каждый час', 'Hourly')], ['6', t('Каждые 6 часов', 'Every 6 hours')], ['24', t('Раз в сутки', 'Daily')],
    ]} change={v => patch({ intervalHours: Number(v) })} />
    <Choice label={t('Релизы со ссылками и SHA-256', 'Releases with URLs and SHA-256')} value={String(form.autoPublish)} values={[
      ['false', t('Сохранять черновик', 'Save a draft')], ['true', t('Публиковать в мастере', 'Publish in the wizard')],
    ]} change={v => patch({ autoPublish: v === 'true' })} />
    <div><Button disabled={busy || JSON.stringify(form) === JSON.stringify(initial)} onClick={() => save(form)}>{t('Сохранить настройки', 'Save settings')}</Button></div>
    <small className={s.muted}>{checkedAt ? t('Последняя проверка: ', 'Last check: ') + new Date(checkedAt).toLocaleString() : t('Источник ещё не проверяли', 'Source has not been checked yet')}</small>
  </Box>
}

export default function ReleasesPage() {
  const t = useText()
  const navigate = useNavigate()
  const query = useCatalog()
  const client = useQueryClient()
  const [id, select] = useState('')
  const mutation = useMutation({ mutationFn: (op: { path: string; method: 'POST' | 'PUT'; body: unknown }) => write(op.path, op.method, op.body),
    onSettled: async () => { await Promise.all([client.invalidateQueries({ queryKey: catalogKey }), client.invalidateQueries({ queryKey: choicesKey }), client.invalidateQueries({ queryKey: inventoryKey })]) },
  })
  if (!query.data) return <LoadState error={query.error} retry={() => void query.refetch()} />
  const { releases, settings, checkedAt, lastError, recommended } = query.data
  const active = releases.find(r => r.id === id) ?? releases[0]
  const run = (path: string, method: 'POST' | 'PUT', body: unknown) => mutation.mutate({ path, method, body })
  const state = (r: Release) => r.published && r.label === recommended ? t('Рекомендуемая', 'Recommended') : r.published ? t('Доступна в мастере', 'Available to install') : r.issue ? t('Нужна проверка', 'Needs review') : t('Черновик', 'Draft')
  return <div className={s.page}>
    <header className={s.header}><div className={s.actions}><Button aria-label={t('К каталогу ядер', 'Back to core catalogue')} onClick={() => navigate('/core-releases')}><Icon name="chevronLeft" /></Button><h1>{t('Релизы Hysteria 2', 'Hysteria 2 releases')}</h1></div><div className={s.actions}>
      <Button size="md" loading={mutation.isPending} onClick={() => run('/scan', 'POST', {})}>{t('Проверить сейчас', 'Check now')}</Button>
      <Button size="md" variant="primary" onClick={() => navigate('/core-releases/custom')}>{t('+ Своя сборка', '+ Custom build')}</Button>
    </div></header>
    {mutation.isError && <div className={s.error} role="alert">{errorText(mutation.error, t)}</div>}
    <div className={s.grid}><div className={s.stack}>
      <Box title={t('Версии', 'Versions')} extra={<small>{releases.length}</small>}>
        <div className={s.table}><table><thead><tr><th>{t('Версия', 'Version')}</th><th>{t('Источник', 'Source')}</th><th>{t('Состояние', 'Status')}</th></tr></thead>
          <tbody>{releases.map(r => <tr key={r.id} className={active?.id === r.id ? s.selected : undefined}>
            <td><button type="button" className={s.pick} aria-pressed={active?.id === r.id} onClick={() => select(r.id)}>{r.label}</button><small>{r.tag}</small></td>
            <td>{r.origin === 'custom' ? t('Своя сборка', 'Custom build') : r.origin === 'builtin' ? t('GitHub · встроенная', 'GitHub · built-in') : 'GitHub'}</td>
            <td>{state(r)}{r.issue && <small className={s.warn}>{reason(r.issue, t)}</small>}</td>
          </tr>)}</tbody></table></div>
      </Box>
      {active && <Box title={t('Файлы версии ', 'Release assets · ') + active.label} extra={<small>{state(active)}</small>}>
        <div className={s.table}><table><thead><tr><th>{t('Архитектура', 'Architecture')}</th><th>{t('Файл', 'File')}</th><th>SHA-256</th></tr></thead>
          <tbody>{active.assets.map(a => <tr key={a.arch}><td>{a.arch}</td><td><code>{a.file}</code></td>
            <td><code title={a.sha256 ?? ''}>{a.sha256 ? a.sha256.slice(0, 9) + '…' + a.sha256.slice(-8) : '—'}</code>
              <small>{a.verified ? t('Ссылка и SHA-256', 'URL and SHA-256') : t('Не хватает данных', 'Missing metadata')}</small></td></tr>)}</tbody></table></div>
        <div className={s.actions}>
          {active.issue && active.origin === 'github' && active.repository === settings.repository && <Button disabled={mutation.isPending} onClick={() => run('/scan', 'POST', {})}>{t('Проверить повторно', 'Recheck')}</Button>}
          {active.origin === 'custom' && !active.published && <Link className={s.link} to={'/core-releases/custom/' + active.id}>{active.issue === 'ARTIFACT_URL_REQUIRED' ? t('Добавить ссылки', 'Add URLs') : t('Открыть черновик', 'Edit draft')}</Link>}
          {!active.published && !active.issue && <Button variant="primary" disabled={mutation.isPending} onClick={() => run('/' + active.id + '/publish', 'POST', { revision: active.revision })}>{t('Опубликовать', 'Publish')}</Button>}
          {active.repository && active.tag && <a className={s.link} href={'https://github.com/' + active.repository + '/releases/tag/' + encodeURIComponent(active.tag)} target="_blank" rel="noreferrer">GitHub</a>}
        </div>
        <InstallationNote />
      </Box>}
    </div><div className={s.stack}>
      <SourceForm checkedAt={checkedAt} key={JSON.stringify(settings)} initial={settings} busy={mutation.isPending} save={v => run('/source', 'PUT', v)} />
      <Box title={t('Версия по умолчанию', 'Default version')}>
        <strong>{recommended ?? '—'}</strong><p>{releases.some(row => row.label === recommended && row.published)
          ? t('Используется при следующей установке, если версия на ноде не закреплена.', 'Used on the next installation when the node has no version pin.')
          : t('Версия по умолчанию недоступна. Выберите опубликованную сборку или дополните текущую ссылками.', 'The default release is unavailable. Select a published build or add URLs to the current one.')}</p>
        {active?.published && active.label !== recommended && <Button disabled={mutation.isPending} onClick={() => run('/recommendation', 'PUT', { label: active.label })}>{t('Рекомендовать ', 'Recommend ') + active.label}</Button>}
      </Box>

      {lastError && <div role="alert" className={s.warn}>{reason(lastError, t)}</div>}
    </div></div>
  </div>
}
