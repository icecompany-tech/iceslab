import { useState } from 'react'

export function useOpenSteps<Id extends string>(initial: readonly Id[] = []) {
  const [open, setOpen] = useState(initial)
  return {
    isOpen: (id: Id) => open.includes(id),
    toggle: (id: Id) => setOpen(previous => previous.includes(id)
      ? previous.filter(step => step !== id)
      : [...previous, id]),
    reveal: (id: Id) => setOpen(previous => previous.includes(id) ? previous : [...previous, id]),
  }
}
