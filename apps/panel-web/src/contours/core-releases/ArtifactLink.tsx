import { Field, Input } from '@/ui/Field/Field'
import { githubAssetName, useText } from './api'

export function ArtifactLink({ value, onChange, disabled = false, format, error }: {
  value: string; onChange: (url: string) => void; disabled?: boolean; format?: string; error?: string
}) {
  const t = useText()
  return <Field label={t('Прямая ссылка на файл GitHub Release', 'GitHub release asset URL')}
    hint={format} error={error ?? (value.trim() && !githubAssetName(value)
      ? t('Скопируйте ссылку на файл из Assets в GitHub Release.', 'Copy the file link from Assets in the GitHub release.') : undefined)}>
    {props => <Input {...props} type="url" required mono disabled={disabled} value={value}
      placeholder="https://github.com/owner/repo/releases/download/tag/file" onChange={event => onChange(event.target.value)} />}
  </Field>
}

export function InstallationNote() {
  const t = useText()
  return <p>{t('При установке нода скачает файл из GitHub Release и сверит его SHA-256.',
    'During installation the node downloads the GitHub release asset and verifies its SHA-256.')}</p>
}
