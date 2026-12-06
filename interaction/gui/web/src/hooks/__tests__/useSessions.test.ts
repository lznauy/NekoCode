import { act, renderHook, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { shouldHydrateEmptySession, shouldReloadSessionMessages, useSessions } from '../useSessions'
import type { api } from '../../../wailsjs/go/models'
type SessionMeta = api.SessionMeta

const mockSafeListSessions = vi.fn<() => Promise<SessionMeta[] | null>>()
const mockSafeNewSession = vi.fn<() => Promise<SessionMeta | null>>()
const mockSafeLoadSession = vi.fn()
const mockCurrentSessionID = vi.fn()
const mockCurrentHistory = vi.fn()
const mockSafeDeleteSession = vi.fn<(_: string) => Promise<void>>()
let sessionChanged: ((event: unknown) => void) | undefined

vi.mock('../../lib/wails', () => ({
  safeEventsOn: (event: string, callback: (payload: unknown) => void) => {
    if (event === 'session:changed') sessionChanged = callback
    return () => {}
  },
  safeListSessions: () => mockSafeListSessions(),
  safeNewSession: () => mockSafeNewSession(),
  safeLoadSession: (id: string) => mockSafeLoadSession(id),
  safeCurrentSessionID: () => mockCurrentSessionID(),
  safeCurrentSessionHistory: () => mockCurrentHistory(),
  safeDeleteSession: (id: string) => mockSafeDeleteSession(id),
}))

const meta = (id: string): SessionMeta => ({
  id,
  cwd: '/repo',
  createdAt: 1,
  updatedAt: 1,
  msgCount: 1,
  convertValues: () => ({}),
} as SessionMeta)

describe('useSessions', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    sessionChanged = undefined
    mockSafeListSessions.mockResolvedValue([])
    mockCurrentHistory.mockResolvedValue({})
    mockSafeNewSession.mockResolvedValue(meta('draft'))
    mockSafeLoadSession.mockResolvedValue([])
    mockSafeDeleteSession.mockResolvedValue()
  })

  it('settles loading when a session event supersedes a refresh and its list request fails', async () => {
    let finishOld!: (value: SessionMeta[]) => void
    mockSafeListSessions.mockReturnValueOnce(new Promise(resolve => { finishOld = resolve }))
      .mockRejectedValueOnce(new Error('bridge failed'))
    const { result } = renderHook(() => useSessions())
    expect(result.current.loading).toBe(true)
    await act(async () => sessionChanged?.({ id: 'draft', reason: 'new' }))
    await act(async () => finishOld([]))
    expect(result.current.error).toContain('bridge failed')
    expect(result.current.loading).toBe(false)
  })

  it('ignores an old load after an authoritative session change', async () => {
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.loading).toBe(false))
    let resolveOld!: (value: []) => void
    mockSafeLoadSession.mockReturnValue(new Promise<[]>((resolve) => { resolveOld = resolve }))
    let old!: Promise<unknown>
    act(() => { old = result.current.switchSession('old') })
    act(() => sessionChanged?.({ id: 'new', reason: 'resume' }))
    await act(async () => { resolveOld([]); expect(await old).toBeNull() })
    expect(result.current.currentId).toBe('new')
  })

  it.each(['current', 'superseded'])('settles an overtaken switch using the displayed history (%s)', async (which) => {
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.loading).toBe(false))
    let acknowledge!: (value: null) => void
    mockSafeLoadSession.mockReturnValueOnce(new Promise(resolve => { acknowledge = resolve }))
    mockCurrentSessionID.mockResolvedValue(which === 'current' ? 'target' : 'other')
    let request!: Promise<unknown>
    act(() => { request = result.current.switchSession('target') })
    act(() => sessionChanged?.({id: 'other', reason: 'resume', currentChanged: true}))
    expect(result.current.selecting).toBe(true)
    await act(async () => { acknowledge(null); await request })
    if (which === 'current') {
      expect(result.current.selecting).toBe(true)
      act(() => sessionChanged?.({id: 'target', reason: 'resume', currentChanged: true}))
    }
    await waitFor(() => expect(result.current.selecting).toBe(false))
  })

  it('keeps the committed history when two switch replies return in reverse order', async () => {
    let finishOlder!: (value: null) => void
    let finishNewer!: (value: null) => void
    mockSafeLoadSession.mockReturnValueOnce(new Promise(resolve => { finishOlder = resolve }))
      .mockReturnValueOnce(new Promise(resolve => { finishNewer = resolve }))
    const displayed = vi.fn()
    const { result } = renderHook(() => useSessions(displayed))
    await waitFor(() => expect(result.current.loading).toBe(false))
    let older!: Promise<unknown>
    let newer!: Promise<unknown>
    act(() => {
      older = result.current.switchSession('B')
      newer = result.current.switchSession('C')
    })
    await act(async () => { finishNewer(null); await newer })
    act(() => sessionChanged?.({id: 'C', reason: 'resume', sequence: 22}))
    await act(async () => { finishOlder(null); await older })
    act(() => sessionChanged?.({id: 'B', reason: 'resume', sequence: 21}))
    expect(result.current.currentId).toBe('C')
    expect(result.current.selecting).toBe(false)
    expect(displayed.mock.calls.map(([event]) => event.id)).toEqual(['C'])
  })

  it.each(['resume', 'delete', 'new'])('preserves an own %s finalization error after its committed event', async (reason) => {
    mockSafeListSessions.mockResolvedValue([meta('current')])
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.currentId).toBe('current'))
    let reject!: (error: Error) => void
    const pending = new Promise<never>((_, fail) => { reject = fail })
    if (reason === 'delete') mockSafeDeleteSession.mockReturnValue(pending)
    else if (reason === 'new') mockSafeNewSession.mockReturnValueOnce(pending)
    else mockSafeLoadSession.mockReturnValue(pending)
    let operation!: Promise<unknown>
    act(() => {
      if (reason === 'delete') operation = result.current.deleteSession('current')
      else if (reason === 'new') operation = result.current.createSession()
      else operation = result.current.switchSession('current')
    })
    const changedId = reason === 'new' ? 'created' : 'current'
    act(() => sessionChanged?.({ id: reason === 'delete' ? '' : changedId, reason, changedId, currentChanged: true }))
    await act(async () => { reject(new Error('finalization failed')); await operation })
    expect(result.current.error).toContain('finalization failed')
  })

  it('does not reload current messages when another session is deleted', () => {
	expect(shouldReloadSessionMessages({
	  id: 'current', reason: 'delete', changedId: 'other', currentChanged: false, messages: [],
	})).toBe(false)
	expect(shouldReloadSessionMessages({
	  id: '', reason: 'delete', changedId: 'current', currentChanged: true, messages: [],
	})).toBe(true)
	expect(shouldReloadSessionMessages({
	  id: '', reason: 'delete', changedId: 'history', currentChanged: false, messages: [],
	})).toBe(false)
  })

  it('does not hydrate an attachment-created draft session', () => {
	expect(shouldHydrateEmptySession('draft', 'draft')).toBe(false)
	expect(shouldHydrateEmptySession('normal', null)).toBe(true)
  })

  it('keeps a pending history read when a different session is deleted', async () => {
    mockSafeListSessions.mockResolvedValue([meta('current'), meta('archive')])
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.currentId).toBe('current'))
    let finish!: (messages: unknown[]) => void
    mockSafeLoadSession.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    let history!: ReturnType<typeof result.current.switchSession>
    act(() => { history = result.current.switchSession('current', true) })
    mockSafeListSessions.mockResolvedValue([meta('current')])
    await act(async () => { await result.current.deleteSession('archive') })
    await act(async () => {
      finish([{ role: 'user', content: 'keep my history' }])
      expect(await history).toMatchObject([{ text: 'keep my history' }])
    })
  })

  it('retains a confirmed deletion when the session list cannot be refreshed', async () => {
    mockSafeListSessions.mockResolvedValue([meta('one'), meta('two')])
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.currentId).toBe('one'))
    mockSafeListSessions.mockRejectedValue(new Error('list unavailable'))
    await act(async () => {
      const deletion = await result.current.deleteSession('one')
      expect(deletion.deleted).toBe(true)
      expect(deletion.sessions.map(s => s.id)).toEqual(['two'])
    })
    expect(result.current.currentId).toBeNull()
    expect(result.current.sessions.map(s => s.id)).toEqual(['two'])
    expect(result.current.error).toContain('list unavailable')
  })

  it('ignores a list from before an archived session was deleted', async () => {
    const original = [meta('current'), meta('archive')]
    mockSafeListSessions.mockResolvedValue(original)
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.currentId).toBe('current'))
    let finish!: (list: SessionMeta[]) => void
    mockSafeListSessions.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    let refresh!: Promise<void>
    act(() => { refresh = result.current.refresh() })
    mockSafeListSessions.mockResolvedValue([meta('current')])
    await act(async () => { await result.current.deleteSession('archive') })
    await act(async () => { finish(original); await refresh })
    expect(result.current.sessions.map(s => s.id)).toEqual(['current'])
  })

  it('binds the first send to the active draft even with no saved sessions', async () => {
    const draft = {id: 'unsaved', sequence: 4, messages: []}
    mockCurrentHistory.mockResolvedValueOnce(draft)
    const displayed = vi.fn()
    const {result} = renderHook(() => useSessions(displayed))
    await waitFor(() => expect(result.current.currentId).toBe('unsaved'))
    expect(result.current.sessions).toEqual([])
    expect(displayed).toHaveBeenCalledWith(draft)
  })

  it('adopts the actual history when a run creates the first session after deletion', async () => {
    const displayed = vi.fn()
    const {result} = renderHook(() => useSessions(displayed))
    await waitFor(() => expect(result.current.loading).toBe(false))
    act(() => sessionChanged?.({id: '', reason: 'delete', currentChanged: true}))
    const created = {id: 'new-turn', messages: [{role: 'user', content: 'hello'}]}
    mockCurrentHistory.mockResolvedValueOnce(created)
    await act(async () => result.current.refresh(true))
    expect(result.current.currentId).toBe(created.id)
    expect(displayed).toHaveBeenLastCalledWith(created)
  })

  it.each(['rename', 'delete'])('keeps pending current history when a different session emits %s', async reason => {
    const displayed = vi.fn()
    const { result } = renderHook(() => useSessions(displayed))
    await waitFor(() => expect(result.current.loading).toBe(false))
    let resolve!: (value: unknown) => void
    mockCurrentHistory.mockImplementationOnce(() => new Promise(done => { resolve = done }))
    let pending!: Promise<void>
    await act(async () => { pending = result.current.refresh(true) })
    await act(async () => sessionChanged?.({ reason, changedId: 'older', currentChanged: false }))
    const history = { id: 'active', messages: [{ role: 'user', content: 'first turn' }] }
    await act(async () => { resolve(history); await pending })
    expect(result.current.currentId).toBe('active')
    expect(displayed).toHaveBeenLastCalledWith(history)
  })

  it('adopts a first-run ID without clearing the composer when the history is empty', async () => {
    const displayed = vi.fn()
    const {result} = renderHook(() => useSessions(displayed))
    await waitFor(() => expect(result.current.loading).toBe(false))
    mockCurrentHistory.mockResolvedValueOnce({id: 'first-turn', messages: []})
    await act(async () => result.current.refresh(true))
    expect(result.current.currentId).toBe('first-turn')
    expect(shouldReloadSessionMessages(displayed.mock.lastCall![0])).toBe(false)
  })

  it('ignores a delayed resume preceding the initial empty history snapshot', async () => {
    mockSafeListSessions.mockResolvedValue([meta('archived')])
    mockCurrentHistory.mockResolvedValueOnce({id: '', sequence: 7, messages: []})
    const {result} = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.loading).toBe(false))
    act(() => sessionChanged?.({id: 'deleted', sequence: 6, reason: 'resume'}))
    expect(result.current.currentId).toBeNull()
  })

  it('keeps an empty persisted list empty', async () => {
    const { result } = renderHook(() => useSessions())

    await waitFor(() => expect(result.current.loading).toBe(false))

    expect(result.current.sessions).toEqual([])
    expect(result.current.currentId).toBeNull()
  })

  it('treats null session lists from Wails as empty arrays', async () => {
    mockSafeListSessions.mockResolvedValue(null)
    const { result } = renderHook(() => useSessions())

    await waitFor(() => expect(result.current.loading).toBe(false))

    expect(result.current.sessions).toEqual([])
    expect(result.current.currentId).toBeNull()
  })

  it('selects a new draft without inserting it into the history list', async () => {
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.loading).toBe(false))

    await act(async () => {
      const created = await result.current.createSession()
      expect(created?.id).toBe('draft')
    })

    expect(result.current.sessions).toEqual([])
    expect(result.current.currentId).toBe('draft')
  })

  it('clears the current selection after deleting the last persisted session', async () => {
    mockSafeListSessions
      .mockResolvedValueOnce([meta('one')])
      .mockResolvedValueOnce([])
    const { result } = renderHook(() => useSessions())

    await waitFor(() => expect(result.current.currentId).toBe('one'))

    await act(async () => {
	  const resultValue = await result.current.deleteSession('one')
	  expect(resultValue).toEqual({ sessions: [], deleted: true })
    })

    expect(result.current.sessions).toEqual([])
    expect(result.current.currentId).toBeNull()
  })

  it('reports a failed deletion without claiming the session was removed', async () => {
    mockSafeListSessions.mockResolvedValue([meta('one')])
    mockSafeDeleteSession.mockRejectedValue(new Error('delete failed'))
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.currentId).toBe('one'))

    let deletion!: { sessions: SessionMeta[]; deleted: boolean }
    await act(async () => {
      deletion = await result.current.deleteSession('one')
    })

    expect(deletion.deleted).toBe(false)
    expect(deletion.sessions.map((session) => session.id)).toEqual(['one'])
    expect(result.current.currentId).toBe('one')
  })

  it('synchronizes the current session from runtime events', async () => {
    mockSafeListSessions
      .mockResolvedValueOnce([meta('one')])
      .mockResolvedValueOnce([meta('two'), meta('one')])
    const { result } = renderHook(() => useSessions())

    await waitFor(() => expect(result.current.currentId).toBe('one'))

    act(() => {
      sessionChanged?.({ id: 'two' })
    })

    await waitFor(() => expect(result.current.currentId).toBe('two'))
    await waitFor(() => expect(result.current.sessions.map((session) => session.id)).toEqual(['two', 'one']))
  })

  it('clears a session list error when a later metadata refresh succeeds', async () => {
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.loading).toBe(false))
    mockSafeListSessions.mockRejectedValueOnce(new Error('list unavailable'))
    await act(async () => sessionChanged?.({reason: 'rename', changedId: 'one'}))
    expect(result.current.error).toContain('list unavailable')
    mockSafeListSessions.mockResolvedValueOnce([meta('one')])
    await act(async () => sessionChanged?.({reason: 'rename', changedId: 'one'}))
    expect(result.current.sessions.map(session => session.id)).toEqual(['one'])
    expect(result.current.error).toBeNull()
  })

  it('ignores an older metadata refresh error after a newer one succeeds', async () => {
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.loading).toBe(false))
    let rejectOld!: (error: Error) => void
    mockSafeListSessions.mockImplementationOnce(() => new Promise((_resolve, reject) => { rejectOld = reject }))
      .mockResolvedValueOnce([meta('renamed')])
    act(() => sessionChanged?.({reason: 'rename', changedId: 'old'}))
    await act(async () => sessionChanged?.({reason: 'rename', changedId: 'renamed'}))
    await act(async () => rejectOld(new Error('old list failed')))
    expect(result.current.sessions.map(session => session.id)).toEqual(['renamed'])
    expect(result.current.error).toBeNull()
  })

  it('ignores stale session list results from older runtime events', async () => {
    mockSafeListSessions.mockResolvedValueOnce([meta('one')])
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.currentId).toBe('one'))

    let resolveOlder!: (sessions: SessionMeta[]) => void
    let resolveLatest!: (sessions: SessionMeta[]) => void
    mockSafeListSessions
      .mockImplementationOnce(() => new Promise((resolve) => { resolveOlder = resolve }))
      .mockImplementationOnce(() => new Promise((resolve) => { resolveLatest = resolve }))

    act(() => sessionChanged?.({ id: 'two' }))
    act(() => sessionChanged?.({ id: 'three' }))
    expect(result.current.currentId).toBe('three')

    await act(async () => resolveLatest([meta('three')]))
    await waitFor(() => expect(result.current.sessions.map((session) => session.id)).toEqual(['three']))
    await act(async () => resolveOlder([meta('two')]))

    expect(result.current.currentId).toBe('three')
    expect(result.current.sessions.map((session) => session.id)).toEqual(['three'])
  })

  it('preserves an authoritative empty current session across refreshes', async () => {
    mockSafeListSessions.mockResolvedValue([meta('one')])
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.currentId).toBe('one'))

    act(() => sessionChanged?.({ id: '' }))
    await waitFor(() => expect(result.current.currentId).toBeNull())
    await act(async () => {
      await result.current.refresh()
    })

    expect(result.current.sessions.map((session) => session.id)).toEqual(['one'])
    expect(result.current.currentId).toBeNull()
  })

  it('preserves system messages, reports unknown roles and separates summaries from tool calls', async () => {
    mockSafeLoadSession.mockResolvedValueOnce([
      { role: 'system', content: 'notice' },
      { role: 'obsolete', content: 'unknown role' },
      { role: 'assistant', content: 'done', blocks: [
        { callId: 'reused', toolName: 'edit', content: '[result#1]\nfirst' },
        { callId: 'reused', toolName: 'edit', content: 'second' },
        { summary: true, toolName: '子任务', content: '完成 2' },
        { toolName: 'write', content: 'no identity' },
      ] },
    ])
    const { result } = renderHook(() => useSessions())
    await waitFor(() => expect(result.current.loading).toBe(false))
    const loaded = await act(async () => result.current.switchSession('one'))
    expect(loaded?.[0]).toMatchObject({role:'system', text:'notice'})
    expect(loaded?.[1]).toMatchObject({role:'system', text:expect.stringContaining('obsolete')})
    expect(loaded?.[2].steps?.map(s => [s.id, s.args])).toEqual([['reused',''],['reused','']])
    expect(loaded?.[2].text).toContain('子任务：完成 2')
    expect(loaded?.[2].text).toContain('缺少调用 ID')
  })

  it('restores failed tool blocks as error steps', async () => {
    mockSafeListSessions.mockResolvedValueOnce([meta('one')])
    mockSafeLoadSession.mockResolvedValueOnce([
      {
        role: 'assistant',
        content: '',
        blocks: [
          {
            callId: 'shell-id',
            toolName: 'shell',
            args: '{"command":"false"}',
            content: 'command failed: exit status 1',
            isError: true,
          },
        ],
        images: null,
      },
    ])
    const { result } = renderHook(() => useSessions())

    await waitFor(() => expect(result.current.currentId).toBe('one'))

    const loaded = await act(async () => result.current.switchSession('one'))

    expect(loaded?.[0].steps?.[0]).toMatchObject({
      toolName: 'shell',
      status: 'error',
      isError: true,
    })
  })

  it('restores persisted assistant reasoning as completed thinking', async () => {
    mockSafeListSessions.mockResolvedValueOnce([meta('one')])
    mockSafeLoadSession.mockResolvedValueOnce([{
      role: 'assistant',
      content: 'done',
      reasoning: 'inspect repository',
      blocks: null,
      images: null,
    }])
    const { result } = renderHook(() => useSessions())

    await waitFor(() => expect(result.current.currentId).toBe('one'))
    const loaded = await act(async () => result.current.switchSession('one'))

    expect(loaded?.[0]).toMatchObject({
      reasoning: 'inspect repository',
      reasoningDone: true,
    })
  })

  it('loads edit and bash blocks expanded while keeping write collapsed', async () => {
    mockSafeListSessions.mockResolvedValueOnce([meta('one')])
    mockSafeLoadSession.mockResolvedValueOnce([
      {
        role: 'assistant',
        content: '',
        blocks: [
          {
            callId: 'edit-id',
            toolName: 'edit',
            args: '{"file_path":"/repo/app.ts"}',
            content: 'diff',
            isError: false,
          },
          {
            callId: 'shell-id',
            toolName: 'shell',
            args: '{"command":"npm test"}',
            content: 'ok',
            isError: false,
          },
          {
            callId: 'write-id',
            toolName: 'write',
            args: '{"file_path":"/repo/out.txt"}',
            content: 'written',
            isError: false,
          },
        ],
        images: null,
      },
    ])
    const { result } = renderHook(() => useSessions())

    await waitFor(() => expect(result.current.currentId).toBe('one'))

    const loaded = await act(async () => result.current.switchSession('one'))
    const steps = loaded?.[0].steps ?? []

    expect(steps.map((s) => ({ toolName: s.toolName, collapsed: s.collapsed }))).toEqual([
      { toolName: 'edit', collapsed: false },
      { toolName: 'shell', collapsed: false },
      { toolName: 'write', collapsed: true },
    ])
  })
})

it('refreshes renamed metadata without changing the active session or interrupting a pending switch', async () => {
  mockSafeListSessions.mockResolvedValue([meta('current')])
  const { result } = renderHook(() => useSessions())
  await waitFor(() => expect(result.current.currentId).toBe('current'))
  let finish!: (value: []) => void
  mockSafeLoadSession.mockReturnValueOnce(new Promise<[]>((resolve) => { finish = resolve }))
  let pending!: Promise<unknown>
  act(() => { pending = result.current.switchSession('next') })
  mockSafeListSessions.mockResolvedValue([{ ...meta('current'), name: 'Custom name' }])
  await act(async () => sessionChanged?.({ id: 'current', reason: 'rename', changedId: 'current', currentChanged: false }))
  expect(result.current.currentId).toBe('current')
  expect(result.current.sessions[0].name).toBe('Custom name')
  expect(shouldReloadSessionMessages({ reason: 'rename', currentChanged: false })).toBe(false)
  await act(async () => { finish([]); expect(await pending).toEqual([]) })
  expect(result.current.currentId).toBe('next')
})
