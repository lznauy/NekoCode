import { expect, it } from 'vitest'
import { isHooksBrowserInput, isSlashCommandInput, trimUserInput } from '../commandInput'

it('uses the backend whitespace rules for typed and pasted commands', () => {
  const input = '\u0085/HOOKS\u0085RunEnd\u3000'
  expect(trimUserInput(input)).toBe('/HOOKS\u0085RunEnd')
  expect(isSlashCommandInput(input)).toBe(true)
  expect(isHooksBrowserInput(input)).toBe(true)
  expect(isSlashCommandInput('\u0085/usr/bin')).toBe(false)
  expect(isSlashCommandInput('\ufeff/hooks')).toBe(false)
  expect(trimUserInput('\ufeff/hooks')).toBe('\ufeff/hooks')
  expect(isSlashCommandInput('\u0085\u3000')).toBe(false)
})
