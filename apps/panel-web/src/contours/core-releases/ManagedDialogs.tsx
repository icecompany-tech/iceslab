import { useEffect, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import { catalogAdapters, type ManagedAdapter } from '@/lib/domain/coreCatalog'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Field, Input } from '@/ui/Field/Field'
import { errorText, githubAssetName, reason, useText } from './api'
import { getUpstream, type Architecture, type ManagedCatalog, type UpstreamRelease, type Visibility } from './hooks/catalogApi'
import { ArtifactLink, InstallationNote } from './ArtifactLink'
import { Choice, LoadState, TextField } from './Primitives'
import s from './releases.module.css'

type Action = { pending: boolean; error: unknown; close: () => void }
type Download = { tag: string; arches: Architecture[]; visibility: Visibility } | { releaseUrl: string }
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
      <Choice label={t('Видимость в мастере', 'Wizard visibility')} value={visibility} values={options} disabled={action.pending}
        change={value => setVisibility(value as Visibility)} />
      <InstallationNote />
    </> : <p role="status">{t('В источнике нет подходящих релизов', 'No matching upstream releases')}</p>}
    {action.error != null && <p role="alert" className={s.error}>{errorText(action.error, t)}</p>}
    <div className={s.dialogActions}>
      <Button disabled={action.pending} onClick={action.close}>{t('Отмена', 'Cancel')}</Button>
      <Button variant="primary" loading={action.pending} disabled={!release || !selected.length}
        onClick={() => submit({ tag, arches: selected, visibility })}>{t('Добавить в каталог', 'Add to catalogue')} · {selected.length}</Button>
    </div>
  </>
}

export function DownloadDialog({ id, repository, catalog, result, clearError, retry, submit, action }: {
  id: string; repository: string; catalog: ManagedCatalog; result: ManagedCatalog['importResult']
  clearError: () => void; retry: (version: string, arch: Architecture) => void; submit: (input: Download) => void; action: Action
}) {
  const t = useText()
  const [byLink, setByLink] = useState(true)
  const [url, setUrl] = useState('')
  const form = useRef<HTMLFormElement>(null)
  const status = useRef<HTMLHeadingElement>(null)
  useEffect(() => {
    if (result) status.current?.focus({ preventScroll: true })
    else if (byLink) form.current?.querySelector('input')?.focus({ preventScroll: true })
  }, [byLink, result])
  const source = useQuery({ queryKey: ['core-release-upstream', id, repository], queryFn: () => getUpstream(id), retry: false, enabled: !byLink && !result })
  const release = result && catalog.releases.find(row => row.version === result.version)
  const closeLabel = t('Закрыть', 'Close')
  return <Dialog size="window" title={t('Добавить с GitHub', 'Add from GitHub')} closeLabel={closeLabel} onClose={action.close}>
    <div className={s.catalogDialog + ' ' + s.importDialog}>
      {result ? <>
        <h3 ref={status} tabIndex={-1}>{t('Версия', 'Version')} {result.version}</h3>
        {result.assets.map(imported => {
          const asset = release?.assets.find(row => row.arch === imported.arch) ?? imported
          return <div key={asset.arch} className={s.dialogNote}>
            <strong>{asset.arch}</strong>
            {asset.verified && <span>{release?.visibleArches.includes(asset.arch)
              ? t('Доступна для установки', 'Available to install') : t('Добавлена, скрыта в мастере', 'Added, hidden in the wizard')}</span>}
            {asset.issue && <p className={s.warn}>{reason(asset.issue, t)}</p>}
            {!asset.verified && !asset.issue && <p>{t('Нет ссылки или SHA-256', 'Missing URL or SHA-256')}</p>}
            {(asset.issue || !asset.verified) && <div><Button disabled={action.pending} onClick={() => retry(result.version, asset.arch)}>
              {t('Повторить для ', 'Retry for ') + asset.arch}</Button></div>}
          </div>
        })}
        {action.error != null && <p role="alert" className={s.error}>{errorText(action.error, t)}</p>}
        <div className={s.dialogActions}><Button disabled={action.pending} onClick={action.close}>{closeLabel}</Button></div>
      </> : <>
        <div className={s.fileHead}><code>{repository}</code>
          <Button disabled={action.pending} onClick={() => { clearError(); setByLink(!byLink) }}>
            {byLink ? t('Выбрать из списка', 'Choose from list') : t('Вставить ссылку', 'Paste a link')}</Button></div>
        {byLink ? <form ref={form} className={s.catalogDialog} onSubmit={event => {
          event.preventDefault()
          if (!action.pending && url.trim()) submit({ releaseUrl: url.trim() })
        }}>
          <Field label={t('Ссылка на GitHub', 'GitHub URL')} error={action.error != null ? errorText(action.error, t) : undefined}
            hint={t('Ссылка на репозиторий добавит последний стабильный релиз. Можно также вставить ссылку на релиз или отдельный файл для Linux.',
              'A repository URL imports the latest stable release. You can also paste a release or Linux asset URL.')}>{props =>
              <Input {...props} type="url" required value={url} disabled={action.pending}
                placeholder={'https://github.com/' + repository + '/releases/latest'} onChange={event => {
                  if (action.error != null) clearError()
                  setUrl(event.target.value)
                }} />}</Field>
          <InstallationNote />
          {catalog.versionCeiling && <small>{t('Верхняя граница совместимости', 'Compatibility limit')} · {catalog.versionCeiling}</small>}
          <div className={s.dialogActions}>
            <Button disabled={action.pending} onClick={action.close}>{t('Отмена', 'Cancel')}</Button>
            <Button type="submit" variant="primary" loading={action.pending} disabled={!url.trim()}>{t('Добавить версию', 'Add version')}</Button>
          </div>
        </form> : source.data ? <DownloadForm releases={source.data.releases} action={action} submit={submit} />
          : <LoadState error={source.error} retry={() => void source.refetch()} />}
      </>}
    </div>
  </Dialog>
}

export interface CustomAsset {
  version: string; arch: Architecture; url: string; sha256: string; visibility: Visibility
}

export function CustomAssetDialog({ adapter, releases, existing, action, submit }: {
  adapter: ManagedAdapter; releases: ManagedCatalog['releases']; existing?: CustomAsset; action: Action; submit: (body: CustomAsset) => void
}) {
  const t = useText()
  const options = useVisibilityOptions()
  const [version, setVersion] = useState(existing?.version ?? '')
  const [arch, setArch] = useState<Architecture>(existing?.arch ?? 'amd64')
  const [digest, setDigest] = useState(existing?.sha256 ?? '')
  const [visibility, setVisibility] = useState<Visibility>(existing?.visibility ?? 'hidden')
  const [url, setUrl] = useState(existing?.url ?? '')
  const known = releases.find(row => row.version === version.trim())
  const registeredDigest = known?.assets.find(asset => asset.arch === arch)?.sha256 ?? existing?.sha256
  const sha256 = registeredDigest || digest.trim().toLowerCase()
  const wizardVisibility = known?.visibility ?? visibility
  const spec = catalogAdapters[adapter]
  const file = githubAssetName(url)
  const wrongFormat = Boolean(file && spec.suffix && !file.endsWith(spec.suffix))
  const valid = file && !wrongFormat && spec.arches.includes(arch) && version.trim() && /^[a-f0-9]{64}$/.test(sha256)
  const locked = Boolean(existing) || action.pending
  return <Dialog size="window" title={existing ? t('Добавить ссылку на сборку', 'Add a build URL') : t('Своя сборка', 'Custom build')}
    closeLabel={t('Закрыть', 'Close')} onClose={action.close}>
    <form className={s.catalogDialog} onSubmit={event => {
      event.preventDefault()
      if (!action.pending && valid) submit({ version: version.trim(), arch, url: url.trim(), sha256, visibility: wizardVisibility })
    }}>
      <TextField label={t('Версия', 'Version')} value={version} change={setVersion} required mono disabled={locked} />
      <Choice label={t('Архитектура', 'Architecture')} value={arch} values={spec.arches.map(value => [value, value])} disabled={locked}
        change={value => setArch(value as Architecture)} />
      <ArtifactLink value={url} onChange={setUrl} disabled={action.pending}
        format={spec.name + ' · Linux · ' + spec.format}
        error={wrongFormat ? t('Укажите файл с расширением ', 'Choose a file ending in ') + spec.suffix : undefined} />
      <TextField label={t('Ожидаемая SHA-256', 'Expected SHA-256')} value={registeredDigest || digest} change={setDigest} required mono
        disabled={action.pending || Boolean(registeredDigest)} />
      <Choice label={t('Видимость в мастере', 'Wizard visibility')} value={wizardVisibility} values={options} disabled={locked || Boolean(known)}
        change={value => setVisibility(value as Visibility)} />
      <InstallationNote />
      {action.error != null && <p role="alert" className={s.error}>{errorText(action.error, t)}</p>}
      <div className={s.dialogActions}>
        <Button disabled={action.pending} onClick={action.close}>{t('Отмена', 'Cancel')}</Button>
        <Button type="submit" variant="primary" loading={action.pending} disabled={!valid}>{existing
          ? t('Сохранить ссылку', 'Save URL') : t('Добавить в каталог', 'Add to catalogue')}</Button>
      </div>
    </form>
  </Dialog>
}
