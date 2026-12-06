import { act, cleanup, renderHook } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'
import { useTheme } from '../useTheme'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  localStorage.clear()
  document.documentElement.removeAttribute('data-theme')
})

it('follows the system until the user selects a theme', () => {
  let light = true
  const media = Object.defineProperty(new EventTarget(), 'matches', { get: () => light })
  vi.stubGlobal('matchMedia', () => media)
  function setSystemLight(matches: boolean) {
    light = matches
    act(() => media.dispatchEvent(Object.assign(new Event('change'), { matches })))
  }
  const { result, unmount } = renderHook(useTheme)
  expect(result.current.theme).toBe('light')
  expect(localStorage.getItem('nekocode-theme-preference')).toBeNull()
  setSystemLight(false)
  expect(result.current.theme).toBe('dark')
  act(() => result.current.toggle())
  expect(localStorage.getItem('nekocode-theme-preference')).toBe('light')
  unmount()
  const restored = renderHook(useTheme)
  setSystemLight(true)
  setSystemLight(false)
  expect(restored.result.current.theme).toBe('light')
  expect(document.documentElement.dataset.theme).toBe('light')
})

it('can start and toggle with storage and media queries unavailable', () => {
  vi.stubGlobal('matchMedia', undefined)
  for (const method of ['getItem', 'setItem'] as const) {
    vi.spyOn(Storage.prototype, method).mockImplementation(() => { throw new Error('Storage unavailable') })
  }
  const { result } = renderHook(useTheme)
  expect(result.current.theme).toBe('dark')
  act(() => result.current.toggle())
  expect(document.documentElement.dataset.theme).toBe('light')
})

it('follows the system after upgrading from the old automatic theme cache', () => {
  localStorage.setItem('nekocode-theme', 'dark')
  let light = true
  const media = Object.defineProperty(new EventTarget(), 'matches', { get: () => light })
  vi.stubGlobal('matchMedia', () => media)
  const { result } = renderHook(useTheme)
  expect(result.current.theme).toBe('light')
  light = false
  act(() => media.dispatchEvent(new Event('change')))
  expect(result.current.theme).toBe('dark')
})
