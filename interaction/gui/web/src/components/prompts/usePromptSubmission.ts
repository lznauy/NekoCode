import { useCallback, useLayoutEffect, useRef, useState } from 'react'

export function usePromptSubmission(onDone: () => void, errorMessage: string) {
  const [submitting, setSubmitting] = useState(false)
  const [submitError, setSubmitError] = useState('')
  const inFlight = useRef(false)
  const active = useRef(true)
  const dialog = useRef<HTMLElement>(null)

  useLayoutEffect(() => {
    active.current = true
    const previous = document.activeElement
    const element = dialog.current
    element?.focus()
    const keepTabInDialog = (event: KeyboardEvent) => {
      if (event.key !== 'Tab' || event.defaultPrevented || !element) return
      const controls = element.querySelectorAll<HTMLElement>('button:enabled, input:enabled, summary, a[href]')
      const first = controls[0]
      const last = controls[controls.length - 1]
      const focused = document.activeElement
      const atBoundary = event.shiftKey ? focused === first : focused === last
      if (!first || focused === element || !element.contains(focused) || atBoundary) {
        event.preventDefault()
        const next = (event.shiftKey ? last : first) ?? element
        next.focus()
      }
    }
    document.addEventListener('keydown', keepTabInDialog)
    return () => {
      document.removeEventListener('keydown', keepTabInDialog)
      active.current = false
      if (element?.contains(document.activeElement) && previous instanceof HTMLElement) previous.focus()
    }
  }, [])

  const submit = useCallback(async (send: () => Promise<unknown>) => {
    if (inFlight.current) return
    inFlight.current = true
    setSubmitting(true)
    setSubmitError('')
    try {
      await send()
      if (active.current) onDone()
    } catch {
      if (active.current) setSubmitError(errorMessage)
    } finally {
      if (active.current) {
        inFlight.current = false
        setSubmitting(false)
      }
    }
  }, [onDone, errorMessage])

  return { dialog, submitting, submitError, inFlight, submit }
}
