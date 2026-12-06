import { useCallback, useEffect, useRef } from 'react'
import type { DependencyList } from 'react'

export function useAutoScroll(deps: DependencyList) {
  const viewport = useRef<HTMLDivElement | null>(null)
  const following = useRef(true)
  const frame = useRef<number | null>(null)

  // Capture the reader's position when they scroll, before incoming content
  // changes the distance to the bottom.
  const onScroll = useCallback(() => {
    const el = viewport.current
    if (el) following.current = el.scrollHeight - el.scrollTop - el.clientHeight < 100
  }, [])

  const containerRef = useCallback((el: HTMLDivElement | null) => {
    viewport.current?.removeEventListener('scroll', onScroll)
    viewport.current = el
    if (el) {
      if (frame.current === null) onScroll()
      el.addEventListener('scroll', onScroll, { passive: true })
    }
  }, [onScroll])

  const scheduleScroll = useCallback(() => {
    if (frame.current !== null) return
    frame.current = requestAnimationFrame(() => {
      frame.current = requestAnimationFrame(() => {
        frame.current = null
        const el = viewport.current
        if (el && following.current) el.scrollTop = Math.max(0, el.scrollHeight - el.clientHeight)
      })
    })
  }, [])

  const follow = useCallback(() => {
    following.current = true
    scheduleScroll()
  }, [scheduleScroll])

  useEffect(() => {
    if (viewport.current && following.current) scheduleScroll()
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps)

  useEffect(() => () => {
    if (frame.current !== null) cancelAnimationFrame(frame.current)
    frame.current = null
  }, [])

  return { containerRef, follow }
}
