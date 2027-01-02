import { useDict } from '@/lib/i18n'
import { Icon } from '@/ui/Icon/Icon'
import { changes, type ProfileError } from './text'
import { ColoredLine } from './ColoredLine'
import styles from './ProfileReview.module.css'

const labels = {
  ru: { port: 'задаётся в хосте', clients: 'задаёт панель', error: 'ошибка', comma: 'нужна запятая' },
  en: { port: 'Set in host settings', clients: 'Managed by the panel', error: 'Error', comma: 'Missing comma' },
}

export function Editor({ text, error, edit, saved, template = false, readOnly = false, fileName = 'config.json', clientsLabel }: { template?: boolean; readOnly?: boolean; fileName?: string; clientsLabel?: string; saved: string; text: string; error: ProfileError | null; edit: (next: string) => void }) {
  const words = useDict(labels)
  const changed = changes(saved, text)
  return <div className={styles.editor}>
    <div aria-hidden="true">{text.split('\n').map((line,i) => {
      const managed = !template && /^\s*"(tag|listen|port|clients)"\s*:/.test(line)
      return <div key={i} className={styles.line} data-changed={i >= changed.start && i < changed.start + changed.after.length || undefined} data-managed={managed || undefined} data-error={error?.line === i+1 || undefined}>
        <span className={styles.number}>{i+1}</span><code><ColoredLine line={line} /></code>
        {managed && <small>{line.includes('"port"') ? words.port : line.includes('"clients"') ? clientsLabel ?? words.clients : ''} <Icon name="lock" size="sm" /></small>}
        {!template && error?.line === i+1 && <small>{/запятая|comma/i.test(error.reason) ? words.comma : words.error}</small>}
      </div>
    })}</div>
    <textarea aria-label={fileName} readOnly={readOnly} spellCheck={false} wrap="off" value={text} onChange={event=>edit(event.target.value)} />
  </div>
}
