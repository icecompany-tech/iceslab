import { useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Field } from '@/ui/Field/Field'
import { arches, errorText, useText } from './api'
import { getUpstream, type Architecture, type UpstreamRelease, type Visibility } from './hooks/catalogApi'
import { Choice, LoadState, TextField } from './Primitives'
import s from './releases.module.css'

type Action = { pending: boolean; error: unknown; close: () => void }
type Download = { tag: string; arches: Architecture[]; visibility: Visibility }
function useVisibilityOptions(): [string, string][] {
  const t = useText()
  return [['hidden', t('Скрыть до ручного включения', 'Keep hidden until enabled')], ['auto', t('По правилу', 'By rule')],
    ['always', t('Всегда показывать', 'Always show')]]
}

function DownloadForm({ releases, submit, action }: { releases: UpstreamRelease[]; submit: (input: Download) => void; action: Action }) {
  const t = useText()
  const options = useVisibilityOptions()
  const [tag, setTag] = useState(releases[0]?.tag ?? '')
  const release = releases.find(row => row.tag === tag)
  const [selected, setSelected] = useState(() => release?.assets.map(asset => asset.arch) ?? [])
  const [visibility, setVisibility] = useState<Visibility>('hidden')
  return <>
    {release ? <>
      <Choice label={t('Релиз GitHub', 'GitHub release')} value={tag} disabled={action.pending}
        values={releases.map(row => [row.tag, row.tag + (row.prerelease ? t(' · предварительный', ' · prerelease') : t(' · стабильный', ' · stable'))])}
        change={value => { setTag(value); setSelected(releases.find(row => row.tag === value)?.assets.map(asset => asset.arch) ?? []) }} />
      <fieldset className={s.checklist}>
        <legend>{t('Файлы Linux', 'Linux files')} · {selected.length} / {release.assets.length}</legend>
        {release.assets.map(asset => <label key={asset.arch}>
          <input type="checkbox" checked={selected.includes(asset.arch)} disabled={action.pending} onChange={e =>
            setSelected(e.target.checked ? [...selected, asset.arch] : selected.filter(arch => arch !== asset.arch))} />
          <strong>{asset.arch}</strong> <code>{asset.file}</code>
        </label>)}
      </fieldset>
      <Choice label={t('После проверки SHA-256', 'After SHA-256 verification')} value={visibility} values={options} disabled={action.pending}
        change={value => setVisibility(value as Visibility)} />
      <p className={s.muted}>{t('Панель скачает выбранные ZIP-файлы. При несовпадении суммы файл останется недоступен для установки.',
        'The panel downloads the selected ZIP files. A file with a checksum mismatch remains unavailable for installation.')}</p>
    </> : <p role="status">{t('В источнике нет подходящих релизов', 'No matching upstream releases')}</p>}
    {action.error != null && <p role="alert" className={s.error}>{errorText(action.error, t)}</p>}
    <div className={s.dialogActions}>
      <Button disabled={action.pending} onClick={action.close}>{t('Отмена', 'Cancel')}</Button>
      <Button variant="primary" loading={action.pending} disabled={!release || !selected.length}
        onClick={() => submit({ tag, arches: selected, visibility })}>{t('Скачать файлы', 'Download files')} · {selected.length}</Button>
    </div>
  </>
}

export function DownloadDialog({ id, repository, ...props }: {
  id: string; repository: string; submit: (input: Download) => void; action: Action
}) {
  const t = useText()
  const source = useQuery({ queryKey: ['core-release-upstream', id, repository], queryFn: () => getUpstream(id), retry: false })
  return <Dialog size="window" title={t('Скачать с GitHub', 'Download from GitHub')} closeLabel={t('Закрыть', 'Close')} onClose={props.action.close}>
    <div className={s.catalogDialog + ' ' + s.importDialog}>
      <code>{repository}</code>
      {source.data ? <DownloadForm releases={source.data.releases} {...props} />
        : <LoadState error={source.error} retry={() => void source.refetch()} />}
    </div>
  </Dialog>
}

export function UploadDialog({ action, submit }: { action: Action; submit: (body: FormData) => void }) {
  const t = useText()
  const options = useVisibilityOptions()
  const [version, setVersion] = useState('')
  const [arch, setArch] = useState<Architecture>('amd64')
  const [digest, setDigest] = useState('')
  const [visibility, setVisibility] = useState<Visibility>('hidden')
  const [file, setFile] = useState<File>()
  const sha256 = digest.trim().toLowerCase()
  const valid = file && version.trim() && /^[a-f0-9]{64}$/.test(sha256)
  return <Dialog size="window" title={t('Своя сборка', 'Custom build')} closeLabel={t('Закрыть', 'Close')} onClose={action.close}>
    <form className={s.catalogDialog} onSubmit={event => {
      event.preventDefault()
      if (action.pending || !file || !valid) return
      const body = new FormData()
      body.append('metadata', JSON.stringify({ version: version.trim(), arch, sha256, visibility }))
      body.append('file', file)
      submit(body)
    }}>
      <TextField label={t('Версия', 'Version')} value={version} change={setVersion} required mono disabled={action.pending} />
      <Choice label={t('Архитектура', 'Architecture')} value={arch} values={arches.map(value => [value, value])} disabled={action.pending}
        change={value => setArch(value as Architecture)} />
      <Field label={t('Файл ZIP', 'ZIP file')}>{props =>
        <input {...props} type="file" accept=".zip,application/zip" required disabled={action.pending} onChange={event => setFile(event.target.files?.[0])} />}</Field>
      <TextField label={t('Ожидаемая SHA-256', 'Expected SHA-256')} value={digest} change={setDigest} required mono disabled={action.pending} />
      <Choice label={t('Видимость в мастере', 'Wizard visibility')} value={visibility} values={options} disabled={action.pending}
        change={value => setVisibility(value as Visibility)} />
      {action.error != null && <p role="alert" className={s.error}>{errorText(action.error, t)}</p>}
      <div className={s.dialogActions}>
        <Button disabled={action.pending} onClick={action.close}>{t('Отмена', 'Cancel')}</Button>
        <Button type="submit" variant="primary" loading={action.pending} disabled={!valid}>{t('Загрузить', 'Upload')}</Button>
      </div>
    </form>
  </Dialog>
}
