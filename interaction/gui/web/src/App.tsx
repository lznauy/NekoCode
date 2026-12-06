import { isHooksBrowserInput, isSlashCommandInput, trimUserInput } from './lib/commandInput'
import { useCallback, useEffect, useRef, useState } from 'react'
import { SessionSidebar } from './components/session'
import { TopBar } from './components/layout/TopBar'
import { MessageList } from './components/chat/MessageList'
import { EmptyState } from './components/chat/EmptyState'
import { BackgroundTasks } from './components/tasks/BackgroundTasks'
import { TaskLibrary } from './components/tasks/TaskLibrary'
import { InputBar } from './components/chat/InputBar'
import { ContextPanel } from './components/chat/ContextPanel'
import ConfirmDialog from './components/prompts/ConfirmDialog'
import type { ConfirmEntry } from './components/prompts/ConfirmDialog'
import QuestionDialog from './components/prompts/QuestionDialog'
import type { QuestionEntry } from './components/prompts/QuestionDialog'
import { ConfigPanel } from './components/settings/ConfigPanel'
import type { ConfigTab } from './components/settings/ConfigPanel'
import { SkillPanel } from './components/settings/SkillPanel'
import { useChat } from './hooks/useChat'
import { useModelInfo } from './hooks/useModelInfo'
import { useAutoScroll } from './hooks/useAutoScroll'
import { useTextareaResize } from './hooks/useTextareaResize'
import { mapDisplayMessage, shouldHydrateEmptySession, shouldReloadSessionMessages, useSessions } from './hooks/useSessions'
import type { SessionChangeEvent } from './hooks/useSessions'
import { useTheme } from './hooks/useTheme'
import {
  safeClearSelectedSkill,
  safeInteractionMode,
  safeSetInteractionMode,
	safeCommandMenu,
  safeEventsOn,
  safeGetConfig,
  safeQuit,
  safeSelectSkill,
  safeSkillManagementView,
  safeSwitchModel,
} from './lib/wails'
import type { GUICommandMenu, GUIInteractionMode } from './lib/wails'
import type { ConfirmEvent, DoneEvent, Msg, QuestionEvent } from './types/events'
import type { ModelConfig } from './types/config'
import type { SkillView } from './types/skills'

type RuntimePrompt = { kind: 'confirm'; entry: ConfirmEntry } | { kind: 'question'; entry: QuestionEntry }

export default function App() {
  const { msgs, text, setText, busy, stopping, error: chatError, send, stop, toggleStep, setMessages, clearMessages, imageAttachments, pasteImages } = useChat()
  const [modelRefreshKey, setModelRefreshKey] = useState(0)
  const model = useModelInfo(modelRefreshKey)
  const { containerRef, follow } = useAutoScroll([msgs])
  const { taRef, resize } = useTextareaResize()

  const { theme, toggle: toggleTheme } = useTheme()

  // 确认弹窗
  const [prompts, setPrompts] = useState<RuntimePrompt[]>([])
  const confirmEntry = prompts[0]?.kind === 'confirm' ? prompts[0].entry : null
  const questionEntry = prompts[0]?.kind === 'question' ? prompts[0].entry : null
  const [configOpen, setConfigOpen] = useState(false)
  const [configInitialTab, setConfigInitialTab] = useState<ConfigTab>('overview')
  const [skillsOpen, setSkillsOpen] = useState(false)
  const [models, setModels] = useState<ModelConfig[]>([])
  const [skills, setSkills] = useState<SkillView[]>([])
  const [selectedSkill, setSelectedSkill] = useState('')
  const [skillChanging, setSkillChanging] = useState(false)
  const [controlError, setControlError] = useState('')
  const [controlsReadError, setControlsReadError] = useState('')
  const controlsRequest = useRef(0)
  const [interactionMode, setInteractionMode] = useState<GUIInteractionMode | null>(null)
  const [modeChanging, setModeChanging] = useState(false)
  const [activeMode, setActiveMode] = useState('')
  const [hydratedSession, setHydratedSession] = useState<string | null>(null)
  const sessionActionRef = useRef(0)
  const applySessionChange = useCallback((change: SessionChangeEvent) => {
    sessionActionRef.current++
    setHydratedSession(change.id || null)
    if (!shouldReloadSessionMessages(change)) return
    setSelectedSkill('')
    setMessages((change.messages ?? []).map(mapDisplayMessage))
    follow()
  }, [setMessages, follow])
  const {
    sessions, currentId, loading: sessionsLoading, selecting: sessionSelecting,
    error: sessionError, createSession, switchSession, deleteSession, refresh: refreshSessions,
  } = useSessions(applySessionChange)
  const [contextOpen, setContextOpen] = useState(false)
  const [sessionChanges, setSessionChanges] = useState(0)
  const needsHistory = !msgs.length && shouldHydrateEmptySession(currentId, hydratedSession)
  const controlsLocked = skillChanging || modeChanging || sessionChanges > 0 || sessionSelecting || needsHistory ||
    (sessionsLoading && !currentId)
  const [commandMenu, setCommandMenu] = useState<{
    menu: GUICommandMenu
    input: string
    sessionID: string | null
  } | null>(null)
  const activeCommandMenu = !busy && !controlsLocked && !(imageAttachments.length && commandMenu?.menu.browse_root) && commandMenu?.input === trimUserInput(text) &&
    commandMenu.sessionID === currentId ? commandMenu.menu : null

  const withSessionChange = useCallback(async <T,>(action: () => Promise<T>) => {
    setSessionChanges(count => count + 1)
    try {
      return await action()
    } finally {
      setSessionChanges(count => count - 1)
    }
  }, [])

  useEffect(() => {
    if (modeChanging) return
    let current = true
    void safeInteractionMode().then(state => { if (current) setInteractionMode(state) })
      .catch(err => { if (current) setControlError('读取模式失败：' + String(err)) })
    return () => { current = false }
  }, [currentId, modelRefreshKey, busy, modeChanging])

  useEffect(() => safeEventsOn('mode:changed', () => setModelRefreshKey(key => key + 1)), [])

  useEffect(() => safeEventsOn('agent:input_accepted', (payload: unknown) => {
    const p = payload as {interaction_mode?: {id?: string}; content?: string}
    const id = p.interaction_mode?.id
    if (id) setActiveMode(id + (/^\s*\/plan\s+\S/i.test(p.content ?? '') ? '*' : ''))
  }), [])

  useEffect(() => { if (!busy) setActiveMode('') }, [busy])

  const switchInteractionMode = useCallback(async (id: string) => {
    if (busy || modeChanging) return
    const sessionAction = sessionActionRef.current
    setModeChanging(true)
    setControlError('')
    try {
      const state = await safeSetInteractionMode(id, currentId ?? '')
      if (sessionAction === sessionActionRef.current) setInteractionMode(state)
    } catch (err) {
      if (sessionAction === sessionActionRef.current) setControlError('切换模式失败：' + String(err))
    } finally { setModeChanging(false) }
  }, [busy, modeChanging, currentId])


  useEffect(() => {
    const input = trimUserInput(text)
    setCommandMenu(null)
    if (busy || controlsLocked || (!isSlashCommandInput(input) && !input.startsWith('$'))) return
    let current = true
    const load = async () => {
      let menu = await safeCommandMenu(input, currentId ?? '')
      if (!current) return
      if (!menu && !/\p{White_Space}/u.test(input)) {
        const root = await safeCommandMenu(input.startsWith('$') ? '$' : '/', currentId ?? '')
        if (!current) return
        if (root) menu = {...root, items: root.items.filter(item => item.value.startsWith(input))}
      }
      if (menu) setCommandMenu({menu, input, sessionID: currentId})
    }
    void load().catch((err: unknown) => {
      if (current) setControlError('读取命令菜单失败：' + String(err))
    })
    return () => { current = false }
  }, [busy, controlsLocked, currentId, text])

  const refreshControls = useCallback(async () => {
    const version = ++controlsRequest.current
    const [cfg, skillSnapshot] = await Promise.allSettled([safeGetConfig(), safeSkillManagementView()])
    if (version !== controlsRequest.current) return
    const errors: string[] = []
    if (cfg.status === 'fulfilled') setModels(cfg.value?.models ?? [])
    else errors.push('读取模型列表失败：' + String(cfg.reason))
    if (skillSnapshot.status === 'fulfilled') setSkills(skillSnapshot.value?.skills ?? [])
    else errors.push('读取技能列表失败：' + String(skillSnapshot.reason))
    setControlsReadError(errors.join('；'))
  }, [])

  useEffect(() => {
    void refreshControls()
    return () => { controlsRequest.current++ }
  }, [refreshControls])

  const switchModel = useCallback(async (name: string) => {
    setControlError('')
    try {
      await safeSwitchModel(name)
      setModelRefreshKey(key => key + 1)
    } catch (err) { setControlError('切换模型失败：' + String(err)) }
  }, [])

  const changeSkill = useCallback(async (name: string) => {
    if (busy || controlsLocked) return
    const sessionAction = sessionActionRef.current
    setSkillChanging(true)
    setControlError('')
    try {
      if (name) await safeSelectSkill(name, currentId ?? '')
      else await safeClearSelectedSkill(currentId ?? '')
      if (sessionAction !== sessionActionRef.current) return
      setSelectedSkill(name)
      void refreshControls()
    } catch (err) {
      if (sessionAction === sessionActionRef.current) {
        setControlError((name ? '选择技能失败：' : '清除技能失败：') + String(err))
      }
    } finally {
      setSkillChanging(false)
    }
  }, [busy, controlsLocked, refreshControls, currentId])

  const handleTextChange = useCallback(
    (value: string) => {
      setText(value)
      requestAnimationFrame(resize)
    },
    [setText, resize],
  )

  const handleSend = useCallback(() => {
    if (controlsLocked || (!imageAttachments.length && isHooksBrowserInput(text))) return
    setControlError('')
    send(undefined, currentId ?? '')
    follow()
    requestAnimationFrame(() => {
      if (taRef.current) {
        taRef.current.style.height = 'auto'
      }
    })
  }, [send, taRef, follow, controlsLocked, currentId, text, imageAttachments.length])

	const handleCommandSelect = useCallback((item: GUICommandMenu['items'][number]) => {
      if (!activeCommandMenu) return
      setControlError('')
	  if (item.submit) {
		send(item.value, currentId ?? '')
		follow()
		return
	  }
	  setText(item.value)
	  requestAnimationFrame(() => {
		taRef.current?.focus()
		resize()
	  })
	}, [activeCommandMenu, currentId, follow, resize, send, setText, taRef])

  const handlePromptSelect = useCallback(
    (prompt: string) => {
      setText(prompt)
      requestAnimationFrame(() => {
        taRef.current?.focus()
        resize()
      })
    },
    [resize, setText, taRef],
  )

  const handleCreateSession = useCallback(async () => {
    const action = ++sessionActionRef.current
    const meta = await withSessionChange(createSession)
    if (meta && action === sessionActionRef.current) {
      setHydratedSession(meta.id)
      clearMessages()
    }
  }, [createSession, clearMessages, withSessionChange])

  const handleSwitchSession = useCallback(
    async (id: string): Promise<Msg[] | null> => {
      if (id === currentId && !sessionSelecting) return null
      if (busy) return null
      const action = ++sessionActionRef.current
      const loaded = await withSessionChange(() => switchSession(id))
      if (loaded && action === sessionActionRef.current) {
        setHydratedSession(id)
        setMessages(loaded)
        follow()
      }
      return loaded ?? null
    },
    [busy, currentId, sessionSelecting, switchSession, setMessages, follow, withSessionChange],
  )

  const handleDeleteSession = useCallback(
    async (id: string) => {
      if (id !== currentId) {
        await deleteSession(id)
        return
      }
      const action = ++sessionActionRef.current
      const result = await withSessionChange(() => deleteSession(id))
      if (result.deleted && action === sessionActionRef.current) clearMessages()
    },
    [currentId, deleteSession, clearMessages, withSessionChange],
  )

  useEffect(() => {
    if (currentId && needsHistory && !sessionsLoading && !busy) {
      setHydratedSession(currentId)
      const action = sessionActionRef.current
      switchSession(currentId, true).then((loaded) => {
        if (loaded && action === sessionActionRef.current) {
          setMessages(loaded)
          follow()
        }
      })
    }
  }, [currentId, sessionsLoading, busy, needsHistory, switchSession, setMessages, follow])

  // 监听 agent:confirm 事件
  useEffect(() => {
    const offRequested = safeEventsOn('agent:confirm', (e: unknown) => {
      const ce = e as ConfirmEvent
      if (!ce?.id || !ce.toolName || !ce.args || typeof ce.args !== 'object' || Array.isArray(ce.args)) {
        setControlError('审批请求格式无效，请检查运行时版本。')
        return
      }
      setPrompts(current => current.some(item => item.kind === 'confirm' && item.entry.id === ce.id) ? current : [...current, {kind: 'confirm', entry: ce}])
    })
    const offResolved = safeEventsOn('agent:confirm_resolved', (e: unknown) => {
      const resolved = e as { id?: string }
      if (resolved?.id) setPrompts(current => current.filter(item => item.kind !== 'confirm' || item.entry.id !== resolved.id))
    })
    return () => { offRequested(); offResolved() }
  }, [])

  useEffect(() => {
    const offRequested = safeEventsOn('agent:question', (e: unknown) => {
      const qe = e as QuestionEvent
      if (qe?.id && Array.isArray(qe.questions)) {
        const entry: QuestionEntry = qe
        setPrompts(current => current.some(item => item.kind === 'question' && item.entry.id === entry.id) ? current : [...current, {kind: 'question', entry}])
      }
    })
    const offResolved = safeEventsOn('agent:question_resolved', (event: unknown) => {
      const resolved = event as { id?: string }
      if (resolved?.id) setPrompts(current => current.filter(item => item.kind !== 'question' || item.entry.id !== resolved.id))
    })
    return () => { offRequested(); offResolved() }
  }, [])

  useEffect(() => {
    return safeEventsOn('agent:done', (event: unknown) => {
      const runID = (event as DoneEvent | undefined)?.runID
      if (runID) setPrompts(current => current.filter(item => item.entry.runID !== runID))
      setActiveMode('')
      void refreshSessions(currentId === null)
      setModelRefreshKey(key => key + 1)
    })
  }, [refreshSessions, currentId])

  const showEmptyWorkspace = !sessionsLoading && sessions.length === 0 && msgs.length === 0

  return (
    <div className="flex h-full bg-surface text-text">
      <SessionSidebar
        sessions={sessions}
        currentId={currentId}
        loading={sessionsLoading}
        onCreate={handleCreateSession}
        onSwitch={handleSwitchSession}
        onDelete={handleDeleteSession}
      />
      <div className="grid h-full min-w-0 flex-1 grid-cols-[minmax(0,1fr)] grid-rows-[52px_minmax(0,1fr)_auto] bg-surface-2">
        <TopBar
          model={model}
          models={models}
          busy={busy}
          theme={theme}
          onToggleTheme={toggleTheme}
          onSwitchModel={switchModel}
          onOpenContext={() => setContextOpen(true)}
          onOpenConfig={() => {
            setConfigInitialTab('overview')
            setConfigOpen(true)
          }}
          onOpenSkills={() => setSkillsOpen(true)}
          onClose={safeQuit}
        />
        {showEmptyWorkspace ? (
          <main className="min-h-0 overflow-y-auto px-5 py-6">
            <EmptyState onPromptSelect={handlePromptSelect} />
          </main>
        ) : (
          <MessageList ref={containerRef} msgs={msgs} toggleStep={toggleStep} onPromptSelect={handlePromptSelect} />
        )}
        <div className="min-w-0">
          {(controlError || chatError || sessionError || controlsReadError) && <div role="alert" className="max-h-24 overflow-y-auto break-words border-t border-danger/30 bg-danger/10 px-5 py-2 text-xs text-danger">{controlError || chatError || sessionError || controlsReadError}</div>}
        {interactionMode?.selected === 'super-agent' && <BackgroundTasks key={currentId ?? 'new'} sessionID={currentId ?? ''} busy={busy} />}
        <div className="px-5 py-2 text-xs"><TaskLibrary key={currentId ?? 'new'} sessionID={currentId ?? ''} /></div>
        <InputBar
          text={text}
          busy={busy}
          stopping={stopping}
          interactionMode={interactionMode}
          activeMode={busy ? activeMode : ''}
          controlsLocked={controlsLocked}
          onSelectMode={switchInteractionMode}
          skills={skills}
          selectedSkill={selectedSkill}
          textareaRef={taRef}
          onChange={handleTextChange}
          onSend={handleSend}
          onStop={stop}
          onTextareaChange={resize}
          onSelectSkill={changeSkill}
          onClearSkill={() => void changeSkill('')}
		  commandMenu={activeCommandMenu}
		  onSelectCommand={handleCommandSelect}
		  imageAttachments={imageAttachments}
		  onPasteImages={pasteImages}
        />
        </div>
      </div>

      {confirmEntry && (
        <ConfirmDialog
          pendingCount={prompts.length - 1}
          pendingPreview={prompts.slice(1, 4).map(prompt => {
            const label = prompt.kind === 'confirm' ? `审批 · ${prompt.entry.toolName}` : `提问 · ${prompt.entry.questions[0]?.question ?? '需要补充信息'}`
            return `${prompt.entry.subAgentID ? `子任务 ${prompt.entry.subAgentID} · ` : ''}${label}`.slice(0, 120)
          })}
          entry={confirmEntry}
          onDone={() => setPrompts(current => current.filter(item => item.kind !== 'confirm' || item.entry.id !== confirmEntry.id))}
        />
      )}
      {questionEntry && (
        <QuestionDialog
          pendingCount={prompts.length - 1}
          pendingPreview={prompts.slice(1, 4).map(prompt => {
            const label = prompt.kind === 'confirm' ? `审批 · ${prompt.entry.toolName}` : `提问 · ${prompt.entry.questions[0]?.question ?? '需要补充信息'}`
            return `${prompt.entry.subAgentID ? `子任务 ${prompt.entry.subAgentID} · ` : ''}${label}`.slice(0, 120)
          })}
          entry={questionEntry}
          onDone={() => setPrompts(current => current.filter(item => item.kind !== 'question' || item.entry.id !== questionEntry.id))}
        />
      )}
      <ConfigPanel
        open={configOpen}
        initialTab={configInitialTab}
        onClose={() => setConfigOpen(false)}
        onSaved={() => {
          setModelRefreshKey((key) => key + 1)
          refreshControls()
        }}
      />
      {contextOpen && <ContextPanel key={currentId} onClose={() => setContextOpen(false)} />}
      <SkillPanel
        open={skillsOpen}
        onRefreshed={refreshControls}
        busy={busy}
        onClose={() => setSkillsOpen(false)}
        onConfigureMcp={() => {
          setSkillsOpen(false)
          setConfigInitialTab('mcp')
          setConfigOpen(true)
        }}
      />
    </div>
  )
}
