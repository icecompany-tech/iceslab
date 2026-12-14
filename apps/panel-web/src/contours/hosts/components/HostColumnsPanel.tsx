import styles from '@/contours/hosts/components/hosts.module.css'
import { DICT } from '@/contours/hosts/dict'
import { HOST_COLUMNS, type HostColumnId, type HostColumnView } from '@/contours/hosts/lib/columns'
import { RegistryColumnsPanel } from '@/ui/RegistryColumnsPanel/RegistryColumnsPanel'
import { useDict } from '@/lib/i18n'

export function HostColumnsPanel({ view, onChange }: { view: HostColumnView; onChange: (next: HostColumnView) => void }) {
  const words = useDict(DICT)
  const labels = Object.fromEntries(HOST_COLUMNS.map((id) => [id, words.col[id]])) as Record<HostColumnId, string>
  return <RegistryColumnsPanel
    view={view}
    config={{ columns: HOST_COLUMNS, labels, defaultView: { ...view, order: [...HOST_COLUMNS], hidden: [] }, requiredColumn: 'host', control: 'switch',
      texts: { title: words.columns, count: words.columnsCount, reset: words.resetColumns, showAll: words.showAll, hideAll: words.hideAll, move: words.moveColumn, required: words.hostColumnLocked },
      classes: { panel: styles.columnsPanel, head: styles.columnsHead, links: styles.columnsLinks, list: styles.columnsList, row: styles.columnsRow, grip: styles.grip, field: styles.columnsSwitch, count: styles.columnsCount, action: styles.textButton } }}
    onChange={onChange}
  />
}
