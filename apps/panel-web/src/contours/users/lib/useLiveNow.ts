import { useEffect, useState } from 'react'
import { useNow } from '@/lib/clock'

/** A local clock for visible user surfaces; it never refetches React Query data. */
export function useLiveNow(): number {
  const now = useNow()
  const [at, setAt] = useState(() => now())

  useEffect(() => {
    let timer: number | undefined
    let visible = document.visibilityState !== 'hidden'
    const tick = () => {
      if (visible) setAt(now())
      timer = window.setTimeout(tick, 1000)
    }
    const onVisibility = () => {
      visible = document.visibilityState !== 'hidden'
      if (visible) setAt(now())
    }
    document.addEventListener('visibilitychange', onVisibility)
    timer = window.setTimeout(tick, 1000)
    return () => {
      document.removeEventListener('visibilitychange', onVisibility)
      if (timer !== undefined) window.clearTimeout(timer)
    }
  }, [now])

  return at
}
