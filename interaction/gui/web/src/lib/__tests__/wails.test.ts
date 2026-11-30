import { describe, expect, it, vi } from 'vitest'
import {
  isWailsEnvironment,
  safeAbort,
  safeEventsOn,
  safeCurrentModel,
  safeSelectSkill,
  safeClearSelectedSkill,
  safeSetInteractionMode,
	safeCommandMenu,
  safeSendMessage,
  safeReplyConfirm,
} from '../wails'

describe('isWailsEnvironment', () => {
  it('returns false when window.go is undefined', () => {
    expect(isWailsEnvironment()).toBe(false)
  })
})

describe('safe wrappers', () => {
  it('preserves the empty A2A menu when Go serializes a nil item slice', async () => {
    vi.stubGlobal('go', { main: { App: { CommandMenu: async () => ({ title: '检查 A2A Agent', empty: '没有已启用的 Agent', items: null }) } } })
    try {
      await expect(safeCommandMenu('/a2a check')).resolves.toEqual({ title: '检查 A2A Agent', empty: '没有已启用的 Agent', items: [] })
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('addresses mode and skill changes to the displayed session', async () => {
    const mode = vi.fn().mockResolvedValue({ selected: 'plan' })
    const skill = vi.fn().mockResolvedValue(undefined)
    vi.stubGlobal('go', { main: { App: { SetInteractionModeIfCurrent: mode, SetSelectedSkillIfCurrent: skill } } })
    try {
      await safeSetInteractionMode('plan', 'session')
      await safeSelectSkill('reader', 'session')
      await safeClearSelectedSkill('session')
      expect(mode).toHaveBeenCalledWith('session', 'plan')
      expect(skill.mock.calls).toEqual([['session', 'reader'], ['session', '']])
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('return no-ops when Wails is unavailable', async () => {
    expect(safeEventsOn('test', () => {})).toBeInstanceOf(Function)
    await expect(safeAbort()).resolves.toBeUndefined()
    await expect(safeCurrentModel()).resolves.toBe('')
    await expect(safeSendMessage('hello', [], 'session', 'draft')).resolves.toBeUndefined()
    await expect(safeReplyConfirm('unavailable', true)).rejects.toBeDefined()
	await expect(safeCommandMenu('/')).resolves.toBeNull()
  })
})

it('provides the full generated usage shape outside Wails', async () => {
 const { safeBackgroundUsage } = await import('../wails')
 const usage = await safeBackgroundUsage('session')
 expect(usage).toEqual({total_tokens: 0, cache_hit_tokens: 0, cache_miss_tokens: 0, tool_use_count: 0, duration_ms: 0})
})
