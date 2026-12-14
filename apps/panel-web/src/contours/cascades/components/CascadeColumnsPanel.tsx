import styles from '@/contours/cascades/components/cascades.module.css'
import { DICT } from '@/contours/cascades/dict'
import { CASCADE_COLUMNS, DEFAULT_CASCADE_COLUMN_VIEW, type CascadeColumnId, type CascadeColumnView } from '@/contours/cascades/lib/columns'
import { RegistryColumnsPanel } from '@/ui/RegistryColumnsPanel/RegistryColumnsPanel'
import { useDict } from '@/lib/i18n'

interface Props {
  view: CascadeColumnView
  labels: Record<CascadeColumnId, string>
  onChange: (next: CascadeColumnView) => void
}

export function CascadeColumnsPanel({ view, labels, onChange }: Props) {
  const words = useDict(DICT)
  return <RegistryColumnsPanel
    view={view}
    config={{ columns: CASCADE_COLUMNS, labels, defaultView: DEFAULT_CASCADE_COLUMN_VIEW, requiredColumn: 'cascade', swapOnKeyboard: true,
      texts: { title: words.columns, reset: words.columnsDefault, showAll: words.columnsShowAll, hideAll: words.columnsHideAll, move: words.moveColumn },
      classes: { panel: styles.columnPanel, head: styles.columnPanelHead, links: styles.columnPanelLinks, list: styles.columnPanelList, row: styles.columnPanelRow, grip: styles.columnGrip, field: styles.columnPanelCheck, action: styles.textButton } }}
    onChange={onChange}
  />
}
