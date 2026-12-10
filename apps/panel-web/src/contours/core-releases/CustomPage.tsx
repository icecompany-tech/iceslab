import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Button } from '@/ui/Button/Button'
import { Icon } from '@/ui/Icon/Icon'
import { ArtifactLink, InstallationNote } from './ArtifactLink'
import { arches, catalogKey, choicesKey, inventoryKey, errorText, githubAssetName, useText, type Release } from './api'
import { Box, LoadState, TextField } from './Primitives'
import { saveCustom, useCatalog } from './hooks/useCatalog'
import s from './releases.module.css'

type Arch = (typeof arches)[number]
interface FileRow { arch: Arch; file: string; sha256: string; url: string }
const empty = (arch: Arch): FileRow => ({ arch, file: '', sha256: '', url: '' })
const complete = (row: FileRow) => Boolean(row.file && githubAssetName(row.url) === row.file && /^[0-9a-f]{64}$/.test(row.sha256))

function Editor({ release, recommended }: { release?: Release; recommended: string | null }) {
  const t = useText()
  const navigate = useNavigate()
  const client = useQueryClient()
  const [label, setLabel] = useState(release?.label ?? '')
  const [version, setVersion] = useState(release?.version ?? '')
  const repairing = release?.requiresRelink === true
  const [rows, setRows] = useState<FileRow[]>(() => release?.assets.length
    ? release.assets.map(a => ({ arch: a.arch, file: a.file, sha256: a.sha256 ?? '', url: a.url ?? '' })) : [empty('amd64')])
  const [localError, setError] = useState('')
  const update = (arch: Arch, changes: Partial<FileRow>) => setRows(old => old.map(r => r.arch === arch ? { ...r, ...changes } : r))
  const submit = useMutation({
    mutationFn: saveCustom,
    onSuccess: async () => {
      await Promise.all([client.invalidateQueries({ queryKey: catalogKey }), client.invalidateQueries({ queryKey: choicesKey }), client.invalidateQueries({ queryKey: inventoryKey })])
      navigate('/core-releases/hysteria')
    },
  })
  const used = rows.filter(r => r.file || r.sha256 || r.url)
  const send = (publish: boolean) => {
    setError('')
    if (!/^[0-9A-Za-z][0-9A-Za-z_.+-]{0,63}$/.test(label) || !/^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/.test(version)) {
      setError(t('Укажите метку сборки и версию ядра, например 2.12.4.', 'Enter a build label and binary version, for example 2.12.4.')); return
    }
    if (publish && !used.length) { setError(t('Добавьте ссылку хотя бы для одной архитектуры.', 'Add an asset URL for at least one architecture.')); return }
    for (const r of used) {
      if (!complete(r)) {
        setError(r.arch + ' · ' + t('Укажите ссылку на этот файл GitHub Release и SHA-256 из 64 символов.',
          'Enter the GitHub release URL for this file and its 64-character SHA-256.')); return
      }
    }
    submit.mutate({ id: release?.id, revision: release?.revision, label, version, publish,
      files: used.map(row => ({ ...row, url: row.url.trim() })) })
  }
  const next = arches.find(a => !rows.some(r => r.arch === a))
  return <div className={s.page} onChangeCapture={() => { if (localError) setError(''); if (submit.isError) submit.reset() }}>
    <header className={s.header}><div className={s.actions}><Button aria-label={t('К релизам', 'Back to releases')} onClick={() => navigate('/core-releases/hysteria')}><Icon name="chevronLeft" /></Button><h1>{t('Своя сборка Hysteria 2', 'Custom Hysteria 2 build')}</h1></div>
      <div className={s.actions}><Button size="md" disabled={submit.isPending || repairing} onClick={() => send(false)}>{t('Сохранить черновик', 'Save draft')}</Button>
        <Button size="md" variant="primary" loading={submit.isPending} onClick={() => send(true)}>{t('Опубликовать сборку', 'Publish build')}</Button></div></header>
    {(localError || submit.error) && <p role="alert" className={s.error}>{localError || errorText(submit.error, t)}</p>}
    <div className={s.grid}><div className={s.stack}>
      <Box title={t('Сборка', 'Build')}><div className={s.split}>
        <TextField label={t('Метка сборки', 'Build label')} value={label} mono disabled={repairing || submit.isPending} change={setLabel} />
        <TextField label={t('Версия самого ядра', 'Binary version')} value={version} mono disabled={repairing || submit.isPending} change={setVersion} />
      </div><p>{t('Метка видна в мастере ноды. Версия должна совпасть с ответом бинарника при установке.', 'The label appears in the node wizard. The binary must report the specified version during installation.')}</p></Box>
      <Box title={t('Файлы для Linux', 'Linux files')}>
        {rows.map(r => <div key={r.arch} className={s.file}>
          <div className={s.fileHead}><strong>{r.arch}</strong>{!repairing && <Button disabled={submit.isPending} onClick={() => setRows(old => old.filter(a => a.arch !== r.arch))}>{t('Убрать', 'Remove')}</Button>}</div>
          <ArtifactLink value={r.url} disabled={submit.isPending} onChange={url => update(r.arch, {
            url, file: githubAssetName(url),
          })} />
          {r.file && <small>{t('Имя файла', 'Filename')} · <code>{r.file}</code></small>}
          <TextField label={t('Ожидаемая SHA-256', 'Expected SHA-256')} mono value={r.sha256} disabled={repairing || submit.isPending} change={v => update(r.arch, { sha256: v.toLowerCase().trim() })} />
        </div>)}
        {!repairing && <div className={s.actions}>{arches.filter(a => !rows.some(r => r.arch === a)).map(a => <Button key={a} disabled={submit.isPending} onClick={() => setRows(old => [...old, empty(a)])}>+ {a}</Button>)}</div>}
        {next && !repairing && <small>{t('Добавляйте только архитектуры, для которых есть файл.', 'Add architectures that have an available file.')}</small>}
      </Box>
    </div><div className={s.stack}><Box title={t('Публикация', 'Publication')} extra={<small>{repairing ? t('Нужны ссылки', 'URLs required') : t('Черновик', 'Draft')}</small>}>
      <dl className={s.facts}>
        <div><dt>{t('Движок', 'Engine')}</dt><dd>Hysteria 2</dd></div>
        <div><dt>{t('Способ установки', 'Installation method')}</dt><dd>{t('Бинарный файл', 'Binary file')}</dd></div>
        <div><dt>{t('Ссылки с SHA-256', 'URLs with SHA-256')}</dt><dd>{used.filter(complete).length} / {used.length}</dd></div>
      </dl><InstallationNote />
      <small>{t('Версия по умолчанию: ', 'Default version: ') + (recommended ?? '—')}</small>
    </Box><Box title={t('Как увидит оператор', 'Node wizard preview')}><code>{label || '—'}</code>
      <p>{used.length ? 'Linux · ' + used.map(r => r.arch).join(', ') : t('Добавьте ссылку для архитектуры ноды.', 'Add an asset URL for the node architecture.')}</p></Box></div></div>
  </div>
}
export default function CustomPage() {
  const query = useCatalog()
  const { id } = useParams()
  const t = useText()
  if (!query.data) return <LoadState error={query.error} retry={() => void query.refetch()} />
  const release = query.data.releases.find(r => r.id === id)
  if (id && (!release || release.origin !== 'custom' || release.published)) return <div>
    <p>{t('Этот черновик недоступен.', 'This draft is unavailable.')}</p><Link to="/core-releases/hysteria">{t('К релизам', 'Back to releases')}</Link></div>
  return <Editor key={id ?? 'new'} release={release} recommended={query.data.recommended} />
}
