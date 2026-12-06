import { useCallback, useEffect, useRef, useState } from 'react'
import {
  safeCurrentSessionID,
  safeCurrentSessionHistory,
  safeDeleteSession,
  safeEventsOn,
  safeListSessions,
  safeLoadSession,
  safeNewSession,
} from '../lib/wails'
import { genId } from '../lib/id'
import type { Msg, ToolStep } from '../types/events'
import type { api } from '../../wailsjs/go/models'
type SessionMeta = api.SessionMeta
type DisplayMessage = api.DisplayMessage

export interface SessionChangeEvent {
  sequence?: number
  attachmentDraft?: boolean
  id?: string
  reason?: string
  changedId?: string
	currentChanged?: boolean
  messages?: DisplayMessage[]
}

interface HistorySelection {
  id: string
  awaitingEvent: boolean
  observedID?: string
  previousID: string | null
  hydrating: boolean
  error?: string
}

export function shouldReloadSessionMessages(change: SessionChangeEvent): boolean {
  if (change.attachmentDraft || change.reason === 'draft' || change.reason === 'rename') return false
	return change.reason !== 'delete' || change.currentChanged === true
}

export function shouldHydrateEmptySession(currentId: string | null, attachmentDraftId: string | null): boolean {
	return Boolean(currentId) && currentId !== attachmentDraftId
}

export interface UseSessionsReturn {
  sessions: SessionMeta[]
  currentId: string | null
  loading: boolean
  selecting: boolean
  error: string | null
  refresh: (resolveEmptySelection?: boolean) => Promise<void>
  createSession: () => Promise<SessionMeta | null>
  switchSession: (id: string, hydrating?: boolean) => Promise<Msg[] | null>
  deleteSession: (id: string) => Promise<{ sessions: SessionMeta[]; deleted: boolean }>
}

export function useSessions(onChange?: (change: SessionChangeEvent) => void): UseSessionsReturn {
  const [sessions, setSessions] = useState<SessionMeta[]>([])
  const [currentId, setCurrentId] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [selecting, setSelecting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [listError, setListError] = useState<string | null>(null)
  const initializedRef = useRef(false)
  const listRequestRef = useRef(0)
  const syncGenerationRef = useRef(0)
  const operationRef = useRef(0)
  const pendingOperationRef = useRef<{ reason: string; id: string } | null>(null)
  const selectionRef = useRef<HistorySelection | null>(null)
  const latestSequence = useRef(0)
  const [awaiting, setAwaiting] = useState<HistorySelection | null>(null)

  const readSessionList = useCallback(async () => {
    const request = ++listRequestRef.current
    try {
      const list = normalizeSessions(await safeListSessions())
      if (request === listRequestRef.current) {
        setSessions(list)
        setListError(null)
      }
      return list
    } catch (err) {
      if (request === listRequestRef.current) setListError(String(err))
      return null
    }
  }, [])

  const confirmDisplayedSelection = useCallback(async (selection: HistorySelection) => {
    const displayed = selection.observedID
    if (displayed === undefined || selectionRef.current !== selection) return
    if (displayed !== selection.id) {
      if (!selection.awaitingEvent) return
      // A different event can precede the requested history or supersede it.
      // Only unlock if that event already displays the runtime's selection.
      try {
        if (await safeCurrentSessionID() !== displayed) return
      } catch (err) {
        if (selectionRef.current === selection) setError(String(err))
        return
      }
    }
    if (selectionRef.current === selection && selection.observedID === displayed) {
      selectionRef.current = null
      setSelecting(false)
    }
  }, [])

  const refresh = useCallback(async (resolveEmptySelection = false) => {
    const generation = ++syncGenerationRef.current
    setLoading(true)
    setError(null)
    try {
      const list = await readSessionList()
      if (list === null || generation !== syncGenerationRef.current) return
      if (resolveEmptySelection || !initializedRef.current) {
        // A live draft may coexist with older saved sessions.
        const change = await safeCurrentSessionHistory()
        if (generation !== syncGenerationRef.current) return
        latestSequence.current = Math.max(latestSequence.current, change.sequence ?? 0)
        if (change.id) {
          setCurrentId(change.id)
          // The first run can allocate an ID before accepting any input.
          // Keep the local draft and terminal error when its history is empty.
          onChange?.(resolveEmptySelection && !change.messages?.length ? {...change, reason: 'draft'} : change)
        } else if (change.sequence) {
          // A committed selection can be empty even when archived sessions remain.
          setCurrentId(null)
        } else if (!initializedRef.current && list.length > 0 && !resolveEmptySelection) {
          setCurrentId(list[0].id)
        }
        initializedRef.current = true
      }
    } catch (err) {
      if (generation === syncGenerationRef.current) setError(String(err))
    } finally {
      if (generation === syncGenerationRef.current) setLoading(false)
    }
  }, [onChange, readSessionList])

  useEffect(() => {
    refresh()
  }, [refresh])

  const receiveChange = useCallback((change: SessionChangeEvent) => {
    if (change.reason === 'rename' || (change.reason === 'delete' && change.currentChanged === false && change.changedId)) {
      if (!initializedRef.current) {
        void refresh()
      } else {
        void readSessionList()
      }
      return
    }
    if (change.sequence) {
      if (change.sequence <= latestSequence.current) return
      latestSequence.current = change.sequence
    }
    const id = change.id ?? ''
    const generation = ++syncGenerationRef.current
    operationRef.current++
    const selection = selectionRef.current
    if (selection) {
      selection.observedID = id
      void confirmDisplayedSelection(selection)
    }
    const pending = pendingOperationRef.current
    // The runtime assigns a new session's ID at commit, after the RPC starts.
    if (pending?.reason === 'new' && !pending.id && change.reason === 'new') {
      pending.id = change.changedId ?? id
    }
    // An own committed event supersedes the returned snapshot, but its
    // finalization error still belongs here. Other changes invalidate both.
    if (!pending || change.reason !== pending.reason || (change.changedId ?? change.id) !== pending.id) {
      pendingOperationRef.current = null
    }
    initializedRef.current = true
    setCurrentId(id || null)
    onChange?.(change)
    void readSessionList().finally(() => {
      if (generation === syncGenerationRef.current) setLoading(false)
    })
  }, [refresh, confirmDisplayedSelection, onChange, readSessionList])

  useEffect(() => safeEventsOn('session:changed', event => receiveChange(event as SessionChangeEvent)), [receiveChange])

  useEffect(() => {
    if (!selecting || !awaiting || selectionRef.current !== awaiting) return
    let active = true
    let timer: number
    const recover = async () => {
      if (!active || selectionRef.current !== awaiting) return
      try {
        const change = await safeCurrentSessionHistory()
        if (!active || selectionRef.current !== awaiting) return
        selectionRef.current = null
        setSelecting(false)
        setError(awaiting.error ?? null)
        // A rejected switch that left the current history intact must also keep its draft.
        const displayed = awaiting.observedID ?? awaiting.previousID
        if (!awaiting.error || awaiting.hydrating || (change.id || null) !== displayed) receiveChange(change)
      } catch (err) {
        if (!active || selectionRef.current !== awaiting) return
        setError('恢复会话历史失败：' + String(err))
        timer = window.setTimeout(recover, 2000)
      }
    }
    timer = window.setTimeout(recover, awaiting.error ? 0 : 500)
    return () => { active = false; window.clearTimeout(timer) }
  }, [awaiting, selecting, receiveChange])

  const createSession = useCallback(async () => {
    const operation = ++operationRef.current
    const pending = { reason: 'new', id: '' }
    pendingOperationRef.current = pending
    setError(null)
    try {
      const meta = await safeNewSession()
      if (!meta || operation !== operationRef.current) return null
      setCurrentId(meta.id)
      return meta
    } catch (err) {
      if (pendingOperationRef.current === pending) setError(String(err))
      return null
    } finally {
      if (pendingOperationRef.current === pending) pendingOperationRef.current = null
    }
  }, [])

  const switchSession = useCallback(async (id: string, hydrating = false) => {
    const operation = ++operationRef.current
    const pending = { reason: 'resume', id }
    const selection: HistorySelection = { id, awaitingEvent: false, previousID: currentId, hydrating }
    selectionRef.current = selection
    setSelecting(true)
    pendingOperationRef.current = pending
    setError(null)
    try {
      const raw = await safeLoadSession(id, hydrating)
      if (raw === null) {
        // A committed switch delivers its history in a separate Wails event.
        // Keep the old conversation read-only until that handoff completes.
        selection.awaitingEvent = true
        if (selectionRef.current === selection) setAwaiting(selection)
        await confirmDisplayedSelection(selection)
        return null
      }
      if (!raw || operation !== operationRef.current) return null
      const msgs = raw.map(mapDisplayMessage)
      setCurrentId(id)
      return msgs
    } catch (err) {
      if (pendingOperationRef.current === pending) setError(String(err))
      if (selectionRef.current === selection) {
        selection.awaitingEvent = true
        selection.error = String(err)
        setAwaiting(selection)
      }
      return null
    } finally {
      if (pendingOperationRef.current === pending) pendingOperationRef.current = null
      if (selectionRef.current === selection && !selection.awaitingEvent) {
        selectionRef.current = null
        setSelecting(false)
      }
    }
  }, [confirmDisplayedSelection, currentId])

  const deleteSession = useCallback(async (id: string): Promise<{ sessions: SessionMeta[]; deleted: boolean }> => {
    const affectsSelection = id === currentId || id === selectionRef.current?.id
    const operation = affectsSelection ? ++operationRef.current : operationRef.current
    const pending = { reason: 'delete', id }
    if (affectsSelection) pendingOperationRef.current = pending
    const ownsError = () => affectsSelection ? pendingOperationRef.current === pending : operation === operationRef.current
    setError(null)
    let deleted = false
    try {
      try {
        await safeDeleteSession(id)
        deleted = true
      } catch (err) {
        if (ownsError()) setError(String(err))
      }
      const refreshed = await readSessionList()
      let list = refreshed ?? sessions
      if (refreshed) {
        if (!deleted) deleted = !refreshed.some(session => session.id === id)
      } else if (deleted) {
        list = sessions.filter(session => session.id !== id)
        setSessions(current => current.filter(session => session.id !== id))
      }
      if (deleted && operation === operationRef.current) setCurrentId(current => current === id ? null : current)
      return { sessions: list, deleted }
    } finally {
      if (pendingOperationRef.current === pending) pendingOperationRef.current = null
    }
  }, [currentId, sessions, readSessionList])

  return {
    sessions,
    currentId,
    loading,
    selecting,
    error: error ?? listError,
    refresh,
    createSession,
    switchSession,
    deleteSession,
  }
}

function normalizeSessions(list: SessionMeta[] | null | undefined): SessionMeta[] {
  return Array.isArray(list) ? list : []
}

// mapDisplayMessage 将服务端 DisplayMessage 转换为前端 Msg。
// blocks 映射为 msg.steps，由 RunCard/ActivityRow/UnifiedDiff 渲染。
// images 映射为 msg.images，由 ImageGrid 渲染。
export function mapDisplayMessage(m: DisplayMessage): Msg {
  const id = genId()
  const role = m.role
  if (role !== 'system' && role !== 'user' && role !== 'assistant') {
    return { id, role: 'system', text: `无法显示历史消息：未知角色 ${JSON.stringify(role)}`, streaming: false }
  }
  const notes: string[] = []
  const steps: ToolStep[] = []
  for (const block of m.blocks ?? []) {
    if (block.summary) {
      notes.push(`${block.toolName}：${block.content}`)
    } else if (!block.callId) {
      notes.push(`工具 ${block.toolName} 的历史记录缺少调用 ID。`)
    } else {
      steps.push({
        id: block.callId,
        toolName: block.toolName,
        args: block.args ?? '',
        output: block.content,
        status: block.isError ? 'error' : 'done',
        isError: !!block.isError,
        fileChanged: block.fileChanged,
        collapsed: block.toolName !== 'edit' && block.toolName !== 'shell',
      })
    }
  }
  const text = [...notes, m.content].filter(Boolean).join('\n\n')
  const images = m.images?.length
    ? m.images.map((i) => ({
        path: i.path,
        url: i.url || undefined,
        width: i.width ?? 0,
        height: i.height ?? 0,
      }))
    : undefined
  return {
    id,
    role,
    roleId: role === 'assistant' ? (m.roleId || '历史角色未知') : undefined,
    roleDisplayName: role === 'assistant' ? m.roleDisplayName : undefined,
    text,
    reasoning: m.reasoning || undefined,
    reasoningDone: m.reasoning ? true : undefined,
    streaming: false,
    steps: steps.length > 0 ? steps : undefined,
    images,
  }
}
