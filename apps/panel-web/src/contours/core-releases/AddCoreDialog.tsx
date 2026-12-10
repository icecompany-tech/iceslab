import { useRef, useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { adapterName, catalogAdapters, type ManagedAdapter } from '@/lib/domain/coreCatalog'
import { Segmented } from '@/ui/Segmented/Segmented'
import { Choice, TextField } from './Primitives'
import { errorText, inventoryKey, useText } from './api'
import { createCore } from './hooks/catalogApi'
import s from './releases.module.css'

export default function AddCoreDialog({ adapters, initialSource = 'github', close, created }: {
  adapters: readonly ManagedAdapter[]
  initialSource?: 'github' | 'custom'
  close: () => void
  created: (id: string) => void
}) {
  const t = useText()
  const client = useQueryClient()
  const form = useRef<HTMLFormElement>(null)
  const [name, setName] = useState('')
  const [source, setSource] = useState(initialSource)
  const [adapter, setAdapter] = useState(adapters[0]!)
  const [repository, setRepository] = useState('')
  const save = useMutation({
    mutationFn: () => createCore({ name: name.trim(), adapter, source,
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
        options={[{ value: 'github', label: 'GitHub' }, { value: 'custom', label: t('Своя сборка', 'Custom build') }]} />
      {source === 'github' && <TextField label={t('Репозиторий GitHub', 'GitHub repository')} value={repository} change={setRepository}
        placeholder={'https://github.com/' + catalogAdapters[adapter].repository} mono required />}
      <Choice label={t('Ядро', 'Core')} value={adapter} change={value => setAdapter(value as ManagedAdapter)}
        disabled={adapters.length === 1} values={adapters.map(id => [id, adapterName(id)])} />
      {adapter === 'singbox' && <p className={s.muted}>{t('Для учёта трафика нужна сборка sing-box с тегом with_v2ray_api.', 'The sing-box build needs the with_v2ray_api tag for traffic accounting.')}</p>}
      <section className={s.dialogNote}><strong>{t('Назначение на ноды', 'Node assignment')}</strong>
        <p>{t('Ноды можно выбрать после добавления первого релиза.', 'Choose nodes after adding the first release.')}</p>
      </section>
      {save.isError && <div role="alert" className={s.error}>{errorText(save.error, t)}</div>}
    </form>
  </Dialog>
}
