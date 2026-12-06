// Msg types — assistant 消息承载结构化 Run 数据，user/system 使用文本。
export type Role = 'user' | 'assistant' | 'system'

export interface ToolCallRef {
  id: string
  subAgentId?: string
}

export type ToggleToolStep = (messageId: string, step: ToolStep) => void

export interface ToolStep extends ToolCallRef {
  fileChanged?: boolean
  toolName: string
  args: string
  preview?: string
  output?: string
  status: 'pending' | 'running' | 'done' | 'error' | 'blocked'
  isError: boolean
  collapsed: boolean
}

export interface SubAgent {
  id: string
  profile: string
  colorIdx: number
}

export interface TodoItem {
  content: string
  id?: string
  result?: string
  reason?: string
  status: 'pending' | 'in_progress' | 'completed' | 'blocked' | 'cancelled'
}

// 运行时图片引用：从 session 加载后，转为小写字段方便组件使用。
export interface UIImageRef {
  path: string
  url?: string
  width: number
  height: number
}

export interface Msg {
  runFailed?: boolean
  roleId?: string
  roleDisplayName?: string
  compaction?: CompactionEvent
  id: string
  role: Role
  text: string
  streamText?: string
  streaming: boolean
  // —— Run 形态 (仅 assistant 流式期填充) ——
  phase?: AgentPhase
  tokens?: { prompt: number; completion: number }
  steps?: ToolStep[]
  reasoning?: string
  reasoningDone?: boolean
  todos?: TodoItem[]
  subagents?: SubAgent[]
  activity?: { reads: number; searches: number; fetches: number; other: number }
  elapsedMs?: number
  compactCount?: number
  // —— 历史会话中携带的图片 ——
  images?: UIImageRef[]
}

export interface CompactionEvent {
  id: string
  status: 'started' | 'delta' | 'completed' | 'failed'
  trigger: 'auto' | 'manual'
  delta?: string
  summary?: string
  error?: string
  warning?: string
  beforeTokens: number
  afterTokens: number
  beforeMessages: number
  afterMessages: number
  elapsedMs: number
}

// —— 事件载荷类型 ——

export interface DeltaEvent {
  id: number
  delta: string
  done: boolean
  reset?: boolean
}

export interface ReasoningEvent {
  delta: string
  done: boolean
}

export interface PhaseEvent {
  // Transport value can include details, such as "running shell".
  phase: string
}

export interface ToolStartPayload extends ToolCallRef {
  toolName: string
  args: string
  preview: string
  blocked?: boolean
  reason?: string
}

export interface ToolPreviewPayload extends ToolCallRef {
  toolName: string
  preview: string
}

export interface ToolDonePayload extends ToolCallRef {
  fileChanged?: boolean
  toolName: string
  args: string
  output: string
  isError: boolean
}

export interface SubAgentStartPayload {
  id: string
  profile: string
  colorIdx: number
}

export interface SubAgentEndPayload {
  id: string
}

export interface TodosPayload {
  items: TodoItem[]
}

export interface MetricsPayload {
  prompt: number
  completion: number
  elapsedMs: number
  compactCount: number
}

export interface DoneEvent {
  runID?: string
  rejectedSubmission?: string
  output?: string
  error?: string
  evidence_incomplete?: boolean
}

export interface SystemEvent {
  content: string
}

export interface InputAcceptedEvent {
  queued?: boolean
  content?: string
  source: { kind: string }
  images?: Array<{ label: string; path: string }>
}

export type AgentPhase =
  | 'ready'
  | 'waiting'
  | 'thinking'
  | 'reasoning'
  | 'running'

export type AgentStatus = 'idle' | 'thinking' | 'running'

export interface StatusEvent {
  source?: string
  status: AgentStatus
}

export interface ConfirmEvent {
  runID?: string
  subAgentID?: string
  id: string
  toolName: string
  args: Record<string, unknown>
  preview?: string
  approval?: ApprovalContext
}

export interface ApprovalContext {
  source?: string
  rule?: string
  options?: { id: string; label: string; allowed: boolean; remember: boolean; scope: 'once' | 'session' | 'project' | 'mixed' }[]
  remember_rules?: { tool: string; specifier?: string; literal?: string; lifetime?: string }[]
  approved_rules?: { tool: string; specifier?: string; literal?: string; lifetime?: string }[]
  remember_workspace?: string
  risk?: string
  reason?: string
  structures?: string[]
  capabilities?: string[]
  scope?: 'once' | 'project' | string
  workspace?: string
  workspace_target?: 'file' | 'directory'
  sandbox?: string
  write_paths?: string[]
  outbound_domains?: string[] | null
  combined?: boolean
}

export interface QuestionOption {
  label: string
  description?: string
}

export interface QuestionItem {
  header?: string
  question: string
  options?: QuestionOption[]
  multiple?: boolean
  custom?: boolean
}

export interface QuestionEvent {
  runID?: string
  subAgentID?: string
  id: string
  questions: QuestionItem[]
}
