import { diffBody, diffRowPrefix } from '../../lib/diffFormat'

// toolicons: 工具名 → emoji 图标。沿用 TUI ProcessingItem 语义但更克制。
const ICONS: Record<string, string> = {
  read: '📖',
  edit: '✎',
  write: '✍',
  shell: '⌘',
  list: '☰',
  grep: '⊸',
  glob: '🔍',
  todo: '☰',
  webfetch: '🕸',
  think: '💭',
  tsread: '📖',
  tslist: '☰',
  searchfiles: '🔍',
  fetch: '🕸',
}

const FANCY_NAMES: Record<string, string> = {
  read: 'read',
  edit: 'edit',
  write: 'write',
  shell: 'shell',
  list: 'list',
  grep: 'grep',
  glob: 'glob',
  todo: 'todo',
  webfetch: 'fetch',
  fetch: 'fetch',
}

export function toolIcon(name: string): string {
  return Object.prototype.hasOwnProperty.call(ICONS, name) ? ICONS[name] : '•'
}

export function prettyTool(name: string): string {
  const mcp = mcpToolParts(name)
  if (mcp) return `MCP · ${mcp.server}`
  return Object.prototype.hasOwnProperty.call(FANCY_NAMES, name) ? FANCY_NAMES[name] : (name || 'tool')
}

export function toolDetail(name: string): string {
  const mcp = mcpToolParts(name)
  return mcp?.tool ?? ''
}

export function isMCPTool(name: string): boolean {
  return !!mcpToolParts(name)
}

function mcpToolParts(name: string): { server: string; tool: string } | null {
  // Current targets carry an MCP prefix. Older session rows use server__tool.
  const start = name.startsWith('mcp__') && name.indexOf('__', 5) >= 0 ? 5 : 0
  const idx = name.indexOf('__', start)
  if (idx <= start || idx >= name.length - 2) return null
  const server = name.slice(start, idx)
  const tool = name.slice(idx + 2)
  if (/\s/.test(server) || /\s/.test(tool)) return null
  if (!start) return { server, tool }
  // Decode only the escapes emitted by MCPRoleTargetName and MCPTargetName.
  return { server: decodeMCPPart(server), tool: decodeMCPPart(tool) }
}

function decodeMCPPart(part: string): string {
  return part.replace(/%(?:25|5F|2F)/g, escape => decodeURIComponent(escape))
}

function truncateArgs(value: string, limit: number): string {
  if (value.length <= limit) return value
  const end = limit - 3
  // Include the complete code point when the cut falls inside a surrogate pair.
  return value.slice(0, (value.codePointAt(end - 1) ?? 0) > 0xffff ? end + 1 : end) + '…'
}

// 简洁参数: 单行截断。
// bash: 直接展开 command 字段 (命令本身即核心信息), 放宽至 120 字符;
// 其余工具: key: value 形式, 过滤预览和回调元数据, 56 字符截断。
export function compactArgs(args: string, toolName: string): string {
  const s = args.trim()
  if (!s) return ''
  const parsed = parseArgsPayload(s)
  if (parsed) {
    // bash 命令: command 字段即核心, 去掉冗余前缀, 给更多空间
    if ((toolName === 'shell' || toolName === 'bash') && typeof parsed.command === 'string') {
      const cmd = parsed.command.trim()
      return truncateArgs(cmd, 120)
    }
    if (toolName === 'edit' && typeof parsed.path === 'string' && parsed.oldString !== undefined) {
      return parsed.path
    }
    const keys = Object.keys(parsed).filter((k) => k !== '_preview' && k !== '_sub_callback')
    if (keys.length === 0) return ''
    const hasStructuredValues = Object.values(parsed).some(v => typeof v === 'number' || (v !== null && typeof v === 'object'))
    const raw = hasStructuredValues ? rawJSONFields(s) : undefined
    const display = keys.map((k) => `${k}: ${raw?.get(k) ?? JSON.stringify(parsed[k])}`).join(', ')
    return truncateArgs(display, 56)
  }
  // 原始字符串: 可能本身就是命令 (历史会话/非 JSON 载荷)
  return truncateArgs(s, 120)
}

// Capture top-level field values from a parsed JSON object. The source keeps
// numeric IDs and exponents exact even on WebViews with no JSON reviver context.
function rawJSONFields(source: string): Map<string, string> {
  const fields = new Map<string, string>()
  let depth = 0
  let key = ''
  let start = -1
  for (const match of source.matchAll(/"(?:[^"\\]|\\.)*"|[{}\[\],:]/g)) {
    const token = match[0]
    const pos = match.index!
    if (depth === 1) {
      if (start < 0 && token.startsWith('"')) key = JSON.parse(token)
      if (token === ':') start = pos + 1
      if (token === ',' || token === '}') {
        if (start >= 0) fields.set(key, source.slice(start, pos).trim())
        start = -1
      }
    }
    if (token === '{' || token === '[') depth++
    if (token === '}' || token === ']') depth--
  }
  return fields
}

export function pathFromArgs(args: string): string {
  const parsed = parseArgsPayload(args.trim())
  return typeof parsed?.path === 'string' ? parsed.path : args
}

function parseArgsPayload(s: string): Record<string, unknown> | null {
  if (!s) return null
  try {
    const parsed = JSON.parse(s)
    if (typeof parsed === 'object' && parsed !== null && !Array.isArray(parsed)) {
      return parsed as Record<string, unknown>
    }
  } catch {
    // fall through to key=value parser
  }
  const out: Record<string, string> = Object.create(null)
  for (const pair of splitPairs(s)) {
    const idx = pair.indexOf('=')
    if (idx <= 0) continue
    const key = pair.slice(0, idx).trim()
    if (!key) continue
    out[key] = unquoteArgValue(pair.slice(idx + 1).trim())
  }
  return Object.keys(out).length ? out : null
}

function splitPairs(s: string): string[] {
  const pairs: string[] = []
  let start = 0
  let inQuote = false
  for (let i = 0; i < s.length; i++) {
    const ch = s[i]
    if (ch === '"' && !isEscaped(s, i)) {
      inQuote = !inQuote
    } else if (ch === ',' && !inQuote) {
      pairs.push(s.slice(start, i))
      start = i + 1
    }
  }
  pairs.push(s.slice(start))
  return pairs
}

function unquoteArgValue(value: string): string {
  if (value.length >= 2 && value[0] === '"' && value[value.length - 1] === '"') {
    return value.slice(1, -1).replace(/\\"/g, '"').replace(/\\\\/g, '\\')
  }
  return value
}

function isEscaped(s: string, idx: number): boolean {
  let count = 0
  for (let i = idx - 1; i >= 0 && s[i] === '\\'; i--) count++
  return count % 2 === 1
}

// edit summary: 从 diff preview 中抽出 "+N -M" 摘要或路径。
export function editSummary(content?: string): string {
  if (!content) return ''
  let add = 0, del = 0
  for (const row of diffBody(content)) {
    const sign = diffRowPrefix.exec(row)?.[1]
    if (sign === '+') add++
    else if (sign === '-') del++
  }
  if (add || del) return `+${add} −${del}`
  return ''
}
