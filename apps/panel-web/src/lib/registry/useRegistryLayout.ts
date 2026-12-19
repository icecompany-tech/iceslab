import { useLayoutEffect, useRef, useState, type RefObject } from 'react'

type Measure = () => number | null

/** Shares the resize/anchor bookkeeping used by registry list views. */
export function useRegistryAutoRows(
  enabled: boolean,
  override: number | null,
  setPage: (update: (current: number) => number) => void,
  measure: Measure,
  observe: RefObject<Element | null> | null,
  ...dependencies: readonly unknown[]
): number {
  const [rows, setRows] = useState(10)
  const previous = useRef(10)
  const measureRef = useRef(measure)
  useLayoutEffect(() => {
    measureRef.current = measure
  }, [measure])

  useLayoutEffect(() => {
    if (!enabled || override !== null) return
    const update = () => {
      const next = measureRef.current()
      if (next === null || next <= 0) return
      if (previous.current !== next) {
        const before = previous.current
        setPage((current) => Math.floor((current * before) / next))
        previous.current = next
      }
      setRows((current) => current === next ? current : next)
    }
    update()
    window.addEventListener('resize', update)
    const target = observe?.current
    if (typeof ResizeObserver === 'undefined' || !target) {
      return () => window.removeEventListener('resize', update)
    }
    const observer = new ResizeObserver(update)
    observer.observe(target)
    return () => {
      observer.disconnect()
      window.removeEventListener('resize', update)
    }
  // The caller supplies the measurements and explicit layout dependencies.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, override, observe, ...dependencies])

  return rows
}

export function useRegistryGridTracks(ref: RefObject<HTMLElement | null>, enabled: boolean): number {
  const [tracks, setTracks] = useState(3)
  useLayoutEffect(() => {
    const element = ref.current
    if (!enabled || !element) return
    const update = () => setTracks(getComputedStyle(element).gridTemplateColumns.split(' ').filter(Boolean).length || 1)
    update()
    if (typeof ResizeObserver === 'undefined') {
      window.addEventListener('resize', update)
      return () => window.removeEventListener('resize', update)
    }
    const observer = new ResizeObserver(update)
    observer.observe(element)
    return () => observer.disconnect()
  }, [enabled, ref])
  return tracks
}
