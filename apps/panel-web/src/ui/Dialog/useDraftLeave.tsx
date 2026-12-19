import { useState } from 'react'
import { useDict } from '@/lib/i18n'
import { useLeaveGuard } from '@/lib/leaveGuard'
import { Confirm } from '@/ui/Dialog/Confirm'

const DICT = {
  ru: { title: 'Уйти со страницы?', draft: 'Несохранённые изменения будут потеряны.', discard: 'Уйти без сохранения', stay: 'Остаться' },
  en: { title: 'Leave this page?', draft: 'Unsaved changes will be lost.', discard: 'Leave without saving', stay: 'Stay' },
}

export function useDraftLeave(dirty: boolean, busy: boolean) {
  const words = useDict(DICT)
  const [pending, setPending] = useState<{ go: () => void } | null>(null)
  useLeaveGuard(dirty, go => setPending({ go }))
  return pending && <Confirm title={words.title} tone="warn" state={{ busy }}
    labels={{ confirm: words.discard, cancel: words.stay }}
    onClose={() => setPending(null)} onConfirm={() => { setPending(null); pending.go() }}>{words.draft}</Confirm>
}
