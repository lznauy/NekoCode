import { useCallback, useEffect, useRef, useState } from 'react'
import { safeDeleteTask, safeExportTaskOutputs, safeListTasks, safeSearchTaskOutputs, safeTaskAttempts, safeTaskHistory, safeTaskOutput } from '../../lib/wails'
import type { TaskSummary, TaskPage, TaskSearchPage, TaskHistoryPage, TaskAttemptsPage, TaskOutputPage } from '../../lib/wails'

export function TaskLibrary({ sessionID }: { sessionID: string }) {
  const [open, setOpen] = useState(false)
  const [all, setAll] = useState(false)
  const [offset, setOffset] = useState(0)
  const [page, setPage] = useState<Pick<TaskPage, 'items' | 'total' | 'has_more' | 'next_offset'> | null>(null)
  const [selection, setSelection] = useState<Pick<TaskSummary, 'id' | 'session_id'> | null>(null)
  const selected = selection && page?.items?.find(task => task.id === selection.id && task.session_id === selection.session_id)
  const selectedID = selected?.id
  const selectedSession = selected?.session_id
  const recorded = selected?.recorded
  const canDelete = selected && selected.delivery !== 'claimed' &&
    !['running', 'queued', 'waiting_dependencies', 'waiting_approval', 'waiting_question'].includes(selected.status)
  const [history, setHistory] = useState<TaskHistoryPage | null>(null)
  const [attempts, setAttempts] = useState<TaskAttemptsPage | null>(null)
  const [output, setOutput] = useState<{sequence: number; page: TaskOutputPage} | null>(null)
  const [query, setQuery] = useState('')
  const [search, setSearch] = useState<Pick<TaskSearchPage, 'hits' | 'has_more' | 'next'> | null>(null)
  const [deleting, setDeleting] = useState(false)
  const [listPending, setListPending] = useState(false)
  const [detailPending, setDetailPending] = useState(false)
  const pending = listPending || detailPending
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [refresh, setRefresh] = useState(0)
  const [deletionRevision, setDeletionRevision] = useState(0)
  const listScope = useRef({sessionID, all})
  const generation = useRef(0)
  const operation = useRef(0)
  const searchOperation = useRef<number | null>(null)
  useEffect(() => {
    listScope.current = {sessionID, all}
    operation.current++
    setSelection(null); setHistory(null); setAttempts(null); setSearch(null); setOutput(null)
    setDeleting(false); setOffset(0); setPage(null); setError(''); setNotice('')
  }, [sessionID, all])
  useEffect(() => {
    setPage(null); setDeleting(false)
  }, [sessionID, all, offset, open, refresh])
  useEffect(() => {
    const version = ++generation.current
    if (!open) return
    setError(''); setListPending(true)
    void safeListTasks(sessionID, all, offset).then(value => {
      if (generation.current !== version) return
      if (offset > 0 && value.total <= offset && !value.items?.length) {
        setOffset(Math.floor(Math.max(0, value.total - 1) / 50) * 50)
        return
      }
      setPage(value)
      setSelection(current => current && value.items?.some(task => task.id === current.id && task.session_id === current.session_id) ? current : null)
    }).catch(err => { if (generation.current === version) setError(String(err)) })
      .finally(() => { if (generation.current === version) setListPending(false) })
    return () => { generation.current++ }
  }, [sessionID, all, offset, open, refresh, deletionRevision])

  // Every selection and asynchronous operation owns a receipt. Earlier work may
  // finish, but its response can never overwrite a later task, query or session.
  const perform = useCallback(async <T,>(action: () => Promise<T>, apply: (value: T) => void) => {
    const receipt = ++operation.current
    const current = () => operation.current === receipt
    setDetailPending(true); setError(''); setNotice('')
    try {
      const value = await action()
      if (current()) apply(value)
    } catch (err) { if (current()) setError(String(err)) }
    finally { if (current()) setDetailPending(false) }
  }, [])
  useEffect(() => {
    setHistory(null); setAttempts(null); setSearch(null); setOutput(null); setDetailPending(false)
    if (!open || !selectedID || selectedSession === undefined) return
    setError(''); setNotice('')
    const receipt = ++operation.current
    const invalidate = () => { operation.current++ }
    if (recorded === false) return invalidate
    setDetailPending(true)
    const errors: string[] = []
    const load = async <T,>(request: Promise<T>, apply: (value: T) => void, label: string) => {
      try {
        const value = await request
        if (operation.current === receipt) apply(value)
      } catch (err) {
        if (operation.current !== receipt) return
        errors.push(`${label}加载失败：${err}`)
        setError(errors.join('；'))
      }
    }
    void Promise.all([
      load(safeTaskHistory(selectedSession, selectedID), setHistory, '任务过程'),
      load(safeTaskAttempts(selectedSession, selectedID), setAttempts, '执行轮次'),
    ]).then(() => {
      if (operation.current === receipt) setDetailPending(false)
    })
    return invalidate
  }, [open, selectedID, selectedSession, recorded, selection])
  const inspect = (task: TaskSummary) => {
    setSelection({id: task.id, session_id: task.session_id})
    setSearch(null); setOutput(null); setDeleting(false)
  }
  const find = (after=0) => {
    if (!selected || selected.recorded === false || !query.trim()) return
    void perform(() => {
      searchOperation.current = operation.current
      return safeSearchTaskOutputs(selected.session_id, selected.id, query, after)
    }, result => {
      setSearch(previous => after && previous
        ? { ...result, hits: [...previous.hits, ...result.hits] }
        : result)
    })
  }
  const changeQuery = (value: string) => {
    if (searchOperation.current === operation.current) {
      operation.current++
      setDetailPending(false)
      setError('')
    }
    setQuery(value)
    setSearch(null)
  }
  const exportOutputs = () => {
    if (!selected || selected.recorded === false) return
    void perform(() => safeExportTaskOutputs(selected.session_id, selected.id), path => {
      if (path) setNotice(`已导出到 ${path}`)
    })
  }
  const deleteSelected = () => {
    if (!canDelete) return
    void perform(async () => {
      await safeDeleteTask(selected.session_id, selected.id)
      const scope = listScope.current
      if (!scope.all && scope.sessionID && scope.sessionID !== selected.session_id) return
      setPage(current => {
        if (!current?.items) return current
        const items = current.items.filter(task => task.id !== selected.id || task.session_id !== selected.session_id)
        if (items.length === current.items.length) return current
        return {...current, items, total: current.total - 1, next_offset: Math.max(0, current.next_offset - 1)}
      })
      setSelection(current => current?.session_id === selected.session_id && current.id === selected.id ? null : current)
      setDeletionRevision(value => value + 1)
    }, () => setDeleting(false))
  }
  const olderAttempts = () => {
    if (!selected || !attempts) return
    void perform(() => safeTaskAttempts(selected.session_id, selected.id, attempts.before), setAttempts)
  }
  const olderHistory = () => {
    if (!selected || !history) return
    void perform(() => safeTaskHistory(selected.session_id, selected.id, history.before), page => {
      setHistory(page)
      setOutput(null)
    })
  }
  const readOutput = (sequence: number, offset=0) => {
    if (!selected) return
    void perform(() => safeTaskOutput(selected.session_id, selected.id, sequence, offset), page => setOutput({sequence, page}))
  }
  return <section aria-label="任务档案" className="space-y-2 border-t border-border pt-2">
    <button type="button" onClick={() => setOpen(!open)} aria-expanded={open}>任务档案 · 查看历史与输出</button>
    {open && <>
      <div className="flex items-center gap-3">
        <label><input type="checkbox" checked={all} onChange={event=>setAll(event.target.checked)} /> 全部会话</label>
        <button type="button" disabled={pending} onClick={()=>setRefresh(value=>value+1)}>刷新</button>
        <span>{page?.total ?? 0} 项任务</span>
      </div>
      <div className="max-h-64 space-y-2 overflow-auto">
        {page?.items?.map(task=><button type="button" key={`${task.session_id}/${task.id}`} onClick={()=>inspect(task)} className="block w-full rounded bg-surface p-2 text-left">
          <span>{task.title || task.id} · {task.status}</span><span className="block text-text-3">会话 {task.session_id} · {task.run_count} 轮</span>
        </button>)}
      </div>
        <div className="flex gap-3"><button type="button" disabled={pending || offset===0} onClick={()=>setOffset(Math.max(0,offset-50))}>上一页</button><button type="button" disabled={pending || !page?.has_more} onClick={()=>setOffset(page?.next_offset ?? 0)}>下一页</button></div>
      {selected && <div className="space-y-2 rounded bg-surface p-3">
        <p>{selected.title || selected.id} · {selected.status}</p>
        {selected?.workspace_kind && <p>工作区：{selected.workspace_kind === 'snapshot' ? '工作区快照' : selected.workspace_kind === 'head' ? 'HEAD 独立副本' : selected.workspace_kind === 'shared' ? '共享工作区' : selected.workspace_kind}</p>}
        <p className="whitespace-pre-wrap">{selected.prompt}</p>
        {!selected.before_attempt && selected.result && <pre className="max-h-40 overflow-auto whitespace-pre-wrap">{selected.result}</pre>}
        {selected.error && <p className="whitespace-pre-wrap break-words text-danger">{selected.error}</p>}
        <div className="flex gap-3">
          <button type="button" disabled={pending || selected.recorded === false} onClick={exportOutputs}>导出输出</button>
          <button type="button" disabled={pending || !canDelete} onClick={()=>setDeleting(true)}>删除任务</button>
        </div>
        {deleting && canDelete && <div role="alertdialog" aria-label="确认删除任务"><p>删除记录和专属输出？文件修改及 worktree 会保留。</p><button type="button" onClick={()=>setDeleting(false)}>保留</button><button type="button" disabled={pending} onClick={deleteSelected}>确认删除</button></div>}
        <form onSubmit={event=>{event.preventDefault();find()}} className="flex gap-2"><input aria-label="搜索任务输出" value={query} onChange={event=>changeQuery(event.target.value)} placeholder="搜索已保存工具输出" className="min-w-0 flex-1 bg-surface-2 p-1"/><button type="submit" disabled={pending || selected.recorded === false || !query.trim()}>搜索</button></form>
        {search && <div><p>{search.hits.length ? '匹配的工具输出' : '没有匹配输出'}</p>{search.hits.map(hit=><pre key={hit.sequence} className="whitespace-pre-wrap">#{hit.sequence} {hit.preview}</pre>)}{search.has_more && <button type="button" disabled={pending} onClick={()=>find(search.next ?? 0)}>更多匹配</button>}</div>}
        {selected.recorded === false ? <p>尚无可读取的执行记录。</p> : <>
          <details><summary>执行轮次</summary>{attempts?.attempts?.map(attempt=><p key={attempt.id}>第 {attempt.seq} 轮 · {attempt.status} · {attempt.total_tokens ?? 0} tokens</p>)}{attempts?.has_more && <button type="button" disabled={pending} onClick={olderAttempts}>更早轮次</button>}</details>
          <details>
            <summary>任务过程</summary>
            <div className="max-h-64 overflow-auto">
              <TaskHistoryRecords history={history} pending={pending} readOutput={readOutput} />
            </div>
            {history?.has_more && <button type="button" disabled={pending} onClick={olderHistory}>更早消息</button>}
          </details>
        </>}
        {output && <div><pre className="max-h-64 overflow-auto whitespace-pre-wrap">{output.page.content}</pre>{output.page.incomplete && <p>输出未完整保存</p>}{output.page.has_more && <button type="button" disabled={pending} onClick={()=>readOutput(output.sequence,output.page.next_offset)}>继续读取</button>}</div>}
      </div>}
      {notice && <p role="status">{notice}</p>}{error && <p role="alert" className="text-danger">{error}</p>}
    </>}
  </section>
}

function TaskHistoryRecords({ history, pending, readOutput }: {
  history: TaskHistoryPage | null
  pending: boolean
  readOutput: (sequence: number) => void
}) {
  if (!history?.records?.length) return null
  const [first] = history.records
  const contextCalls = new Map((first.context_only ? first.tool_calls ?? [] : []).map(call => [call.id, call]))
  return history.records.map((record, index) => {
    if (record.context_only) return null
    if (record.role !== 'tool' && !(record.role === 'user' && record.runtime_event)) contextCalls.clear()
    const context = record.role === 'tool' && record.tool_call_id ? contextCalls.get(record.tool_call_id) : undefined
    if (context) contextCalls.delete(context.id)
    return <div key={record.sequence ?? index}>
      <pre className="whitespace-pre-wrap">#{record.sequence} {record.role}{record.role === 'tool' && record.is_error ? ' · 工具执行失败' : ''}: {record.content}</pre>
      {(context ? [context] : record.tool_calls ?? []).map((call, i) =>
        <pre key={i} className="whitespace-pre-wrap">{call.name} {call.arguments}</pre>
      )}
      {record.role === 'tool' && record.output_path && record.sequence !== undefined &&
        <button type="button" disabled={pending} onClick={() => readOutput(record.sequence!)}>{record.output_incomplete ? '查看已保存的部分输出' : '完整工具输出'}</button>}
    </div>
  })
}
