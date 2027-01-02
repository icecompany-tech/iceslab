import type { Dispatch, DragEvent, SetStateAction } from 'react'

export interface RegistryColumnView<Id extends string> { order: Id[]; hidden: Id[] }

export function normalizeRegistryColumns<Id extends string>(columns: readonly Id[], order: readonly string[] | undefined, hidden: readonly string[] | undefined, required: Id): { order: Id[]; hidden: Id[] } {
  const valid = new Set(columns)
  const seen = new Set<Id>()
  const nextOrder: Id[] = []
  for (const id of order ?? []) {
    if (valid.has(id as Id) && !seen.has(id as Id)) {
      seen.add(id as Id)
      nextOrder.push(id as Id)
    }
  }
  for (const id of columns) if (!seen.has(id)) nextOrder.push(id)
  const nextHidden: Id[] = []
  for (const id of hidden ?? []) if (id !== required && valid.has(id as Id) && !nextHidden.includes(id as Id)) nextHidden.push(id as Id)
  return { order: nextOrder, hidden: nextHidden }
}

export function moveRegistryColumn<Id extends string>(view: RegistryColumnView<Id>, source: Id, target: Id): RegistryColumnView<Id> {
  if (source === target) return view
  const order = view.order.filter((id) => id !== source)
  order.splice(Math.max(0, order.indexOf(target)), 0, source)
  return { ...view, order }
}

export function registryColumnDrag<Id extends string>(id: Id, dragged: Id | null, setDragged: Dispatch<SetStateAction<Id | null>>, move: (source: Id, target: Id) => void) {
  return {
    draggable: true,
    onDragStart: (event: DragEvent<HTMLElement>) => { event.dataTransfer.effectAllowed = 'move'; event.dataTransfer.setData('text/plain', id); setDragged(id) },
    onDragEnd: () => setDragged(null),
    onDragOver: (event: DragEvent<HTMLElement>) => { if (dragged) event.preventDefault() },
    onDrop: (event: DragEvent<HTMLElement>) => { event.preventDefault(); if (dragged) move(dragged, id); setDragged(null) },
  }
}
