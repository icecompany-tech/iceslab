import { useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Segmented } from '@/ui/Segmented/Segmented'
import { Choice, TextField } from './Primitives'
import { errorText, inventoryKey, useText } from './api'
import { createCore } from './hooks/catalogApi'
import s from './releases.module.css'

export default function AddCoreDialog({ initialSource = 'github', close, created }: {
  initialSource?: 'github' | 'custom'
  close: () => void
  created: (id: string) => void
}) {
  const t = useText()
  const client = useQueryClient()
  const form = useRef<HTMLFormElement>(null)
  const [name, setName] = useState('')
  const [source, setSource] = useState(initialSource)
  const [repository, setRepository] = useState('')
  const save = useMutation({
    mutationFn: () => createCore({ name: name.trim(), adapter: 'xray', source,
      ...(source === 'github' ? { repository: repository.trim() } : {}) }),
    onSuccess: core => {
      void client.invalidateQueries({ queryKey: inventoryKey })
      created(core.id)
    },
  })
  const title = t('Добавить ядро', 'Add core')
  const dismiss = () => { if (!save.isPending) close() }
  return <Dialog size="window" title={title} closeLabel={t('Закрыть', 'Close')} onClose={dismiss}
    footer={<><Button disabled={save.isPending} onClick={dismiss}>{t('Отмена', 'Cancel')}</Button>
      <Button variant="primary" loading={save.isPending} onClick={() => form.current?.requestSubmit()}>{title}</Button></>}>
    <form className={s.catalogDialog + ' ' + s.addCoreForm} ref={form} inert={save.isPending} onSubmit={e => { e.preventDefault(); if (!save.isPending && name.trim() && (source === 'custom' || repository.trim())) save.mutate() }}>
      <TextField label={t('Название в каталоге', 'Catalogue name')} value={name} change={setName} required />
      <Segmented label={t('Источник релизов', 'Release source')} value={source} onChange={setSource}
        options={[{ value: 'github', label: 'GitHub' }, { value: 'custom', label: t('Свой файл', 'Custom file') }]} />
      {source === 'github' && <TextField label={t('Репозиторий GitHub', 'GitHub repository')} value={repository} change={setRepository} mono required />}
      <Choice label={t('Способ установки', 'Installation method')} value="xray" change={() => {}} values={[[ 'xray', t('Как Xray', 'As Xray') ]]} />
      <p className={s.muted}>{t('Подходит для совместимой сборки Xray. Релиз и архитектуру выбирают отдельно.', 'For compatible Xray builds. Choose the release and architecture separately.')}</p>
      <section className={s.dialogNote}><strong>{t('Назначение на ноды', 'Node assignment')}</strong>
        <p>{t('Ноды можно выбрать после добавления первого релиза.', 'Choose nodes after adding the first release.')}</p>
      </section>
      {save.isError && <div role="alert" className={s.error}>{errorText(save.error, t)}</div>}
    </form>
  </Dialog>
}
