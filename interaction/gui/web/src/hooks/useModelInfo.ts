import { useEffect, useState } from 'react'
import { safeCurrentModel } from '../lib/wails'

export function useModelInfo(refreshKey = 0): string {
  const [model, setModel] = useState('')

  useEffect(() => {
    let cancelled = false
    safeCurrentModel()
      .then((v: string) => {
        if (cancelled) return
        const separator = v.indexOf('|')
        setModel(separator > 0 && separator < v.length - 1
          ? `${v.slice(0, separator)} / ${v.slice(separator + 1)}`
          : '')
      })
      .catch(() => {
        /* ignore */
      })
    return () => {
      cancelled = true
    }
  }, [refreshKey])

  return model
}
