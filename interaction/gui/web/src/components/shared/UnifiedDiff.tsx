// UnifiedDiff: 统一 diff 渲染器，支持 edit 和 diff 工具的输出格式。
// 格式: [path#TAG]\n+NNN:text\n-NNN:text\n NNN:text
import { useMemo, useState } from 'react'
import { diffBody, diffHeaderPath, diffRowPrefix } from '../../lib/diffFormat'

interface UnifiedDiffProps {
  content: string
  defaultCollapsed?: boolean
  filePath?: string
  /** 当嵌套在已展开的容器中时隐藏自己的折叠头 */
  skipHeader?: boolean
}

interface DiffLine {
  kind: 'add' | 'del' | 'ctx' | 'fold'
  text: string
  lineNo?: number
}

interface Summary {
  path: string
  add: number
  del: number
  ok: boolean
  bad?: boolean
}

export function UnifiedDiff({ content, defaultCollapsed = true, filePath, skipHeader }: UnifiedDiffProps) {
  const [collapsed, setCollapsed] = useState(defaultCollapsed)
  const structured = useMemo(() => parseStructuredDiff(content), [content])
  const lines = useMemo(() => parseDiff(content, structured), [content, structured])
  const summary = useMemo(() => parseSummary(content, filePath, structured, lines), [content, filePath, structured, lines])

  if (summary.bad) {
    return (
      <div className="border-t border-danger/20 px-3 pb-2 pt-2 font-mono text-[12px] leading-relaxed text-danger whitespace-pre-wrap">
        {content || '(无预览)'}
      </div>
    )
  }

  if (skipHeader) {
    return (
      <div className="overflow-x-auto border-t border-border/30 font-mono text-[12px] leading-relaxed">
        <table className="w-full border-collapse">
          <tbody>
            {lines.map((l, i) => (
              <tr key={i} className={rowClass(l)}>
                <td className="w-[3.5em] select-none px-1.5 pl-3 text-right text-text-3 text-[10px] tabular-nums">
                  {l.lineNo ?? ''}
                </td>
                <td className="w-[1.5em] select-none px-1 text-center text-[10px]">
                  {l.kind === 'add' ? '+' : l.kind === 'del' ? '−' : ' '}
                </td>
                <td className="whitespace-pre px-2 pr-3">{l.text}</td>
              </tr>
            ))}
          </tbody>
        </table>
      </div>
    )
  }

  return (
    <div className="ml-5 mt-1">
      <button
        type="button"
        onClick={() => setCollapsed((v) => !v)}
        className="flex w-full items-center gap-2 rounded-md px-2 py-1 text-left text-[12px] hover:bg-surface-3/60"
      >
        <span className="font-mono text-text-3 text-[10px]">{collapsed ? '▸' : '▾'}</span>
        <span>📋</span>
        <span className="font-mono text-text-2 truncate">{summary.path}</span>
        {summary.ok && (
          <span className="ml-auto flex items-center gap-1 font-mono text-[11px] tabular-nums">
            <span className="text-success">+{summary.add}</span>
            <span className="text-danger">−{summary.del}</span>
          </span>
        )}
      </button>

      {!collapsed && (
        <div className="mt-1 overflow-hidden rounded-md bg-surface font-mono text-[12px] leading-relaxed">
          <div className="overflow-x-auto">
            <table className="w-full border-collapse">
              <tbody>
                {lines.map((l, i) => (
                  <tr key={i} className={rowClass(l)}>
                    <td className="w-[3.5em] select-none px-1.5 text-right text-text-3 text-[10px] tabular-nums">
                      {l.lineNo ?? ''}
                    </td>
                    <td className="w-[1.5em] select-none px-1 text-center text-[10px]">
                      {l.kind === 'add' ? '+' : l.kind === 'del' ? '−' : ' '}
                    </td>
                    <td className="whitespace-pre px-2 pr-3">{l.text}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </div>
  )
}

function rowClass(l: DiffLine): string {
  switch (l.kind) {
    case 'add':    return 'bg-success/20'
    case 'del':    return 'bg-danger/20 text-text-2'
    case 'fold':   return 'text-text-3 italic'
    default:       return ''
  }
}

function parseSummary(content: string, filePath: string | undefined, structured: StructuredDiff | null, lines: DiffLine[]): Summary {
  let add = 0, del = 0
  for (const line of lines) {
    if (line.kind === 'add') add++
    else if (line.kind === 'del') del++
  }
  const header = content.split(/\r?\n/, 1)[0] ?? ''
  const path = structured ? filePath || structured.path : diffHeaderPath(header) || filePath || (header.startsWith('[') && header)
  const bad = !structured && (!content || (!filePath && !header.startsWith('[') && add + del === 0))
  return { path: path || '(unknown)', add, del, ok: add + del > 0, bad }
}

function parseDiff(content: string, structured: StructuredDiff | null): DiffLine[] {
  if (structured) {
    return structured.lines.map((l) => ({
      kind: l.kind,
      text: l.text,
      lineNo: l.line_no || undefined,
    }))
  }

  const out: DiffLine[] = []
  for (const raw of diffBody(content)) {
    // Fold marker
    if (raw === '\\ No newline at end of file' || raw.startsWith('…') || raw.startsWith('...')) {
      out.push({ kind: 'fold', text: raw })
      continue
    }
    if (raw.trim() === '(no changes)') {
      out.push({ kind: 'fold', text: raw.trim() })
      continue
    }
    // Parse prefixed line: +NNN:text, -NNN:text, NNN:text
    const prefix = diffRowPrefix.exec(raw)
    if (!prefix) continue
    const sign = prefix[1]
    out.push({
      kind: sign === '+' ? 'add' : sign === '-' ? 'del' : 'ctx',
      text: raw.slice(prefix[0].length),
      lineNo: Number(prefix[2]),
    })
  }
  return out
}

interface StructuredDiff {
  path: string
  lines: Array<{
    kind: DiffLine['kind']
    line_no?: number
    text: string
  }>
}

const STRUCTURED_MARKER = 'EDIT_PREVIEW_JSON_B64 '

function parseStructuredDiff(content: string): StructuredDiff | null {
  const line = content.split('\n').find((l) => l.startsWith(STRUCTURED_MARKER))
  if (!line) return null
  try {
    const encoded = line.slice(STRUCTURED_MARKER.length).trim()
    const bytes = Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0))
    const parsed = JSON.parse(new TextDecoder().decode(bytes)) as StructuredDiff
    if (!parsed || typeof parsed.path !== 'string' || !Array.isArray(parsed.lines)) return null
    if (!parsed.lines.every(line => line && ['add', 'del', 'ctx', 'fold'].includes(line.kind)
      && typeof line.text === 'string'
      && (line.line_no === undefined || Number.isSafeInteger(line.line_no)))) return null
    return parsed
  } catch {
    return null
  }
}
