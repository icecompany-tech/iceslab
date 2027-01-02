import { useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { DICT } from '@/contours/subscription/dict'
import { TEMPLATE_WORDS, templateOrder } from '@/contours/subscription/templateWords'
import { importFacts, type ImportFacts } from '@/contours/subscription/lib/templateFacts'
import { runDryRun, useImportTemplate } from '@/contours/subscription/hooks/useSubscription'
import { useDict, useLocale } from '@/lib/i18n'
import { failureText } from '@/lib/net/messages'
import type { TemplateType } from '@/lib/old/subscriptionTemplates'
import { Button } from '@/ui/Button/Button'
import { Dialog } from '@/ui/Dialog/Dialog'
import { Icon } from '@/ui/Icon/Icon'
import styles from './templates.module.css'

export function TemplateImportWindow({onClose}: {onClose:()=>void}) {
  const words = useDict(DICT), t = useDict(TEMPLATE_WORDS)
  const {locale} = useLocale()
  const navigate = useNavigate()
  const parse = useImportTemplate()
  const serial = useRef(0)
  const [file,setFile] = useState<File | null>(null)
  const [draft,setDraft] = useState<ImportFacts | null>(null)
  const [error,setError] = useState('')
  const [running,setRunning] = useState(false)
  async function read(next: File | null) {
    const ticket = ++serial.current
    setFile(next); setDraft(null); setError('')
    if (!next) return
    try {
      const result = importFacts(await parse.mutateAsync(await next.text()))
      if (ticket !== serial.current) return
      if (result) setDraft({...result,name:result.name || next.name.replace(/\.[^.]+$/,'')})
      else setError(words.importNoTemplate)
    } catch (err) { if (ticket === serial.current) setError(failureText(err,locale) || t.importFail) }
  }
  async function proceed() {
    if (!draft?.type || !draft.name.trim() || running) return
    const active = draft
    setRunning(true); setError('')
    try {
      const checked = await runDryRun({type:draft.type,body:draft.body})
      void navigate('/subscription/templates/new',{state:{imported:{...active,name:active.name.trim(),checked}}})
    } catch (err) { setError(failureText(err,locale)); setRunning(false) }
  }
  return <Dialog title={words.importTitle} closeLabel={words.close} onClose={() => { if (!running) onClose() }} footer={<>
    <Button size="md" disabled={running} onClick={onClose}>{words.cancel}</Button>
    <Button size="md" variant="primary" loading={running} disabled={!draft?.type || !draft.name.trim()} onClick={() => void proceed()}>{words.dryRun}</Button>
  </>}>
    <div className={styles.importBody}>
      <p className={styles.muted}>{words.migrateHint}</p>
      <label className={styles.fileRow}><Icon name="book" /><strong>{file?.name ?? t.file}</strong>{file && <small>{(file.size/1024).toLocaleString(locale,{maximumFractionDigits:1})} KB</small>}
        <input type="file" aria-label={words.importField} accept=".yaml,.yml,.json,.txt" disabled={running} onChange={e=>void read(e.target.files?.[0] ?? null)} />
      </label>
      {draft && <div className={styles.importFields}>
        <label>{words.name}<input type="text" maxLength={64} value={draft.name} disabled={running} onChange={e=>setDraft({...draft,name:e.target.value})} /></label>
        <label>{t.fileType}<select value={draft.type ?? ''} disabled={running} onChange={e=>setDraft({...draft,type:e.target.value as TemplateType,needsType:false})}>
          {!draft.type && <option value="">{words.pickTemplateType}</option>}
          {templateOrder.map(type=><option key={type}>{type}</option>)}
        </select></label>
      </div>}
      {file && <p>{t.checkImport}</p>}{error && <p role="alert" className={styles.error}>{error}</p>}
    </div>
  </Dialog>
}
