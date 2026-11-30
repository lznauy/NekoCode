import { BackgroundUsage } from "../../wailsjs/go/main/App"
import { ListTasks, TaskHistory, TaskAttempts, TaskOutput, DeleteTask, SearchTaskOutputs, RetryTaskReview, ExportTaskOutputs } from "../../wailsjs/go/main/App"
import { EventsOn, Quit } from '../../wailsjs/runtime/runtime'
import {
  Abort,
  BackgroundDemands, ResumeBackgroundDemand, DiscardBackgroundDemand,
  BackgroundTasks, AppendBackgroundTask, CancelBackgroundTask, StopBackgroundTasks, SubmitBackgroundDemand,
  MCPAuthorizationAction,
  CommandMenu,
  CommandMenuIfCurrent,
  ContextSnapshot,
  DeleteSession,
  DeleteClipboardImage,
  GetConfig,
  GetSkillManagement,
  ListSessions,
  SelectSession,
  NewSession,
  CurrentModel,
  CurrentSessionID,
  CurrentSessionHistory,
  InteractionMode,
  SetInteractionModeIfCurrent,
  ReadImageBase64,
  RefreshSkillManagement,
  ResolveModelProfile,
  ReplyConfirm,
  ReplyConfirmDecision,
  ReplyQuestion,
  SaveConfig,
  SaveClipboardImage,
  SendMessageIfCurrent,
  SetSelectedSkillIfCurrent,
  SwitchModel,
} from '../../wailsjs/go/main/App'
import type { ConfigView, ModelConfig, ModelProfile } from '../types/config'
import type { api, backgroundstate, protocol } from '../../wailsjs/go/models'
export type GUICommandMenu = Omit<protocol.CommandMenu, 'convertValues' | 'items'> & {
  items: Omit<protocol.CommandMenuItem, 'convertValues'>[]
}
type GUIContextSnapshot = protocol.ContextSnapshot
type SessionMeta = api.SessionMeta
type DisplayMessage = api.DisplayMessage
import type { SkillManagementView as SkillManagement } from '../types/skills'

export function isWailsEnvironment(): boolean {
  return typeof window !== 'undefined' && (window as unknown as Record<string, unknown>).go !== undefined
}

export function safeEventsOn(event: string, cb: (...args: unknown[]) => void): () => void {
  try {
    return EventsOn(event, cb)
  } catch {
    return () => {}
  }
}

export async function safeSendMessage(msg: string, images: protocol.ImageAttachment[], sessionID: string, submissionID: string): Promise<void> {
  if (isWailsEnvironment()) await SendMessageIfCurrent(msg, images, sessionID, submissionID)
}

export function safeSaveClipboardImage(dataURL: string): Promise<string> {
  try {
    return SaveClipboardImage(dataURL)
  } catch (err) {
    return Promise.reject(err)
  }
}

export function safeDeleteClipboardImage(path: string): Promise<void> {
  try {
    return DeleteClipboardImage(path)
  } catch (err) {
    return Promise.reject(err)
  }
}

export function safeCommandMenu(input: string, sessionID?: string): Promise<GUICommandMenu | null> {
  try {
    const request = sessionID === undefined ? CommandMenu(input) : CommandMenuIfCurrent(input, sessionID)
    return request.then(menu => menu ? { ...menu, items: menu.items ?? [] } : null)
  } catch {
    return Promise.resolve(null)
  }
}

export async function safeAbort(): Promise<void> {
  if (!isWailsEnvironment()) return
  await Abort()
}

export function safeCurrentModel(): Promise<string> {
  try {
    return CurrentModel()
  } catch {
    return Promise.resolve('')
  }
}

export function safeSwitchModel(name: string): Promise<string> {
  try {
    return SwitchModel(name)
  } catch {
    return Promise.resolve('')
  }
}

export function safeContextSnapshot(): Promise<GUIContextSnapshot | null> {
  try {
    return ContextSnapshot().then((snapshot: unknown) => snapshot as GUIContextSnapshot)
  } catch {
    return Promise.resolve(null)
  }
}

export async function safeSelectSkill(name: string, sessionID: string): Promise<void> {
  await SetSelectedSkillIfCurrent(sessionID, name)
}

export async function safeClearSelectedSkill(sessionID: string): Promise<void> {
  await SetSelectedSkillIfCurrent(sessionID, '')
}

export function safeGetConfig(): Promise<ConfigView | null> {
  try {
    return GetConfig().then((cfg) => cfg as unknown as ConfigView)
  } catch {
    return Promise.resolve(null)
  }
}

export function safeResolveModelProfile(model: ModelConfig): Promise<ModelProfile | null> {
  try {
    const spec = {
      provider: model.provider,
      base_url: model.base_url,
      model: model.model,
      protocol: model.protocol,
      context_window: model.context_window,
    }
    return ResolveModelProfile(spec as never).then((profile) => profile as unknown as ModelProfile)
  } catch {
    return Promise.resolve(null)
  }
}

export function safeSaveConfig(cfg: ConfigView, base: ConfigView): Promise<ConfigView | null> {
  try {
    return SaveConfig(cfg as never, base as never).then((saved) => saved as unknown as ConfigView)
  } catch {
    return Promise.resolve(null)
  }
}

export function safeSkillManagementView(): Promise<SkillManagement | null> {
  try {
    return GetSkillManagement().then((view: unknown) => view as SkillManagement)
  } catch {
    return Promise.resolve(null)
  }
}

export function safeRefreshSkillManagement(): Promise<SkillManagement | null> {
  try {
    return RefreshSkillManagement().then((view: unknown) => view as SkillManagement)
  } catch {
    return Promise.resolve(null)
  }
}

export function safeListSessions(): Promise<SessionMeta[]> {
  try {
    return ListSessions().then((list) => (Array.isArray(list) ? list : []))
  } catch {
    return Promise.resolve([])
  }
}

export function safeNewSession(): Promise<SessionMeta | null> {
  try {
    return NewSession()
  } catch {
    return Promise.resolve(null)
  }
}

export async function safeLoadSession(id: string, initial = false): Promise<DisplayMessage[] | null> {
  return SelectSession(id, initial)
}

export function safeCurrentSessionID(): Promise<string> {
  return CurrentSessionID()
}

export function safeCurrentSessionHistory(): Promise<{id?: string; sequence?: number; messages?: DisplayMessage[]}> {
  if (!isWailsEnvironment()) return Promise.resolve({})
  return CurrentSessionHistory()
}

export function safeDeleteSession(id: string): Promise<void> {
  try {
    return DeleteSession(id)
  } catch {
    return Promise.resolve()
  }
}

export function safeReadImageBase64(path: string): Promise<string | null> {
  try {
    return ReadImageBase64(path)
  } catch {
    return Promise.resolve(null)
  }
}

export async function safeReplyConfirm(id: string, ok: boolean, remember = false): Promise<void> {
  if (remember) await ReplyConfirmDecision(id, ok, remember)
  else await ReplyConfirm(id, ok)
}

export async function safeReplyQuestion(id: string, answers: string[][], rejected: boolean): Promise<void> {
  await ReplyQuestion(id, JSON.stringify(answers), rejected)
}

export function safeQuit(): void {
  try {
    Quit()
  } catch {
    /* noop */
  }
}

export function safeMCPAuthorizationAction(name: string, action: string, revision: string): Promise<void> {
  if (!isWailsEnvironment()) return Promise.reject(new Error('请在 NekoCode 桌面应用中授权'))
  return MCPAuthorizationAction(name, action, revision)
}

export interface GUIInteractionMode {
  selected: string
  options: Array<{id: string; label: string; description: string}> | null
}

export async function safeInteractionMode(): Promise<GUIInteractionMode | null> {
  if (!isWailsEnvironment()) return null
  // Older hosts can still use /mode through the command entry point.
  const api = (window as unknown as {go?: {main?: {App?: Record<string, unknown>}}}).go?.main?.App
  if (typeof api?.InteractionMode !== 'function') return null
  return InteractionMode()
}

export async function safeSetInteractionMode(id: string, sessionID: string): Promise<GUIInteractionMode> {
  if (!isWailsEnvironment()) throw new Error('Interaction modes unavailable')
  return SetInteractionModeIfCurrent(sessionID, id)
}

export type BackgroundTask = backgroundstate.Task
export async function safeBackgroundTasks(): Promise<BackgroundTask[]> {
  if (!isWailsEnvironment()) return []
  return (await BackgroundTasks()) ?? []
}
export async function safeAppendBackgroundTask(sessionID: string, id: string, text: string): Promise<void> {
  if (!isWailsEnvironment()) throw new Error('后台任务不可用')
  return AppendBackgroundTask(sessionID, id, text)
}
export async function safeCancelBackgroundTask(sessionID: string, id: string): Promise<void> {
  if (!isWailsEnvironment()) throw new Error('后台任务不可用')
  return CancelBackgroundTask(sessionID, id)
}
export async function safeStopBackgroundTasks(sessionID: string): Promise<void> {
  if (!isWailsEnvironment()) throw new Error('后台任务不可用')
  return StopBackgroundTasks(sessionID)
}
export async function safeSubmitBackgroundDemand(sessionID: string, text: string): Promise<void> {
  if (!isWailsEnvironment()) throw new Error('后台任务不可用')
  return SubmitBackgroundDemand(sessionID, text)
}

export type BackgroundDemand = backgroundstate.Demand
export async function safeBackgroundDemands(sessionID: string): Promise<BackgroundDemand[]> {
  if (!isWailsEnvironment()) return []
  return (await BackgroundDemands(sessionID)) ?? []
}
export async function safeResumeBackgroundDemand(sessionID: string, id: string): Promise<void> {
  if (!isWailsEnvironment()) throw new Error('需求收件箱不可用')
  return ResumeBackgroundDemand(sessionID, id)
}
export async function safeDiscardBackgroundDemand(sessionID: string, id: string): Promise<void> {
  if (!isWailsEnvironment()) throw new Error('需求收件箱不可用')
  return DiscardBackgroundDemand(sessionID, id)
}

export type TaskSummary = api.SubagentSummary
export type TaskPage = api.SubagentPage
export type TaskSearchPage = api.TaskSearchPage
export type TaskHistoryPage = api.SubagentHistoryPage
export type TaskAttemptsPage = api.SubagentAttemptPage
export type TaskOutputPage = api.SubagentOutputPage
export async function safeListTasks(sessionID: string, all: boolean, offset=0): Promise<TaskPage> { return await ListTasks(sessionID, all, offset, 50) }
export async function safeTaskHistory(sessionID: string,id: string,before=0): Promise<TaskHistoryPage> { return await TaskHistory(sessionID,id,before,50) }
export async function safeTaskAttempts(sessionID: string,id: string,before=0): Promise<TaskAttemptsPage> { return await TaskAttempts(sessionID,id,before,50) }
export async function safeTaskOutput(sessionID: string,id: string,sequence: number,offset=0): Promise<TaskOutputPage> { return await TaskOutput(sessionID,id,sequence,offset) }
export async function safeSearchTaskOutputs(sessionID: string,id: string,query: string,after=0): Promise<TaskSearchPage> { return await SearchTaskOutputs(sessionID,id,query,after,20) }
export async function safeDeleteTask(sessionID: string,id: string): Promise<void> { return DeleteTask(sessionID,id) }
export async function safeRetryTaskReview(sessionID: string,id: string): Promise<void> { return RetryTaskReview(sessionID,id) }
export async function safeExportTaskOutputs(sessionID: string,id: string): Promise<string> { return ExportTaskOutputs(sessionID,id) }

export type BackgroundUsageTotal = api.BackgroundUsage
export async function safeBackgroundUsage(sessionID: string): Promise<BackgroundUsageTotal> {
 if (!isWailsEnvironment()) return {total_tokens:0,cache_hit_tokens:0,cache_miss_tokens:0,tool_use_count:0,duration_ms:0}
 return BackgroundUsage(sessionID)
}
