import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router-dom'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Button } from '@/ui/Button/Button'
import { Icon } from '@/ui/Icon/Icon'
import { Segmented } from '@/ui/Segmented/Segmented'
import { Field } from '@/ui/Field/Field'
import { arches, catalogKey, choicesKey, errorText, useText, type Release } from './api'
import { Box, LoadState, TextField } from './Primitives'
import { saveCustom, useCatalog } from './hooks/useCatalog'
import s from './releases.module.css'

type Arch = (typeof arches)[number]
interface FileRow { arch: Arch; file: string; sha256: string; url: string; upload?: File; saved?: boolean }
const empty = (arch: Arch): FileRow => ({ arch, file: '', sha256: '', url: '' })

function Editor({ release, recommended }: { release?: Release; recommended: string | null }) {
  const t = useText()
  const navigate = useNavigate()
  const client = useQueryClient()
  const [label, setLabel] = useState(release?.label ?? '')
  const [version, setVersion] = useState(release?.version ?? '')
  const [mode, setMode] = useState<'file' | 'url'>('file')
  const [rows, setRows] = useState<FileRow[]>(() => release?.assets.length
    ? release.assets.map(a => ({ arch: a.arch, file: a.file, sha256: a.sha256 ?? '', url: '', saved: true })) : [empty('amd64')])
  const [localError, setError] = useState('')
  const update = (arch: Arch, changes: Partial<FileRow>) => setRows(old => old.map(r => r.arch === arch ? { ...r, ...changes } : r))
  const submit = useMutation({
    mutationFn: saveCustom,
    onSuccess: async () => {
      await Promise.all([client.invalidateQueries({ queryKey: catalogKey }), client.invalidateQueries({ queryKey: choicesKey })])
      navigate('/core-releases/hysteria')
    },
  })
  const used = rows.filter(r => r.file || r.sha256 || r.url || r.upload)
  const send = (publish: boolean) => {
    setError('')
    if (!/^[0-9A-Za-z][0-9A-Za-z_.+-]{0,63}$/.test(label) || !/^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/.test(version)) {
      setError(t('Укажите метку сборки и версию ядра, например 2.12.4.', 'Enter a build label and binary version, for example 2.12.4.')); return
    }
    if (publish && !used.length) { setError(t('Добавьте файл хотя бы для одной архитектуры.', 'Add at least one architecture file.')); return }
    const body = new FormData()
    for (const r of used) {
      if (!r.file || !/^[0-9a-f]{64}$/.test(r.sha256) || (!r.saved && !(mode === 'file' ? r.upload : r.url))) {
        setError(r.arch + ' · ' + t('Укажите файл и ожидаемую SHA-256 из 64 символов.', 'Provide a file and its expected 64-character SHA-256.')); return
      }
      if (mode === 'file' && r.upload) body.append(r.arch, r.upload)
    }
    body.append('metadata', JSON.stringify({ id: release?.id, revision: release?.revision, label, version, publish,
      files: used.map(r => ({ arch: r.arch, file: r.file, sha256: r.sha256, ...(mode === 'url' && r.url ? { url: r.url } : {}) })) }))
    submit.mutate(body)
  }
  const next = arches.find(a => !rows.some(r => r.arch === a))
  return <div className={s.page} onChangeCapture={() => { if (localError) setError(''); if (submit.isError) submit.reset() }}>
    <header className={s.header}><div className={s.actions}><Button aria-label={t('К релизам', 'Back to releases')} onClick={() => navigate('/core-releases/hysteria')}><Icon name="chevronLeft" /></Button><h1>{t('Своя сборка Hysteria 2', 'Custom Hysteria 2 build')}</h1></div>
      <div className={s.actions}><Button size="md" disabled={submit.isPending} onClick={() => send(false)}>{t('Сохранить черновик', 'Save draft')}</Button>
        <Button size="md" variant="primary" loading={submit.isPending} onClick={() => send(true)}>{t('Опубликовать сборку', 'Publish build')}</Button></div></header>
    {(localError || submit.error) && <p role="alert" className={s.error}>{localError || errorText(submit.error, t)}</p>}
    <div className={s.grid}><div className={s.stack}>
      <Box title={t('Сборка', 'Build')}><div className={s.split}>
        <TextField label={t('Метка сборки', 'Build label')} value={label} mono change={setLabel} />
        <TextField label={t('Версия самого ядра', 'Binary version')} value={version} mono change={setVersion} />
      </div><p>{t('Метка видна в мастере ноды. Версия должна совпасть с ответом бинарника при установке.', 'The label appears in the node wizard. The binary must report the specified version during installation.')}</p></Box>
      <Box title={t('Файлы для Linux', 'Linux files')}>
        <Segmented label={t('Источник файлов', 'File source')} options={[{ value: 'file', label: t('Загрузить файлы', 'Upload files') }, { value: 'url', label: t('По ссылке', 'From URL') }]} value={mode} onChange={setMode} />
        {rows.map(r => <div key={r.arch} className={s.file}>
          <div className={s.fileHead}><strong>{r.arch}</strong><Button disabled={submit.isPending} onClick={() => setRows(old => old.filter(a => a.arch !== r.arch))}>{t('Убрать', 'Remove')}</Button></div>
          {r.saved && <small>{t('Сохранённый файл: ', 'Saved file: ') + r.file}</small>}
          {mode === 'file' ? <Field label={t('Файл для ', 'File for ') + r.arch}>{a => <input {...a} type="file" onChange={e => {
            const upload = e.target.files?.[0]
            if (upload) update(r.arch, { upload, file: upload.name, saved: false })
          }} />}</Field> : <><TextField label="HTTPS URL" value={r.url} change={url => update(r.arch, { url })} />
            <TextField label={t('Имя файла', 'Filename')} value={r.file} change={file => update(r.arch, { file })} /></>}
          <TextField label={t('Ожидаемая SHA-256', 'Expected SHA-256')} mono value={r.sha256} change={v => update(r.arch, { sha256: v.toLowerCase().trim() })} />
        </div>)}
        <div className={s.actions}>{arches.filter(a => !rows.some(r => r.arch === a)).map(a => <Button key={a} onClick={() => setRows(old => [...old, empty(a)])}>+ {a}</Button>)}</div>
        {next && <small>{t('Добавляйте только архитектуры, для которых есть файл.', 'Add architectures that have an available file.')}</small>}
      </Box>
    </div><div className={s.stack}><Box title={t('Публикация', 'Publication')} extra={<small>{t('Черновик', 'Draft')}</small>}>
      <dl className={s.facts}>
        <div><dt>{t('Движок', 'Engine')}</dt><dd>Hysteria 2</dd></div>
        <div><dt>{t('Способ установки', 'Installation method')}</dt><dd>{t('Бинарный файл', 'Binary file')}</dd></div>
        <div><dt>{t('Проверено файлов', 'Verified files')}</dt><dd>{used.filter(r => r.saved && release?.assets.some(a => a.arch === r.arch && a.file === r.file && a.sha256 === r.sha256) && !r.url).length} / {used.length}</dd></div>
      </dl><p>{t('При сохранении панель сверит SHA-256 с полученными байтами каждого файла.', 'On save the panel verifies each file against the supplied SHA-256.')}</p>
      <small>{t('Версия по умолчанию: ', 'Default version: ') + (recommended ?? '—')}</small>
    </Box><Box title={t('Как увидит оператор', 'Node wizard preview')}><code>{label || '—'}</code>
      <p>{used.length ? 'Linux · ' + used.map(r => r.arch).join(', ') : t('Добавьте файл для архитектуры ноды.', 'Add a file for the node architecture.')}</p></Box></div></div>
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
