import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import App from '../App'
const state = vi.hoisted(() => ({ chatError: null as string | null, sessionError: null as string | null, contextRead: vi.fn(), reply: vi.fn(), modeRead: vi.fn(), modeWrite: vi.fn(), listeners: new Map<string, Set<(event: unknown) => void>>() }))
vi.mock('../hooks/useChat', () => ({ useChat: () => ({ msgs: [], text: '', busy: false, error: state.chatError, setText: vi.fn(), send: vi.fn(), stop: vi.fn(), toggleStep: vi.fn(), setMessages: vi.fn(), clearMessages: vi.fn(), imageAttachments: [], pasteImages: vi.fn() }) }))
vi.mock('../hooks/useSessions', async (original) => ({ ...await original<typeof import('../hooks/useSessions')>(), useSessions: () => ({ sessions: [], currentId: null, loading: false, error: state.sessionError, createSession: vi.fn(), switchSession: vi.fn(), deleteSession: vi.fn(), refresh: vi.fn() }) }))
vi.mock('../hooks/useTheme', () => ({ useTheme: () => ({ theme: 'dark', toggle: vi.fn() }) }))
vi.mock('../hooks/useModelInfo', () => ({ useModelInfo: () => '' }))
vi.mock('../hooks/useAutoScroll', () => ({ useAutoScroll: () => ({ containerRef: { current: null }, endRef: { current: null }, follow: vi.fn() }) }))
vi.mock('../lib/wails', async (original) => ({ ...await original<typeof import('../lib/wails')>(), safeContextSnapshot: state.contextRead, safeInteractionMode: () => state.modeRead(), safeSetInteractionMode: state.modeWrite, safeReplyQuestion: (...args: unknown[]) => state.reply(...args), safeGetConfig: async () => null, safeSkillManagementView: async () => null, safeEventsOn: (name: string, cb: (event: unknown) => void) => {
 if (!state.listeners.has(name)) state.listeners.set(name, new Set())
 state.listeners.get(name)!.add(cb)
 return () => { state.listeners.get(name)?.delete(cb) }
} }))
beforeEach(() => { state.chatError = null; state.sessionError = null; state.listeners.clear(); state.modeRead.mockReset().mockResolvedValue(null); state.modeWrite.mockReset(); state.reply.mockReset(); state.reply.mockResolvedValue(undefined) })
const emit = (name: string, payload: unknown) => { for (const cb of state.listeners.get(name) ?? []) cb(payload) }
it.each(['chatError', 'sessionError'] as const)('presents %s to the user', async (kind) => {
 state[kind] = 'operation failed'
 render(<App />)
 expect(screen.getByRole('alert')).toHaveTextContent('operation failed')
 await act(async () => {})
})
it('closes only the matching resolved question', async () => {
 render(<App />)
 act(() => emit('agent:question', { id: 'one', questions: [{ question: 'Continue?', options: [{ label: 'Yes' }] }] }))
 expect(screen.getByRole('dialog')).toBeInTheDocument()
 act(() => emit('agent:question_resolved', { id: 'other' }))
 expect(screen.getByRole('dialog')).toBeInTheDocument()
 act(() => emit('agent:question_resolved', { id: 'one' }))
 await waitFor(() => expect(screen.queryByRole('dialog')).not.toBeInTheDocument())
})

it('keeps a new question when the old acknowledgment arrives in the same batch', async () => {
 let finish!: () => void
 state.reply.mockReturnValue(new Promise<void>(resolve => { finish = resolve }))
 render(<App />)
 act(() => emit('agent:question', { id: 'old', questions: [{ question: 'Old?', options: [{ label: 'Yes' }] }] }))
 fireEvent.click(screen.getByRole('button', { name: '回答' }))
 await act(async () => {
   emit('agent:question', { id: 'new', questions: [{ question: 'New?', options: [{ label: 'Yes' }] }] })
   finish()
   await Promise.resolve()
 })
 expect(screen.getByText('New?')).toBeInTheDocument()
})

it('keeps the confirmed mode after a failed selection', async () => {
 state.modeRead.mockResolvedValue({selected: 'standard', options: [{id: 'standard', label: 'Standard', description: 'Execute'}, {id: 'plan', label: 'Plan', description: 'Read only'}]})
 state.modeWrite.mockRejectedValue(new Error('runtime busy'))
 render(<App />)
 const select = await screen.findByRole('combobox', {name: '工作模式'})
 fireEvent.change(select, {target: {value: 'plan'}})
 await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('runtime busy'))
 expect(state.modeWrite).toHaveBeenCalledWith('plan', '')
 expect(select).toHaveValue('standard')
 await waitFor(() => expect(select).not.toBeDisabled())
})

it('queues parallel task prompts and preserves the next request after resolution', async () => {
 render(<App />)
 await act(async () => {})
 act(() => {
   emit('agent:question', { id: 'a', subAgentID: 'task-a', questions: [{ question: 'Task A?', options: [{ label: 'Yes' }] }] })
   emit('agent:question', { id: 'b', subAgentID: 'task-b', questions: [{ question: 'Task B?', options: [{ label: 'Yes' }] }] })
 })
 expect(screen.getByText('Task A?')).toBeInTheDocument()
 expect(screen.getByText('子任务：task-a')).toBeInTheDocument()
 expect(screen.queryByText('Task B?')).not.toBeInTheDocument()
 expect(screen.getByText('还有 1 项待处理')).toBeInTheDocument()
 act(() => emit('agent:question_resolved', { id: 'a' }))
 expect(screen.getByText('Task B?')).toBeInTheDocument()
 expect(screen.getByText('子任务：task-b')).toBeInTheDocument()
 act(() => emit('agent:question_resolved', { id: 'a' }))
 expect(screen.getByText('Task B?')).toBeInTheDocument()
 act(() => emit('agent:question_resolved', { id: 'b' }))
 expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
})

it('keeps task archives available in Standard mode', async () => {
 state.modeRead.mockResolvedValue({selected:'standard',options:[{id:'standard',label:'Standard',description:'Execute'}]})
 render(<App />)
 expect(await screen.findByRole('combobox',{name:'工作模式'})).toHaveValue('standard')
 expect(screen.getByRole('button',{name:'任务档案 · 查看历史与输出'})).toBeInTheDocument()
 expect(screen.queryByRole('region',{name:'后台任务'})).not.toBeInTheDocument()
})

it('previews mixed queued requests without opening another dialog', async () => {
 render(<App />)
 await act(async () => {})
 act(() => {
   emit('agent:question', { id: 'first', questions: [{ question: 'First question?', options: [{ label: 'Yes' }] }] })
   emit('agent:confirm', { id: 'approval', subAgentID: 'worker', toolName: 'shell', args: {} })
   emit('agent:question', { id: 'last', questions: [{ question: 'Later question?', options: [{ label: 'Yes' }] }] })
 })
 expect(screen.getByText('还有 2 项待处理')).toBeInTheDocument()
 expect(screen.getByRole('list', { name: '后续待处理请求' })).toHaveTextContent('子任务 worker · 审批 · shell')
 expect(screen.getByRole('list', { name: '后续待处理请求' })).toHaveTextContent('提问 · Later question?')
 expect(screen.getAllByRole('dialog')).toHaveLength(1)
 act(() => emit('agent:confirm_resolved', { id: 'approval' }))
 expect(screen.getByText('还有 1 项待处理')).toBeInTheDocument()
 expect(screen.getByText('First question?')).toBeInTheDocument()
})

it('keeps the latest context after closing and reopening the panel', async () => {
  let finishFirst!: (snapshot: unknown) => void
  state.contextRead.mockReturnValueOnce(new Promise(resolve => { finishFirst = resolve }))
    .mockResolvedValueOnce({ used: 50, budget: 100, percentUsed: 0.5, segments: [] })
  render(<App />)
  const open = screen.getByRole('button', { name: '上下文状态' })
  fireEvent.click(open)
  fireEvent.click(screen.getByRole('button', { name: '关闭上下文状态' }))
  fireEvent.click(open)
  expect(await screen.findByText('50 / 100 · 50% 已用')).toBeInTheDocument()
  await act(async () => finishFirst({ used: 1, budget: 100, percentUsed: 0.01, segments: [] }))
  expect(screen.getByText('50 / 100 · 50% 已用')).toBeInTheDocument()
})

it('renders empty context segments and reports bridge errors on a later request', async () => {
  state.contextRead.mockResolvedValueOnce({ used: 0, budget: 0, percentUsed: 0, segments: null })
    .mockRejectedValueOnce(new Error('session unavailable'))
  render(<App />)
  const open = screen.getByRole('button', { name: '上下文状态' })
  fireEvent.click(open)
  expect(await screen.findByText('0 / 0 · 0% 已用')).toBeInTheDocument()
  fireEvent.click(screen.getByRole('button', { name: '关闭上下文状态' }))
  fireEvent.click(open)
  expect(await screen.findByRole('alert')).toHaveTextContent('session unavailable')
  expect(screen.queryByText('0 / 0 · 0% 已用')).not.toBeInTheDocument()
})

it('removes prompts from a finished run when individual resolutions were lost', async () => {
  render(<App />)
  const question = (id: string, runID: string) => ({
    id, runID, subAgentID: 'worker', questions: [{ question: id, options: [{ label: 'Yes' }] }],
  })
  act(() => {
    emit('agent:question', question('Expired question', 'finished'))
    emit('agent:confirm', { id: 'expired', runID: 'finished', toolName: 'lookup', args: {} })
    emit('agent:question', question('Background question', 'background'))
  })
  expect(screen.getByText('Expired question')).toBeInTheDocument()
  await act(async () => emit('agent:done', { runID: 'finished', error: 'cancelled' }))
  expect(screen.getByText('Background question')).toBeInTheDocument()
  expect(screen.queryByText('Expired question')).not.toBeInTheDocument()
  expect(screen.queryByText(/项待处理/)).not.toBeInTheDocument()
})
