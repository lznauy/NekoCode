export type SkillSourceKind = 'builtin' | 'local'

export interface SkillView {
  name: string
  description?: string
  dir?: string
  files?: string[]
  loaded: boolean
  source: string
  sourceKind: SkillSourceKind
}

export interface MCPServerView {
  url?: string
  authUrl?: string
  name: string
  source: string
  command: string
  args?: string[]
  enabled: boolean
  status?: 'ready' | 'error' | 'disabled' | 'starting' | 'unknown' | string
  error?: string
  toolCount?: number
}

export interface SkillManagementView {
  skills: SkillView[]
  mcp: MCPServerView[]
}
