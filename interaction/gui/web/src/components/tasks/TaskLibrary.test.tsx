import { api } from '../../../wailsjs/go/models'
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { TaskLibrary } from './TaskLibrary'
import { safeDeleteTask, safeListTasks, safeSearchTaskOutputs, safeTaskAttempts, safeTaskHistory, safeTaskOutput } from '../../lib/wails'
import type { TaskHistoryPage, TaskSummary } from '../../lib/wails'

vi.mock('../../lib/wails', () => ({
  safeListTasks: vi.fn(), safeTaskHistory: vi.fn(), safeTaskAttempts: vi.fn(), safeTaskOutput: vi.fn(),
  safeDeleteTask: vi.fn(), safeExportTaskOutputs: vi.fn(), safeSearchTaskOutputs: vi.fn(),
}))
const task = (id: string): TaskSummary => new api.SubagentSummary({ id, session_id: 'session', title: id, recorded: true, profile: 'executor', status: 'completed', prompt: `prompt-${id}`, run_count: 1 })
const history = (content: string): TaskHistoryPage => new api.SubagentHistoryPage({ records: [{sequence: 1, role: 'assistant', content}], before: 1, end: 1, total: 1, has_more: false })
function deferred<T>() { let resolve!: (value: T) => void; const promise = new Promise<T>(done => { resolve = done }); return { promise, resolve } }
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({session_id: 'session', items: [task('A'), task('B')], total: 2, next_offset: 2, has_more: false}))
  vi.mocked(safeTaskHistory).mockImplementation(async (_parent, id) => history(`history-${id}`))
  vi.mocked(safeTaskAttempts).mockResolvedValue(new api.SubagentAttemptPage({session_id: 'session', subagent_id: 'A', attempts: [], before: 0, end: 0, total: 0, has_more: false}))
  vi.mocked(safeDeleteTask).mockResolvedValue(undefined)
})
async function openLibrary() {
  const view = render(<TaskLibrary sessionID="session" />)
  fireEvent.click(screen.getByRole('button', {name: /任务档案/}))
  await screen.findByRole('button', {name: /A · completed/})
  return view
}
describe('TaskLibrary', () => {
  it('shows the archived failure reason together with any partial result', async () => {
    const failed = task('worker')
    failed.status = 'failed'
    failed.error = 'The workspace could not be restored.'
    failed.result = 'Partial output'
    vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({ items: [failed], total: 1 }))
    render(<TaskLibrary sessionID="session" />)
    fireEvent.click(screen.getByRole('button', { name: /任务档案/ }))
    fireEvent.click(await screen.findByRole('button', { name: /worker · failed/ }))
    expect(await screen.findByText('Partial output')).toBeInTheDocument()
    expect(screen.getByText(failed.error)).toBeInTheDocument()
  })

  it('shows a queued task without requesting history or offering output actions before its first checkpoint', async () => {
    const queued = task('new')
    Object.assign(queued, {status: 'queued', run_count: 0, recorded: false, before_attempt: true})
    vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({items: [queued], total: 1}))
    render(<TaskLibrary sessionID="session" />)
    fireEvent.click(screen.getByRole('button', {name: /任务档案/}))
    fireEvent.click(await screen.findByRole('button', {name: /new · queued/}))
    expect(screen.getByText('prompt-new')).toBeInTheDocument()
    expect(safeTaskHistory).not.toHaveBeenCalled()
    expect(safeTaskAttempts).not.toHaveBeenCalled()
    expect(screen.getByRole('button', {name: '导出输出'})).toBeDisabled()
    fireEvent.change(screen.getByRole('textbox', {name: '搜索任务输出'}), {target: {value: 'terms'}})
    expect(screen.getByRole('button', {name: '搜索'})).toBeDisabled()
  })

  it('shows the blocked resume reason without displaying the previous result as current', async () => {
    const blocked = task('worker')
    Object.assign(blocked, {before_attempt: true, status: 'blocked', result: 'Previous result', error: 'Dependency failed'})
    vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({items: [blocked], total: 1}))
    render(<TaskLibrary sessionID="session" />)
    fireEvent.click(screen.getByRole('button', {name: /任务档案/}))
    fireEvent.click(await screen.findByRole('button', {name: /worker · blocked/}))
    await screen.findByText(/history-worker/)
    expect(screen.getByText('Dependency failed')).toBeInTheDocument()
    expect(screen.queryByText('Previous result')).not.toBeInTheDocument()
  })

  it('disables deletion while the coordinator holds a completed task for review', async () => {
    const claimed = task('A')
    claimed.delivery = 'claimed'
    vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({ items: [claimed], total: 1 }))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', { name: /A · completed/ }))
    await screen.findByText(/history-A/)
    expect(screen.getByRole('button', { name: '删除任务' })).toBeDisabled()
  })

  it('dismisses a delete confirmation when the refreshed task is running', async () => {
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.click(screen.getByRole('button', {name: '删除任务'}))
    const running = task('A')
    running.status = 'running'
    vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({items: [running], total: 1}))
    fireEvent.click(screen.getByRole('button', {name: '刷新'}))
    await screen.findByRole('button', {name: /A · running/})
    await screen.findByText(/history-A/)
    expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument()
    expect(screen.getByRole('button', {name: '删除任务'})).toBeDisabled()
  })

  it('displays history while attempts are still loading and ignores a late reply after switching tasks', async () => {
    const old = deferred<api.SubagentAttemptPage>()
    vi.mocked(safeTaskAttempts).mockReturnValueOnce(old.promise)
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.click(screen.getByRole('button', {name: /B · completed/}))
    await screen.findByText(/history-B/)
    await act(async () => old.resolve(new api.SubagentAttemptPage({attempts: [{id: 'old', seq: 7, status: 'obsolete'}]})))
    expect(screen.queryByText(/obsolete/)).not.toBeInTheDocument()
  })

  it('shows available task history when the attempt list fails to load', async () => {
    vi.mocked(safeTaskAttempts).mockRejectedValue(new Error('attempt list unavailable'))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    expect(await screen.findByRole('alert')).toHaveTextContent('attempt list unavailable')
    expect(screen.getByText(/history-A/)).toBeInTheDocument()
  })

  it('keeps earlier matches when loading more search results', async () => {
    vi.mocked(safeSearchTaskOutputs)
      .mockResolvedValueOnce(new api.TaskSearchPage({hits: [{sequence: 1, preview: 'first match'}], next: 1, has_more: true}))
      .mockResolvedValueOnce(new api.TaskSearchPage({hits: [{sequence: 2, preview: 'second match'}], next: 2, has_more: false}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.change(screen.getByRole('textbox', {name: '搜索任务输出'}), {target: {value: 'match'}})
    fireEvent.click(screen.getByRole('button', {name: '搜索'}))
    fireEvent.click(await screen.findByRole('button', {name: '更多匹配'}))
    await screen.findByText(/second match/)
    expect(screen.getByText(/first match/)).toBeInTheDocument()
  })

  it('refreshes the selected task status, actions and history together', async () => {
    const running = task('A')
    running.status = 'running'
    vi.mocked(safeListTasks).mockResolvedValueOnce(new api.SubagentPage({items: [running], total: 1}))
    render(<TaskLibrary sessionID="session" />)
    fireEvent.click(screen.getByRole('button', {name: /任务档案/}))
    fireEvent.click(await screen.findByRole('button', {name: /A · running/}))
    await screen.findByText(/history-A/)
    expect(screen.getByRole('button', {name: '删除任务'})).toBeDisabled()
    vi.mocked(safeTaskHistory).mockResolvedValue(history('finished-history'))
    fireEvent.click(screen.getByRole('button', {name: '刷新'}))
    await screen.findByText(/finished-history/)
    expect(screen.getByRole('button', {name: '删除任务'})).toBeEnabled()
    expect(screen.queryByText(/A · running/)).not.toBeInTheDocument()
  })

  it('reloads the selection when reopened during a detail request', async () => {
    const old = deferred<TaskHistoryPage>()
    vi.mocked(safeTaskHistory).mockReturnValueOnce(old.promise)
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    fireEvent.click(screen.getByRole('button', {name: /任务档案/}))
    fireEvent.click(screen.getByRole('button', {name: /任务档案/}))
    await screen.findByText(/history-A/)
    await act(async () => old.resolve(history('obsolete-history')))
    expect(screen.queryByText(/obsolete-history/)).not.toBeInTheDocument()
  })

  it('uses the cross-page call header without rendering it as another history message', async () => {
    vi.mocked(safeTaskHistory).mockResolvedValue(new api.SubagentHistoryPage({records: [
      {role: 'assistant', context_only: true, content: 'already shown', tool_calls: [
        {id: 'read-1', name: 'read', arguments: '{"path":"notes.txt"}'},
        {id: 'orphan', name: 'earlier-tool', arguments: 'earlier arguments'},
      ]},
      {role: 'user', sequence: 2, content: 'runtime notice', runtime_event: true},
      {role: 'tool', sequence: 3, tool_call_id: 'read-1', content: 'preview'},
      {role: 'user', sequence: 4, content: 'new turn'},
      {role: 'tool', sequence: 5, tool_call_id: 'orphan', content: 'unmatched result'},
    ]}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    fireEvent.click(screen.getByText('任务过程'))
    await screen.findByText(/preview/)
    expect(screen.queryByText(/already shown/)).not.toBeInTheDocument()
    expect(screen.getByText(/read/)).toBeVisible()
    expect(screen.getByText(/notes\.txt/)).toBeVisible()
    expect(screen.queryByText(/earlier arguments/)).not.toBeInTheDocument()
  })

  it('clears old output and matches when the selected task is refreshed', async () => {
    vi.mocked(safeTaskHistory).mockResolvedValue(new api.SubagentHistoryPage({records: [
      {role: 'tool', sequence: 2, content: 'history-A', output_path: 'recorded.txt'},
    ]}))
    vi.mocked(safeTaskOutput).mockResolvedValue(new api.SubagentOutputPage({content: 'old full output'}))
    vi.mocked(safeSearchTaskOutputs).mockResolvedValue(new api.TaskSearchPage({hits: [{sequence: 2, preview: 'old match'}]}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.change(screen.getByRole('textbox', {name: '搜索任务输出'}), {target: {value: 'match'}})
    fireEvent.click(screen.getByRole('button', {name: '搜索'}))
    await screen.findByText(/old match/)
    fireEvent.click(screen.getByText('任务过程'))
    fireEvent.click(screen.getByRole('button', {name: '完整工具输出'}))
    await screen.findByText('old full output')
    fireEvent.click(screen.getByRole('button', {name: '刷新'}))
    await screen.findByText(/history-A/)
    expect(screen.queryByText(/old match/)).not.toBeInTheDocument()
    expect(screen.queryByText('old full output')).not.toBeInTheDocument()
    expect(screen.getByRole('textbox', {name: '搜索任务输出'})).toHaveValue('match')
  })

  it('keeps full output on a failed page change and clears it when older messages load', async () => {
    vi.mocked(safeTaskHistory)
      .mockResolvedValueOnce(new api.SubagentHistoryPage({records: [
        {role: 'tool', sequence: 3, content: 'recent preview', output_path: 'recorded.txt'},
      ], before: 3, has_more: true}))
      .mockRejectedValueOnce(new Error('history unavailable'))
      .mockResolvedValueOnce(history('earlier message'))
    vi.mocked(safeTaskOutput).mockResolvedValue(new api.SubagentOutputPage({content: 'recent full output', has_more: true, next_offset: 100}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    fireEvent.click(screen.getByText('任务过程'))
    fireEvent.click(await screen.findByRole('button', {name: '完整工具输出'}))
    await screen.findByText('recent full output')
    fireEvent.click(screen.getByRole('button', {name: '更早消息'}))
    expect(await screen.findByRole('alert')).toHaveTextContent('history unavailable')
    expect(screen.getByText('recent full output')).toBeVisible()
    fireEvent.click(screen.getByRole('button', {name: '更早消息'}))
    await screen.findByText(/earlier message/)
    expect(screen.queryByText('recent full output')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', {name: '继续读取'})).not.toBeInTheDocument()
  })

  it('distinguishes failed tool output from successful output in task history', async () => {
    vi.mocked(safeTaskHistory).mockResolvedValue(new api.SubagentHistoryPage({records: [
      {role: 'tool', sequence: 1, content: 'no records', is_error: true},
      {role: 'tool', sequence: 2, content: 'no records'},
    ]}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    fireEvent.click(screen.getByText('任务过程'))
    expect(await screen.findByText(/工具执行失败/)).toBeVisible()
    expect(screen.getAllByText(/工具执行失败/)).toHaveLength(1)
  })

  it('labels a partial tool output in history before opening the file', async () => {
    vi.mocked(safeTaskHistory).mockResolvedValue(new api.SubagentHistoryPage({records: [
      {role: 'tool', sequence: 1, content: 'partial preview', output_path: 'partial.txt', output_incomplete: true},
      {role: 'tool', sequence: 2, content: 'complete preview', output_path: 'full.txt'},
    ]}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    fireEvent.click(screen.getByText('任务过程'))
    await screen.findByText(/partial preview/)
    expect(screen.getByRole('button', {name: '查看已保存的部分输出'})).toBeVisible()
    expect(screen.getAllByRole('button', {name: '完整工具输出'})).toHaveLength(1)
    expect(safeTaskOutput).not.toHaveBeenCalled()
  })

  it('offers full output only for committed tool records with a stored file', async () => {
    vi.mocked(safeTaskHistory).mockResolvedValue(new api.SubagentHistoryPage({records: [
      {role: 'tool', sequence: 1, content: 'inline text'},
      {role: 'tool', sequence: 2, content: 'file preview', output_path: 'recorded.txt'},
    ]}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/file preview/)
    fireEvent.click(screen.getByText('任务过程'))
    expect(screen.getAllByRole('button', {name: '完整工具输出'})).toHaveLength(1)
  })
  it('keeps the selected task when an earlier detail request finishes last', async () => {
    const first = deferred<TaskHistoryPage>()
    vi.mocked(safeTaskHistory).mockImplementation(async (_parent,id) => id === 'A' ? first.promise : history('history-B'))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    fireEvent.click(screen.getByRole('button', {name: /B · completed/}))
    await screen.findByText(/history-B/)
    await act(async () => first.resolve(history('history-A')))
    expect(screen.queryByText(/history-A/)).not.toBeInTheDocument()
    expect(screen.getByText(/history-B/)).toBeInTheDocument()
  })
  it('keeps loading task history while the user edits the search query', async () => {
    const records=deferred<TaskHistoryPage>()
    vi.mocked(safeTaskHistory).mockReturnValue(records.promise)
    await openLibrary()
    fireEvent.click(screen.getByRole('button',{name:/A · completed/}))
    fireEvent.change(screen.getByRole('textbox',{name:'搜索任务输出'}),{target:{value:'prepare query'}})
    await act(async()=>records.resolve(history('loaded-history')))
    expect(screen.getByText(/loaded-history/)).toBeInTheDocument()
  })

  it('discards a search response after its query changes', async () => {
    const result = deferred<api.TaskSearchPage>()
    vi.mocked(safeSearchTaskOutputs).mockReturnValue(result.promise)
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.change(screen.getByRole('textbox', {name: '搜索任务输出'}), {target: {value: 'first'}})
    fireEvent.click(screen.getByRole('button', {name: '搜索'}))
    fireEvent.change(screen.getByRole('textbox', {name: '搜索任务输出'}), {target: {value: 'second'}})
    await act(async () => result.resolve(new api.TaskSearchPage({hits: [{sequence: 1, preview: 'obsolete-match'}], next: 1, total: 1, has_more: false})))
    expect(screen.queryByText(/obsolete-match/)).not.toBeInTheDocument()
  })
  it('can search for a new query before the superseded request fails', async () => {
    let fail!: (error: Error) => void
    vi.mocked(safeSearchTaskOutputs)
      .mockReturnValueOnce(new Promise((_resolve, reject) => { fail = reject }))
      .mockResolvedValueOnce(new api.TaskSearchPage({hits: [{sequence: 2, preview: 'current match'}]}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    const input = screen.getByRole('textbox', {name: '搜索任务输出'})
    const submit = screen.getByRole('button', {name: '搜索'})
    fireEvent.change(input, {target: {value: 'first'}})
    fireEvent.click(submit)
    fireEvent.change(input, {target: {value: 'second'}})
    expect(submit).toBeEnabled()
    fireEvent.click(submit)
    await screen.findByText(/current match/)
    await act(async () => fail(new Error('old search failed')))
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.getByText(/current match/)).toBeInTheDocument()
  })
  it('binds delete confirmation to its selected task and does not clear a later selection', async () => {
    const deleted = deferred<void>()
    const nextHistory = deferred<TaskHistoryPage>()
    vi.mocked(safeTaskHistory).mockImplementation(async (_parent, id) => id === 'B' ? nextHistory.promise : history('history-A'))
    vi.mocked(safeDeleteTask).mockReturnValue(deleted.promise)
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.click(screen.getByRole('button', {name: '删除任务'}))
    expect(safeDeleteTask).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', {name: '确认删除'}))
    fireEvent.click(screen.getByRole('button', {name: /B · completed/}))
    vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({session_id: 'session', items: [task('B')], total: 1, has_more: false}))
    await act(async () => deleted.resolve())
    await waitFor(() => expect(screen.queryByRole('button', {name: /A · completed/})).not.toBeInTheDocument())
    await act(async () => nextHistory.resolve(history('history-B')))
    expect(screen.getByText(/history-B/)).toBeInTheDocument()
    expect(safeDeleteTask).toHaveBeenCalledWith('session','A')
    expect(screen.getByText('prompt-B')).toBeInTheDocument()
    expect(vi.mocked(safeTaskHistory).mock.calls.filter(([, id]) => id === 'B')).toHaveLength(1)
  })
  it('preserves another task’s search results when an earlier deletion finishes', async () => {
    const deleted = deferred<void>()
    vi.mocked(safeDeleteTask).mockReturnValue(deleted.promise)
    vi.mocked(safeSearchTaskOutputs).mockResolvedValue(new api.TaskSearchPage({hits: [{sequence: 1, preview: 'match in B'}]}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.click(screen.getByRole('button', {name: '删除任务'}))
    fireEvent.click(screen.getByRole('button', {name: '确认删除'}))
    fireEvent.click(screen.getByRole('button', {name: /B · completed/}))
    await screen.findByText(/history-B/)
    fireEvent.change(screen.getByRole('textbox'), {target: {value: 'match'}})
    fireEvent.click(screen.getByRole('button', {name: '搜索'}))
    await screen.findByText(/match in B/)
    vi.mocked(safeListTasks).mockResolvedValue(new api.SubagentPage({items: [task('B')], total: 1}))
    await act(async () => deleted.resolve())
    expect(screen.getByText('1 项任务')).toBeInTheDocument()
    expect(screen.getByText(/match in B/)).toBeInTheDocument()
  })
  it('keeps the current session’s list error when a deletion in all sessions finishes', async () => {
    const deleted = deferred<void>()
    const other = task('other-task')
    other.session_id = 'other'
    vi.mocked(safeDeleteTask).mockReturnValueOnce(deleted.promise)
    await openLibrary()
    vi.mocked(safeListTasks).mockResolvedValueOnce(new api.SubagentPage({items: [other], total: 1}))
    const scope = screen.getByRole('checkbox', {name: '全部会话'})
    fireEvent.click(scope)
    fireEvent.click(await screen.findByRole('button', {name: /other-task · completed/}))
    await screen.findByText(/history-other-task/)
    fireEvent.click(screen.getByRole('button', {name: '删除任务'}))
    fireEvent.click(screen.getByRole('button', {name: '确认删除'}))
    vi.mocked(safeListTasks).mockRejectedValueOnce(new Error('current session unavailable'))
    fireEvent.click(scope)
    await screen.findByRole('alert')
    await act(async () => deleted.resolve())
    expect(safeListTasks).toHaveBeenCalledTimes(3)
    expect(screen.getByRole('alert')).toHaveTextContent('current session unavailable')
  })

  it('removes the confirmed deletion even if refreshing the task list fails', async () => {
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: /A · completed/}))
    await screen.findByText(/history-A/)
    fireEvent.click(screen.getByRole('button', {name: '删除任务'}))
    vi.mocked(safeListTasks).mockRejectedValueOnce(new Error('list offline'))
    fireEvent.click(screen.getByRole('button', {name: '确认删除'}))
    await screen.findByRole('alert')
    expect(screen.queryByRole('button', {name: /A · completed/})).not.toBeInTheDocument()
    expect(screen.getByRole('button', {name: /B · completed/})).toBeInTheDocument()
    expect(screen.getByText('1 项任务')).toBeInTheDocument()
  })

  it('returns to the previous page after deleting the last task on the last page', async () => {
    const firstPage = Array.from({length: 50}, (_, i) => task(i === 0 ? 'A' : 'task-' + i))
    let removed = false
    vi.mocked(safeListTasks).mockImplementation(async (_session, _all, offset) =>
      new api.SubagentPage({
        items: offset ? (removed ? [] : [task('last')]) : firstPage,
        total: removed ? 50 : 51,
        next_offset: offset && !removed ? 51 : 50,
        has_more: !offset && !removed,
      }))
    vi.mocked(safeDeleteTask).mockImplementation(async () => { removed = true })
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: '下一页'}))
    fireEvent.click(await screen.findByRole('button', {name: /last · completed/}))
    await screen.findByText(/history-last/)
    fireEvent.click(screen.getByRole('button', {name: '删除任务'}))
    fireEvent.click(screen.getByRole('button', {name: '确认删除'}))
    await screen.findByRole('button', {name: /A · completed/})
    expect(screen.getByRole('button', {name: '上一页'})).toBeDisabled()
    expect(screen.getByRole('button', {name: '下一页'})).toBeDisabled()
  })

  it('removes old-session rows immediately while loading the selected session', async () => {
    const next = deferred<api.SubagentPage>()
    const view=await openLibrary()
    vi.mocked(safeListTasks).mockReturnValue(next.promise)
    view.rerender(<TaskLibrary sessionID="other-session" />)
    await waitFor(() => expect(safeListTasks).toHaveBeenLastCalledWith('other-session',false,0))
    expect(screen.queryByRole('button', {name: /A · completed/})).not.toBeInTheDocument()
    await act(async () => next.resolve(new api.SubagentPage({session_id:'other-session',items:[],total:0,next_offset:0,has_more:false})))
  })
  it('returns to a valid page when another window removes several tasks', async () => {
    vi.mocked(safeListTasks)
      .mockResolvedValueOnce(new api.SubagentPage({items: [task('A')], total: 51, has_more: true, next_offset: 50}))
      .mockResolvedValueOnce(new api.SubagentPage({items: [], total: 1, has_more: false, next_offset: 1}))
      .mockResolvedValueOnce(new api.SubagentPage({items: [task('remaining')], total: 1, has_more: false, next_offset: 1}))
    await openLibrary()
    fireEvent.click(screen.getByRole('button', {name: '下一页'}))
    await screen.findByRole('button', {name: /remaining · completed/})
    expect(screen.getByRole('button', {name: '上一页'})).toBeDisabled()
    expect(safeListTasks).toHaveBeenLastCalledWith('session', false, 0)
  })
})
