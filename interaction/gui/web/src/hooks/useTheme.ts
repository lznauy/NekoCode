import { useCallback, useEffect, useState, useSyncExternalStore } from 'react'

export type Theme = 'dark' | 'light'

// Older releases wrote the detected system theme to nekocode-theme on every launch.
// Only the new key records an explicit user choice.
const STORAGE_KEY = 'nekocode-theme-preference'
const LIGHT_QUERY = '(prefers-color-scheme: light)'

function readPreference(): Theme | null {
  try {
    const saved = window.localStorage.getItem(STORAGE_KEY)
    return saved === 'dark' || saved === 'light' ? saved : null
  } catch {
    return null
  }
}

function systemTheme(): Theme {
  return window.matchMedia?.(LIGHT_QUERY).matches ? 'light' : 'dark'
}

function subscribeSystemTheme(notify: () => void) {
  const query = window.matchMedia?.(LIGHT_QUERY)
  query?.addEventListener('change', notify)
  return () => query?.removeEventListener('change', notify)
}

export function useTheme() {
  const [preference, setPreference] = useState(readPreference)
  const system = useSyncExternalStore(subscribeSystemTheme, systemTheme, () => 'dark' as const)
  const theme = preference ?? system

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme)
  }, [theme])

  useEffect(() => {
    if (preference === null) return
    try {
      window.localStorage.setItem(STORAGE_KEY, preference)
    } catch {
      // Keep the selection in memory when storage is unavailable.
    }
  }, [preference])

  const toggle = useCallback(() => {
    setPreference(current => (current ?? system) === 'dark' ? 'light' : 'dark')
  }, [system])

  return { theme, toggle }
}
