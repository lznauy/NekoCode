import { isSlashCommandInput, trimUserInput } from '../lib/commandInput'
import { useCallback, useRef, useState } from 'react'
import type { MutableRefObject } from 'react'
import { persistentTool } from '../lib/toolPolicy'
import { genId } from '../lib/id'
import { isUnifiedDiffContent } from '../lib/diffFormat'
import { safeAbort, safeDeleteClipboardImage, safeSaveClipboardImage, safeSendMessage } from '../lib/wails'
import { useWailsEvents } from './useWailsEvents'
import type {
  CompactionEvent,
  AgentPhase,
  PhaseEvent,
  MetricsPayload,
  Msg,
  SubAgent,
  TodoItem,
  ToolStep,
  ToolCallRef,
  ToggleToolStep,
  ToolStartPayload,
  ToolDonePayload,
  InputAcceptedEvent,
  StatusEvent,
  DoneEvent,
  ToolPreviewPayload,
} from '../types/events'
import type { UIImageRef } from '../types/events'

export interface UseChatReturn {
  msgs: Msg[]
  text: string
  setText: (text: string) => void
  busy: boolean
  stopping: boolean
  error: string | null
  send: (input?: string, sessionID?: string) => void
  stop: () => void
  toggleStep: ToggleToolStep
  setMessages: (msgs: Msg[]) => void
  clearMessages: () => void
  imageAttachments: ImageInputAttachment[]
  pasteImages: (files: File[], start: number, end: number) => Promise<void>
}

export interface ImageInputAttachment {
  label: string
  path: string
}

interface PendingSubmission {
  id: string
  draftText: string
  draftImages: ImageInputAttachment[]
  draftGeneration: number
  acceptedImagePaths: Set<string>
}

const MAX_IMAGE_ATTACHMENTS = 8

const emptyRunMsg = (id: string): Msg => ({
  id,
  role: 'assistant',
  text: '',
  streamText: '',
  streaming: true,
  phase: 'thinking' as AgentPhase,
  tokens: { prompt: 0, completion: 0 },
  steps: [],
  reasoning: '',
  reasoningDone: false,
  todos: [],
  subagents: [],
  activity: { reads: 0, searches: 0, fetches: 0, other: 0 },
  elapsedMs: 0,
  compactCount: 0,
})

export function useChat(): UseChatReturn {
  const [msgs, setMsgs] = useState<Msg[]>([])
  const [text, setTextState] = useState('')
  const [imageAttachments, setImageAttachments] = useState<ImageInputAttachment[]>([])
  const draftImagesRef = useRef(imageAttachments)
  const replaceDraftImages = useCallback((next: ImageInputAttachment[]) => {
    draftImagesRef.current = next
    setImageAttachments(next)
  }, [])
  const [busy, setBusy] = useState(false)
  const runtimeBusyRef = useRef(false)
  const [stopping, setStopping] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const sidRef = useRef<string | null>(null)
  const userSidRef = useRef<string | null>(null)
  // Local placeholders have no run identity until input acceptance. An automatic
  // coordinator may win admission first, so these IDs must survive independently
  // of the active assistant buffers until replaced or accepted.
  const optimisticTurnRef = useRef<{ userSid: string; sid: string; awaitsAdmission: boolean; replySettled?: boolean } | null>(null)
  const sendingRef = useRef(false)
  const startupRef = useRef<Promise<void> | null>(null)
  // RPC ownership survives an automatic review replacing the active reply.
  const submissionRef = useRef<{ sid: string; pending: boolean } | null>(null)
  const abortedRef = useRef(false)
  const cancellationRef = useRef<{ terminal: boolean; acknowledged: boolean } | null>(null)
  const finishCancellation = useCallback(() => {
    const cancellation = cancellationRef.current
    if (!cancellation?.terminal || !cancellation.acknowledged) return
    cancellationRef.current = null
    sendingRef.current = false
    setStopping(false)
    // A queued demand may already own the UI before the old Abort RPC returns.
    if (abortedRef.current) setBusy(false)
  }, [])
  const textBufferRef = useRef('')
  const responseTextRef = useRef({ sid: '', length: 0 })
  const reasoningBufferRef = useRef('')
  const textDoneRef = useRef(false)
  const reasoningDoneRef = useRef(false)
  const activityBufferRef = useRef({ reads: 0, searches: 0, fetches: 0, other: 0 })
  const hasStreamTextRef = useRef(false)
  const streamBreakPendingRef = useRef(false)
  const flushTimerRef = useRef<number | null>(null)
	const nextImageIDRef = useRef(0)
	const draftGenerationRef = useRef(0)
	const pendingSubmissionRef = useRef<PendingSubmission | null>(null)

	const deleteClipboardImage = useCallback((path: string) => {
	  void safeDeleteClipboardImage(path).catch((err: unknown) => {
		const detail = String(err)
		console.error(`Failed to clean up clipboard image ${path}:`, err)
		if (detail.includes('application is shutting down')) return
		setError((current) => current ?? `清理图片附件失败：${detail}`)
	  })
	}, [])

	const settlePendingSubmission = useCallback((restoreCurrentDraft: boolean, restoreText = false) => {
	  const pending = pendingSubmissionRef.current
	  pendingSubmissionRef.current = null
	  if (!pending) return
	  const unaccepted = pending.draftImages.filter((image) => !pending.acceptedImagePaths.has(image.path))
	  if (!restoreText && unaccepted.length === 0) return
	  if (restoreCurrentDraft && pending.draftGeneration === draftGenerationRef.current) {
		const acceptedLabels = pending.draftImages
		  .filter((image) => pending.acceptedImagePaths.has(image.path))
		  .map((image) => image.label)
		const restoredText = acceptedLabels.length
		  ? acceptedLabels.reduce((value, label) => value.split(label).join(''), pending.draftText).trim()
		  : pending.draftText
		setTextState((current) => current === '' ? restoredText : current)
		if (draftImagesRef.current.length === 0) replaceDraftImages(unaccepted)
		return
	  }
	  for (const image of unaccepted) deleteClipboardImage(image.path)
	}, [deleteClipboardImage, replaceDraftImages])

  const setText = useCallback((next: string) => {
	draftGenerationRef.current += 1
    setTextState(next)
    const current = draftImagesRef.current
    const kept = current.filter((image) => next.includes(image.label))
    if (kept.length === current.length) return
    replaceDraftImages(kept)
    for (const image of current) {
      if (!kept.includes(image)) deleteClipboardImage(image.path)
    }
  }, [deleteClipboardImage, replaceDraftImages])

  const pasteImages = useCallback(async (files: File[], start: number, end: number) => {
	const generation = draftGenerationRef.current
    const before = text.slice(0, start)
    const after = text.slice(end)
    const replaced = draftImagesRef.current.filter(image => !before.includes(image.label) && !after.includes(image.label))
	if (draftImagesRef.current.length - replaced.length + files.length > MAX_IMAGE_ATTACHMENTS) {
	  setError(`单条消息最多附加 ${MAX_IMAGE_ATTACHMENTS} 张图片`)
	  return
	}
    const saved: ImageInputAttachment[] = []
    try {
      for (const file of files) {
        const dataURL = await fileDataURL(file)
        if (generation !== draftGenerationRef.current) break
        const path = await safeSaveClipboardImage(dataURL)
        if (generation !== draftGenerationRef.current) {
          deleteClipboardImage(path)
          break
        }
        let label: string
        do {
          nextImageIDRef.current += 1
          label = `[Image #${nextImageIDRef.current}]`
        } while (text.includes(label) || saved.some((image) => image.label === label))
        saved.push({ label, path })
      }
    } catch (err) {
      for (const image of saved) deleteClipboardImage(image.path)
      if (generation === draftGenerationRef.current) setError(String(err))
      return
    }
    if (generation !== draftGenerationRef.current) {
      for (const image of saved) deleteClipboardImage(image.path)
      return
    }
    if (saved.length === 0) return
    draftGenerationRef.current += 1
	for (const image of replaced) deleteClipboardImage(image.path)
    replaceDraftImages([...draftImagesRef.current.filter((image) => !replaced.includes(image)), ...saved])
    setTextState((current) => insertImageMarkers(current, saved.map((image) => image.label), start, end))
  }, [text, deleteClipboardImage, replaceDraftImages])

  const flushBuffers = useCallback(() => {
    flushTimerRef.current = null
    const sid = sidRef.current
    if (!sid) return
    const textDelta = textBufferRef.current
    const reasoningDelta = reasoningBufferRef.current
    const textDone = textDoneRef.current
    const reasoningDone = reasoningDoneRef.current
    const activityDelta = activityBufferRef.current
    const hasActivity = activityDelta.reads > 0 || activityDelta.searches > 0 || activityDelta.fetches > 0 || activityDelta.other > 0
    if (!textDelta && !reasoningDelta && !textDone && !reasoningDone && !hasActivity) return

    textBufferRef.current = ''
    reasoningBufferRef.current = ''
    textDoneRef.current = false
    reasoningDoneRef.current = false
    activityBufferRef.current = { reads: 0, searches: 0, fetches: 0, other: 0 }

    setMsgs((prev) => upsert(prev, sid, (m) => ({
      ...m,
      streamText: textDelta ? (m.streamText ?? '') + textDelta : m.streamText,
      streaming: textDone ? false : m.streaming,
      reasoning: reasoningDelta ? (m.reasoning ?? '') + reasoningDelta : m.reasoning,
      reasoningDone: reasoningDone ? true : m.reasoningDone,
      activity: hasActivity ? addActivity(m.activity, activityDelta) : m.activity,
    })))
  }, [])

  const scheduleFlush = useCallback(() => {
    if (flushTimerRef.current !== null) return
    flushTimerRef.current = window.setTimeout(flushBuffers, 33)
  }, [flushBuffers])

  // 顺着 phase 切换更新 UI 状态。
  const onPhase = useCallback((e: PhaseEvent) => {
    const phase = normalizePhase(e.phase)
    if (!phase) return
    setMsgs((prev) => upsert(prev, sidRef.current, (m) => ({ ...m, phase })))
  }, [])

  const onDelta = useCallback((e: { id: number; delta: string; done: boolean; reset?: boolean }) => {
    if (!sidRef.current) return
    const sid = sidRef.current
    if (responseTextRef.current.sid !== sid) responseTextRef.current = { sid, length: 0 }
    if (e.reset) {
      const pending = Math.min(textBufferRef.current.length, responseTextRef.current.length)
      const rendered = responseTextRef.current.length - pending
      textBufferRef.current = textBufferRef.current.slice(0, textBufferRef.current.length - pending)
      responseTextRef.current.length = 0
      streamBreakPendingRef.current = false
      setMsgs((prev) => upsert(prev, sid, (m) => {
        const streamText = (m.streamText ?? '').slice(0, Math.max(0, (m.streamText ?? '').length - rendered))
        hasStreamTextRef.current = Boolean(streamText.trim() || textBufferRef.current.trim())
        return { ...m, streamText }
      }))
      return
    }
    responseTextRef.current.length += e.delta.length
    textBufferRef.current += e.delta
    if (e.delta.trim()) {
      hasStreamTextRef.current = true
      streamBreakPendingRef.current = false
    }
    if (e.done) textDoneRef.current = true
    scheduleFlush()
  }, [scheduleFlush])

  const onReasoning = useCallback((e: { delta: string; done: boolean }) => {
    if (!sidRef.current) return
    reasoningBufferRef.current += e.delta
    if (e.done) reasoningDoneRef.current = true
    scheduleFlush()
  }, [scheduleFlush])

  const onToolStart = useCallback((e: ToolStartPayload) => {
    const sid = sidRef.current
    if (!sid || !e.id) return
    if (!e.subAgentId) responseTextRef.current.length = 0
    if (interactiveTool(e.toolName)) return
    if (!e.subAgentId) markToolBoundary(textBufferRef, hasStreamTextRef, streamBreakPendingRef)
    if (compactTool(e.toolName) && !e.blocked) {
      activityBufferRef.current = addActivity(activityBufferRef.current, activityForTool(e.toolName))
      scheduleFlush()
      return
    }
    const step: ToolStep = {
      id: e.id,
      subAgentId: e.subAgentId,
      toolName: e.toolName,
      args: e.args,
      preview: e.preview,
      status: e.blocked ? 'blocked' : 'running',
      output: e.reason,
      isError: !!e.blocked,
      collapsed: false,
    }
    setMsgs((prev) => upsert(prev, sid, (m) => ({
      ...m,
      steps: [...(m.steps ?? []), step],
    })))
  }, [])

  const onToolPreview = useCallback((e: ToolPreviewPayload) => {
    const sid = sidRef.current
    if (!sid || !e.id) return
    if (interactiveTool(e.toolName)) return
    if (compactTool(e.toolName)) return
    setMsgs((prev) => upsert(prev, sid, (m) => {
      const steps = [...(m.steps ?? [])]
      for (let i = steps.length - 1; i >= 0; i--) {
        if (sameCall(steps[i], e) && steps[i].status === 'running') {
          steps[i] = { ...steps[i], preview: e.preview }
          return { ...m, steps }
        }
      }
      return m
    }))
  }, [])

  const onToolDone = useCallback((e: ToolDonePayload) => {
    const sid = sidRef.current
    if (!sid || !e.id) return
    if (interactiveTool(e.toolName)) return
    setMsgs((prev) => upsert(prev, sid, (m) => {
      const steps = [...(m.steps ?? [])]
      const idx = steps.findIndex((s) => sameCall(s, e) && !terminalStep(s))
      if (idx === -1 && compactTool(e.toolName) && !e.isError) return m
      if (idx === -1 && compactTool(e.toolName) && e.isError) {
        return {
          ...m,
          steps: [...steps, {
            id: e.id,
            subAgentId: e.subAgentId,
            toolName: e.toolName,
            args: e.args,
            output: e.output,
            status: 'error',
            isError: true,
            collapsed: false,
          }],
        }
      }
      if (idx === -1) return m
      const target = steps[idx]
      const isPersistent = persistentTool(e.toolName)
      const isEdit = e.toolName === 'edit'
      let output = e.output
      let preview = target.preview

      if (isEdit) {
        // 与 TUI finishToolBlock 一致：edit 成功时用最终输出替换运行时 preview，
        // 保证 relocated/rebased edits 展示准确提交 diff。
        if (e.isError || !isUnifiedDiffContent(output)) {
          preview = undefined
        } else {
          preview = output
          output = ''
        }
      } else if (!isPersistent && !e.isError) {
        // 非持久化工具在成功后丢弃中间 preview/output，与 session view 的持久工具集合一致。
        output = ''
        preview = undefined
      }

      steps[idx] = {
        ...target,
        args: e.args || target.args,
        output,
        preview,
        isError: e.isError,
        fileChanged: e.fileChanged,
        status: e.isError ? 'error' : 'done',
        // edit/shell 默认保持展开，write/diff 默认收起，与 ActivityRow 原本地状态一致。
        collapsed: !(e.toolName === 'edit' || e.toolName === 'shell'),
      }
      return {
        ...m,
        steps,
        // image_gen 完成时立刻把图片路径注入 msg.images，不依赖 session 重新加载。
        images: e.toolName === 'image_gen' && !e.isError
          ? mergeImageRefs(m.images, parseImageOutput(e.output))
          : m.images,
      }
    }))
  }, [])

  const onSubAgentStart = useCallback((e: { id: string; profile: string; colorIdx: number }) => {
    const sid = sidRef.current
    if (!sid) return
    setMsgs((prev) => upsert(prev, sid, (m) => ({
      ...m,
      subagents: [...(m.subagents ?? []), e as SubAgent],
    })))
  }, [])

  const onSubAgentEnd = useCallback((e: { id: string }) => {
    const sid = sidRef.current
    if (!sid) return
    setMsgs((prev) => upsert(prev, sid, (m) => ({
      ...m,
      subagents: (m.subagents ?? []).filter((s) => s.id !== e.id),
    })))
  }, [])

  const onTodos = useCallback((e: { items: TodoItem[] }) => {
    const sid = sidRef.current
    if (!sid) return
    setMsgs((prev) => upsert(prev, sid, (m) => ({ ...m, todos: e.items ?? [] })))
  }, [])

  const onMetrics = useCallback((e: MetricsPayload) => {
    const sid = sidRef.current
    if (!sid) return
    setMsgs((prev) => upsert(prev, sid, (m) => ({
      ...m,
      tokens: { prompt: e.prompt, completion: e.completion },
      elapsedMs: e.elapsedMs,
      compactCount: e.compactCount,
    })))
  }, [])

  const onDone = useCallback((e: DoneEvent) => {
    const notice: Msg | undefined = e.evidence_incomplete
      ? { id: genId(), role: 'system', text: '本次运行的记录不完整，部分操作无法核验。', streaming: false }
      : undefined
    if (abortedRef.current && notice) setMsgs(prev => [...prev, notice])
    if (abortedRef.current) return
    flushBuffers()
    // A run error is unrelated to an in-flight compaction: settle with the
    // fixed note so the card never shows a foreign error (the run's own
    // failure is displayed separately below).
    const sid = sidRef.current
    const failure: Msg | undefined = e.error
      ? { id: genId(), role: 'assistant', text: 'Error: ' + e.error, streaming: false }
      : undefined
    if (e.error) setError(e.error)
    const pending = pendingSubmissionRef.current
    const rejected = pending && pending.id === e.rejectedSubmission ? pending : null
    const rejectedTurn = rejected ? optimisticTurnRef.current : null
    if (rejected) {
      optimisticTurnRef.current = null
      settlePendingSubmission(true, true)
    }
    const finalText = (e.output ?? '').trim()
    const safeText = isSystemOutput(finalText) ? '' : finalText
    setMsgs((prev) => {
      const visible = rejected ? prev.filter(message => message.id !== rejected.id &&
        (!rejectedTurn || rejectedTurn.replySettled || message.id !== rejectedTurn.sid)) : prev
      const next = visible.map((message): Msg => {
        const m = settleCompaction(message, '压缩已结束，未收到完成详情')
        if (m.id !== sid) return m
        const finalSteps = (m.steps ?? []).filter((s) => s.isError || persistentTool(s.toolName))
        const plainMessage = !e.error && finalSteps.length === 0 && !m.images?.length
        return {
          ...m,
          text: safeText || (m.text && !isSystemOutput(m.text) ? m.text : m.streamText && !isSystemOutput(m.streamText ?? '') ? m.streamText : ''),
          streamText: '',
          streaming: false,
          phase: plainMessage ? undefined : 'ready',
          runFailed: !!e.error,
          tokens: plainMessage ? undefined : m.tokens,
          steps: plainMessage ? undefined : finalSteps,
          reasoning: plainMessage ? undefined : '',
          reasoningDone: plainMessage ? undefined : true,
          todos: plainMessage ? undefined : [],
          subagents: plainMessage ? undefined : [],
          activity: undefined,
        }
      })
      if (failure) next.push(failure)
      if (notice) next.push(notice)
      return next
    })
    // Until acceptance, this local user turn belongs to the pending RPC, not
    // to whichever older run just emitted Done. Its assistant placeholder may
    // now contain that older reply; retain it when replacing the local turn.
    // Control commands may finish without an InputAccepted event.
    const optimistic = optimisticTurnRef.current?.awaitsAdmission ? optimisticTurnRef.current : null
    if (!optimistic) optimisticTurnRef.current = null
    if (optimistic?.sid === sid) optimistic.replySettled = true
    sidRef.current = null
    userSidRef.current = null
    const submission = submissionRef.current
    sendingRef.current = !!submission?.pending && (!!optimistic || submission.sid !== sid)
    if (!optimistic && (!submission || submission.sid === sid || !submission.pending)) {
      submissionRef.current = null
      settlePendingSubmission(true)
    }
  }, [flushBuffers, settlePendingSubmission])

  // A goal continuation starts without a local draft or an input-accepted event.
  const beginExternalTurn = useCallback((e?: InputAcceptedEvent) => {
    const replacesLocal = !e || e?.source?.kind === 'gui' || e?.source?.kind === 'gui_queue' || e?.source?.kind === 'task_completion'
    const optimistic = replacesLocal ? optimisticTurnRef.current : null
    if (replacesLocal) optimisticTurnRef.current = null
    // Replace unaccepted local placeholders with the admitted turn. This also
    // removes them when an automatic review runs before the queued local input.
    if (optimistic) {
      setMsgs(prev => prev.filter(message => message.id !== optimistic.userSid && (optimistic.replySettled || message.id !== optimistic.sid)))
    }
    const sid = genId()
    if (e?.source?.kind === 'gui' || e?.source?.kind === 'gui_queue') {
      if (submissionRef.current) submissionRef.current.sid = sid
      const pending = pendingSubmissionRef.current
      for (const image of e.images ?? []) pending?.acceptedImagePaths.add(image.path)
    }
    sidRef.current = sid
    userSidRef.current = null
    abortedRef.current = false
    setBusy(true)
    textBufferRef.current = ''
    reasoningBufferRef.current = ''
    responseTextRef.current = { sid, length: 0 }
    hasStreamTextRef.current = false
    streamBreakPendingRef.current = false
    textDoneRef.current = false
    reasoningDoneRef.current = false
    setMsgs(prev => [...prev, ...(e?.queued || e?.source?.kind === 'gui_queue' ? [{ id: genId(), role: 'user' as const, text: e?.content ?? '', streaming: false }] : []), emptyRunMsg(sid)])
  }, [])

  const onStatus = useCallback((e: StatusEvent) => {
    runtimeBusyRef.current = e.status !== 'idle'
    if (e.status === 'running' && e.source === 'goal_continuation' &&
        (!abortedRef.current || !cancellationRef.current || cancellationRef.current.terminal)) {
      beginExternalTurn()
      return
    }
    if (abortedRef.current) {
      if (e.status === 'idle') {
        if (cancellationRef.current) cancellationRef.current.terminal = true
        finishCancellation()
      }
      return
    }
    setBusy(e.status !== 'idle')
  }, [beginExternalTurn, finishCancellation])

  const onInputAccepted = useCallback((e: InputAcceptedEvent) => {
    runtimeBusyRef.current = true
    if (e.queued || e.source?.kind === 'task_completion' || e.source?.kind === 'gui_queue') {
      beginExternalTurn(e)
      return
    }

	if (e.source?.kind !== 'gui') return
    optimisticTurnRef.current = null
	const pending = pendingSubmissionRef.current
	if (!pending) return
	for (const image of e.images ?? []) pending.acceptedImagePaths.add(image.path)
  }, [beginExternalTurn])

  // onSystem 处理命令输出（/devices、/config 等）：作为独立 system 消息展示。
  // 手动 /compact 的统计已由 CompactionDetails 卡片渲染，命令的文本回显
  // 会重复显示同一结果，此处沿用 TUI 的去重守卫跳过。
  const onSystem = useCallback((e: { content: string }) => {
    const content = (e.content ?? '').trim()
    if (!content) return
    setMsgs((prev) => {
      if (hasSettledManualCompaction(prev) && isCompactionEcho(content)) return prev
      return [
        ...prev,
        { id: genId(), role: 'system' as const, text: content, streaming: false },
      ]
    })
  }, [])

  useWailsEvents({
    onCompaction: (e: CompactionEvent) => {
      if (abortedRef.current) return
      const sid = sidRef.current
      setMsgs((prev) => {
        const index = prev.findIndex((m) => m.compaction?.id === e.id)
        const old = index < 0 ? undefined : prev[index].compaction
        if (old && (old.status === 'completed' || old.status === 'failed')) return prev
        const compaction = { ...e, summary: e.status === 'delta' ? (old?.summary ?? '') + (e.delta ?? '') : (e.summary ?? old?.summary ?? '') }
        const msg: Msg = { id: `compaction-${e.id}`, role: 'system', text: '', streaming: false, compaction }
        if (index < 0) {
          const runIndex = prev.findIndex((m) => m.id === sid)
          if (runIndex >= 0) return [...prev.slice(0, runIndex), msg, ...prev.slice(runIndex)]
          return [...prev, msg]
        }
        return prev.map((m, i) => i === index ? msg : m)
      })
    },
    onDelta,
    onReasoning,
    onPhase,
    onToolStart,
    onToolPreview,
    onToolDone,
    onSubAgentStart,
    onSubAgentEnd,
    onTodos,
    onMetrics,
    onDone,
    onStatus,
    onSystem,
	onInputAccepted,
  })

  const send = useCallback((input?: string, sessionID = '') => {
	const t = trimUserInput(input ?? text)
    if (!t || busy || sendingRef.current) return
	const sendImages = input === undefined ? draftImagesRef.current : []
	const draftText = text
	const draftImages = draftImagesRef.current
	const draftGeneration = draftGenerationRef.current
	const userSid = genId()
	pendingSubmissionRef.current = {
	  id: userSid,
	  draftText: draftText || t,
	  draftImages,
	  draftGeneration,
	  acceptedImagePaths: new Set<string>(),
	}

    resetBuffers(textBufferRef, reasoningBufferRef, textDoneRef, reasoningDoneRef, activityBufferRef, hasStreamTextRef, streamBreakPendingRef, flushTimerRef)
    sendingRef.current = true
    abortedRef.current = false
	setBusy(true)
    setError(null)
    userSidRef.current = userSid
    setMsgs((prev) => [...prev, { id: userSid, role: 'user' as const, text: t, streaming: false }])
    setTextState('')
    replaceDraftImages([])
	nextImageIDRef.current = 0
    const sid = genId()
    sidRef.current = sid
    const optimisticTurn = { userSid, sid, awaitsAdmission: !isSlashCommandInput(t), replySettled: false }
    optimisticTurnRef.current = optimisticTurn
    setMsgs((prev) => [...prev, emptyRunMsg(sid)])

    const submission = { sid, pending: true }
    submissionRef.current = submission
    const startup = safeSendMessage(t, sendImages, sessionID, userSid)
    startupRef.current = startup
    void startup.then(() => {
      submission.pending = false
      if (submissionRef.current === submission) {
        submissionRef.current = null
        sendingRef.current = false
        // Image acceptance/ownership settles with the admitted turn. RPC
        // acknowledgment alone does not prove that every attachment was used.
        if (sidRef.current === null && !optimisticTurnRef.current) settlePendingSubmission(true)
      }
    }, (err: unknown) => {
      if (submissionRef.current !== submission) return
      submissionRef.current = null
      const ownsReply = sidRef.current === sid
      const optimistic = optimisticTurnRef.current
      const retainsOlderReply = optimisticTurn.replySettled
      if (optimistic?.sid === sid) optimisticTurnRef.current = null
      const errStr = String(err)
      setError(errStr)
      if (draftGeneration !== draftGenerationRef.current) {
        for (const image of draftImages) deleteClipboardImage(image.path)
      } else {
        setTextState((current) => current === '' ? (draftText || t) : current)
        if (draftImagesRef.current.length === 0) replaceDraftImages(draftImages)
      }
      pendingSubmissionRef.current = null
      setMsgs((prev) => [
        ...prev.filter((message) => message.id !== userSid && (retainsOlderReply || message.id !== sid)),
        { id: genId(), role: 'assistant' as const, text: 'Error: ' + errStr, streaming: false },
      ])
      // Leave an admitted automatic review's buffers and busy state intact.
      if (ownsReply || sidRef.current === null) {
        setBusy(false)
        sidRef.current = null
        userSidRef.current = null
        sendingRef.current = false
      }
    })
	}, [text, busy, replaceDraftImages, deleteClipboardImage, settlePendingSubmission])

  const stop = useCallback(() => {
    submissionRef.current = null
    optimisticTurnRef.current = null
	settlePendingSubmission(true)
	draftGenerationRef.current += 1
    abortedRef.current = true
    flushBuffers()
    setMsgs((prev) => settleCompactions(prev, '已取消，未收到压缩完成确认'))
    setStopping(true)
    const startup = startupRef.current
    const cancellation = { terminal: cancellationRef.current?.terminal ?? false, acknowledged: false }
    cancellationRef.current = cancellation
    const stillCancelling = () => cancellationRef.current === cancellation
    // StartRun and CancelRun are separate RPCs. Await startup so cancellation
    // cannot overtake it; a failed startup has no terminal event to wait for.
    void (async () => {
      try { await startup } catch (err) {
        if (stillCancelling()) {
          cancellationRef.current = null
          sendingRef.current = false
          setBusy(false)
          setStopping(false)
          setError('发送未启动：' + String(err))
        }
        return
      }
      if (!stillCancelling()) return
      try {
        await safeAbort()
        if (!stillCancelling()) return
        cancellation.acknowledged = true
        finishCancellation()
      } catch (err) {
        if (!stillCancelling()) return
        setStopping(false)
        setError('停止失败，请重试：' + String(err))
      }
    })()
    const sid = sidRef.current
    const userSid = userSidRef.current
    if (sid || userSid) {
      setMsgs((prev) => prev.filter((m) => m.id !== sid && m.id !== userSid))
    }
    sidRef.current = null
    userSidRef.current = null
    // Wait for both terminal idle and acknowledgment of the untargeted Abort
    // before allowing a new run to start.
    sendingRef.current = true
    setBusy(true)
  }, [flushBuffers, settlePendingSubmission, finishCancellation])

  const toggleStep = useCallback<ToggleToolStep>((messageId, selected) => {
    setMsgs((prev) => upsert(prev, messageId, (m) => {
      if (!m.steps) return m
      const index = m.steps.indexOf(selected)
      if (index === -1) return m
      const steps = [...m.steps]
      steps[index] = { ...steps[index], collapsed: !steps[index].collapsed }
      return { ...m, steps }
    }))
  }, [])

  const setMessages = useCallback((next: Msg[]) => {
    submissionRef.current = null
    optimisticTurnRef.current = null
    startupRef.current = null
	settlePendingSubmission(false)
	draftGenerationRef.current += 1
    resetBuffers(textBufferRef, reasoningBufferRef, textDoneRef, reasoningDoneRef, activityBufferRef, hasStreamTextRef, streamBreakPendingRef, flushTimerRef)
    setMsgs(next)
    const discarded = draftImagesRef.current
    replaceDraftImages([])
    for (const image of discarded) deleteClipboardImage(image.path)
    setTextState('')
    nextImageIDRef.current = 0
    setError(null)
    // Replacing the displayed session must not release an in-flight Abort.
    // Its acknowledgment still needs to settle the cancellation barrier.
    if (!cancellationRef.current) {
      // Discard the previous session's optimistic send, even when the
      // runtime rejected it before it could emit a status event.
      setBusy(runtimeBusyRef.current)
      setStopping(false)
      sendingRef.current = false
      abortedRef.current = false
    }
    sidRef.current = null
    userSidRef.current = null
	}, [deleteClipboardImage, replaceDraftImages, settlePendingSubmission])

  const clearMessages = useCallback(() => setMessages([]), [setMessages])

  return { msgs, text, setText, busy, stopping, error, send, stop, toggleStep, setMessages, clearMessages, imageAttachments, pasteImages }
}

// Runtime phases may carry tool details, e.g. "Running shell". Keep the UI
// state finite; tool names and arguments are rendered by the tool steps.
function normalizePhase(value: unknown): AgentPhase | null {
  if (typeof value !== 'string') return null
  const phase = value.trim().toLowerCase().split(/\s+/, 1)[0]
  switch (phase) {
    case 'ready':
    case 'waiting':
    case 'thinking':
    case 'reasoning':
    case 'running':
      return phase
    default:
      return null
  }
}

function fileDataURL(file: File): Promise<string> {
	if (file.size > 20 * 1024 * 1024) return Promise.reject(new Error('剪贴板图片超过 20 MiB 限制'))
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onerror = () => reject(reader.error ?? new Error('读取剪贴板图片失败'))
    reader.onload = () => typeof reader.result === 'string' ? resolve(reader.result) : reject(new Error('剪贴板图片格式无效'))
    reader.readAsDataURL(file)
  })
}

function insertImageMarkers(text: string, markers: string[], start: number, end: number): string {
  const safeStart = Math.max(0, Math.min(start, text.length))
  const safeEnd = Math.max(safeStart, Math.min(end, text.length))
  const before = text.slice(0, safeStart)
  const after = text.slice(safeEnd)
  const prefix = before && !/\s$/.test(before) ? ' ' : ''
  const suffix = after && !/^\s/.test(after) ? ' ' : ''
  return before + prefix + markers.join(' ') + suffix + after
}

function settleCompactions(msgs: Msg[], error: string): Msg[] {
  return msgs.map((m) => settleCompaction(m, error))
}

function settleCompaction(m: Msg, error: string): Msg {
  return m.compaction && (m.compaction.status === 'started' || m.compaction.status === 'delta')
    ? { ...m, compaction: { ...m.compaction, status: 'failed', error } } : m
}

// A finished manual compaction already rendered its result card; the command
// layer's plain-text echo of the same result would duplicate it.
function hasSettledManualCompaction(msgs: Msg[]): boolean {
  return msgs.some((m) => m.compaction?.trigger === 'manual' && m.compaction.status !== 'started' && m.compaction.status !== 'delta')
}

function isCompactionEcho(content: string): boolean {
  return content.startsWith('Compacted:') || content.startsWith('Summary updated:') || content.startsWith('Compaction failed:')
}

function upsert(prev: Msg[], sid: string | null, mutate: (m: Msg) => Msg): Msg[] {
  if (!sid) return prev
  const i = prev.findIndex((m) => m.id === sid)
  if (i === -1) return prev
  const updated = mutate(prev[i])
  if (updated === prev[i]) return prev
  const next = [...prev]
  next[i] = updated
  return next
}

function markToolBoundary(
  textBufferRef: MutableRefObject<string>,
  hasStreamTextRef: MutableRefObject<boolean>,
  streamBreakPendingRef: MutableRefObject<boolean>,
): void {
  if (!hasStreamTextRef.current || streamBreakPendingRef.current) return
  if (textBufferRef.current.endsWith('\n')) {
    streamBreakPendingRef.current = true
    return
  }
  textBufferRef.current = textBufferRef.current.replace(/\s*$/, '') + '\n'
  streamBreakPendingRef.current = true
}

function interactiveTool(name: string): boolean {
  return name === 'todo_create' || name === 'todo_update' || name === 'todo_write' || name === 'question'
}

function compactTool(name: string): boolean {
  return name === 'read' || name === 'tsread' || name === 'list' || name === 'grep' || name === 'glob' || name === 'searchfiles' || name === 'webfetch' || name === 'fetch'
}

function activityForTool(toolName: string): NonNullable<Msg['activity']> {
  if (toolName === 'read' || toolName === 'tsread') {
    return { reads: 1, searches: 0, fetches: 0, other: 0 }
  }
  if (toolName === 'grep' || toolName === 'glob' || toolName === 'searchfiles' || toolName === 'list') {
    return { reads: 0, searches: 1, fetches: 0, other: 0 }
  }
  if (toolName === 'webfetch' || toolName === 'fetch') {
    return { reads: 0, searches: 0, fetches: 1, other: 0 }
  }
  return { reads: 0, searches: 0, fetches: 0, other: 1 }
}

function addActivity(current: Msg['activity'] | undefined, delta: NonNullable<Msg['activity']>): NonNullable<Msg['activity']> {
  const base = current ?? { reads: 0, searches: 0, fetches: 0, other: 0 }
  return {
    reads: base.reads + delta.reads,
    searches: base.searches + delta.searches,
    fetches: base.fetches + delta.fetches,
    other: base.other + delta.other,
  }
}

function resetBuffers(
  textBufferRef: MutableRefObject<string>,
  reasoningBufferRef: MutableRefObject<string>,
  textDoneRef: MutableRefObject<boolean>,
  reasoningDoneRef: MutableRefObject<boolean>,
  activityBufferRef: MutableRefObject<NonNullable<Msg['activity']>>,
  hasStreamTextRef: MutableRefObject<boolean>,
  streamBreakPendingRef: MutableRefObject<boolean>,
  flushTimerRef: MutableRefObject<number | null>,
): void {
  textBufferRef.current = ''
  reasoningBufferRef.current = ''
  textDoneRef.current = false
  reasoningDoneRef.current = false
  activityBufferRef.current = { reads: 0, searches: 0, fetches: 0, other: 0 }
  hasStreamTextRef.current = false
  streamBreakPendingRef.current = false
  if (flushTimerRef.current !== null) {
    clearTimeout(flushTimerRef.current)
    flushTimerRef.current = null
  }
}

/** isSystemOutput 检测文本是否为系统内部消息，与后端 isSystemMessage 保持一致。 */
function isSystemOutput(text: string): boolean {
  const t = text.trim()
  return t.startsWith('[System]') || t.startsWith('[Agent stopped:')
}

function sameCall(a: ToolCallRef, b: ToolCallRef): boolean {
  return a.id === b.id && (a.subAgentId ?? '') === (b.subAgentId ?? '')
}

function terminalStep(s: ToolStep): boolean {
  return s.status === 'done' || s.status === 'error' || s.status === 'blocked'
}

// reImagePath matches image_gen output lines like "  => /abs/path/nekocode_img_xxx.jpg" or "  /path/img.png".
const RE_IMAGE_PATH = /^\s*(?:=>\s+)?((?:\/|[a-z]:[\\/]|\\\\).+\.(?:png|jpg|jpeg|gif|webp))\s*$/i

function parseImageOutput(output: string): UIImageRef[] {
  if (!output) return []
  const seen = new Set<string>()
  const refs: UIImageRef[] = []
  for (const line of output.split(/\r?\n/)) {
    const match = line.match(RE_IMAGE_PATH)
    if (!match) continue
    const p = match[1]
    if (seen.has(p)) continue
    seen.add(p)
    refs.push({ path: p, width: 0, height: 0 })
  }
  return refs
}

function mergeImageRefs(existing: UIImageRef[] | undefined, incoming: UIImageRef[]): UIImageRef[] {
  if (!incoming.length) return existing ?? []
  const seen = new Set((existing ?? []).map((i) => i.path))
  const merged = [...(existing ?? [])]
  for (const ref of incoming) {
    if (!seen.has(ref.path)) {
      seen.add(ref.path)
      merged.push(ref)
    }
  }
  return merged
}
