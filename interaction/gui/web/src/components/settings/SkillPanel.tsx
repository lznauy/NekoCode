import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { cn } from '../../lib/classnames'
import {
  isWailsEnvironment,
  safeRefreshSkillManagement,
  safeSkillManagementView,
} from '../../lib/wails'
import type {
  MCPServerView,
  SkillManagementView,
  SkillView,
} from '../../types/skills'

interface SkillPanelProps {
  open: boolean
  busy?: boolean
  onClose: () => void
  onRefreshed?: () => void
  onConfigureMcp?: () => void
}

type Tab = 'skills' | 'mcp'
type Filter = 'all' | 'loaded' | 'builtin' | 'local'
type McpFilter = 'all' | 'enabled' | 'disabled' | 'config'

export function SkillPanel({ open, busy = false, onClose, onRefreshed, onConfigureMcp }: SkillPanelProps) {
  const [view, setView] = useState<SkillManagementView | null>(null)
  const [tab, setTab] = useState<Tab>('skills')
  const [query, setQuery] = useState('')
  const [filter, setFilter] = useState<Filter>('all')
  const [mcpFilter, setMcpFilter] = useState<McpFilter>('all')
  const [loading, setLoading] = useState(false)
  const [refreshing, setRefreshing] = useState(false)
  const [error, setError] = useState('')

  const requestGeneration = useRef(0)
  const loadView = useCallback(async (rescan: boolean) => {
    const generation = ++requestGeneration.current
    setLoading(!rescan)
    setRefreshing(rescan)
    setError('')
    if (!rescan) setView(null)
    try {
      if (!isWailsEnvironment()) {
        setError('当前是浏览器预览环境，无法访问 Wails skill 管理接口；请通过 Wails GUI 运行后再打开技能管理。')
        return
      }
      const next = await (rescan ? safeRefreshSkillManagement() : safeSkillManagementView())
      if (rescan && next) onRefreshed?.()
      if (generation !== requestGeneration.current) return
      if (next) setView(next)
      else setError('无法读取 skill 管理数据：Wails 接口没有返回数据')
    } catch (err) {
      if (generation === requestGeneration.current) setError(err instanceof Error ? err.message : String(err))
    } finally {
      if (generation === requestGeneration.current) {
        setLoading(false)
        setRefreshing(false)
      }
    }
  }, [onRefreshed])

  useEffect(() => {
    if (!open) return
    void loadView(false)
    return () => { requestGeneration.current++ }
  }, [open, loadView])

  const skills = view?.skills ?? []
  const mcpServers = view?.mcp ?? []
  const loadedCount = skills.filter((skill) => skill.loaded).length
  const localSkillCount = skills.filter((skill) => skill.sourceKind === 'local').length
  const readyMcpCount = mcpServers.filter((srv) => srv.status === 'ready').length

  const filteredSkills = useMemo(() => {
    const q = query.trim().toLowerCase()
    return skills.filter((skill) => {
      const matchesQuery = !q || [skill.name, skill.description, skill.dir]
        .filter(Boolean)
        .some((value) => value!.toLowerCase().includes(q))
      if (!matchesQuery) return false
      if (filter === 'loaded') return skill.loaded
      if (filter === 'builtin') return skill.sourceKind === 'builtin'
      if (filter === 'local') return skill.sourceKind === 'local'
      return true
    })
  }, [filter, query, skills])

  const filteredMcp = useMemo(() => {
    const q = query.trim().toLowerCase()
    return mcpServers.filter((srv) => {
      if (mcpFilter === 'enabled' && srv.status !== 'ready') return false
      if (mcpFilter === 'disabled' && srv.status !== 'disabled') return false
      if (mcpFilter === 'config' && srv.source !== '配置') return false
      if (!q) return true
      return [srv.name, srv.source, srv.command]
        .filter(Boolean)
        .some((value) => value!.toLowerCase().includes(q))
    })
  }, [mcpFilter, query, mcpServers])

  if (!open) return null

  const tabCounts: Record<Tab, number> = {
    skills: skills.length,
    mcp: mcpServers.length,
  }

  return (
    <div className="fixed inset-0 z-40 flex justify-end bg-black/35" onMouseDown={onClose}>
      <aside
        className="flex h-full w-full max-w-[980px] flex-col border-l border-border/70 bg-surface-2 surface-shadow animate-slide-in"
        onMouseDown={(e) => e.stopPropagation()}
      >
        <header className="flex min-h-[64px] items-center gap-3 border-b border-border/60 bg-surface/35 px-5">
          <div className="flex h-9 w-9 items-center justify-center rounded-md bg-primary/12 text-primary">
            <SparkIcon />
          </div>
          <div className="min-w-0 flex-1">
            <h2 className="text-sm font-semibold leading-tight text-text">技能管理</h2>
            <div className="mt-1 flex min-w-0 flex-wrap items-center gap-1.5">
              <HeaderStat label="技能" value={skills.length} />
              <HeaderStat label="已加载" value={loadedCount} />
              <HeaderStat label="MCP" value={`${readyMcpCount}/${mcpServers.length}`} />
            </div>
          </div>
          <button className="secondary-button tooltip-anchor gap-1.5" type="button" disabled={busy || refreshing || loading} onClick={() => void loadView(true)} data-tooltip="重新扫描技能和 MCP">
            <RefreshIcon spinning={refreshing} />
            刷新
          </button>
          <button className="icon-button tooltip-anchor" type="button" data-tooltip="关闭" data-tooltip-align="end" aria-label="关闭技能管理" onClick={onClose}>
            <CloseIcon />
          </button>
        </header>

        <div className="grid min-h-0 flex-1 grid-cols-[168px_minmax(0,1fr)] overflow-hidden">
          <nav className="border-r border-border/60 bg-surface px-3 py-4">
            <div className="mb-2 px-2 text-[10px] font-semibold uppercase text-text-3">分类</div>
            <div className="space-y-1">
              {tabOptions.map((option) => (
                <button
                  key={option.value}
                  type="button"
                  className={cn(
                    'flex h-10 w-full items-center justify-between rounded-md px-2.5 text-left text-xs transition-all active:scale-[0.98]',
                    tab === option.value ? 'bg-primary text-black' : 'text-text-2 hover:bg-surface-3 hover:text-text',
                  )}
                  onClick={() => setTab(option.value)}
                >
                  <span className="font-medium">{option.label}</span>
                  <span className={cn('min-w-6 rounded-sm px-1 text-center font-mono text-[10px] tabular-nums', tab === option.value ? 'bg-black/15' : 'bg-surface-3 text-text-3')}>
                    {tabCounts[option.value]}
                  </span>
                </button>
              ))}
            </div>
          </nav>

          <div className="min-h-0 overflow-hidden px-5 py-4">
            {loading && <div className="rounded-md border border-border/45 bg-surface px-4 py-3 text-sm text-text-2">正在扫描注册表...</div>}
            {!loading && tab === 'skills' && (
              <SkillsView
                filteredSkills={filteredSkills}
                query={query}
                setQuery={setQuery}
                filter={filter}
                setFilter={setFilter}
                metrics={{ total: skills.length, loaded: loadedCount, local: localSkillCount }}
              />
            )}
            {!loading && tab === 'mcp' && (
              <McpView
                servers={filteredMcp}
                allServers={mcpServers}
                query={query}
                setQuery={setQuery}
                filter={mcpFilter}
                setFilter={setMcpFilter}
                onConfigure={onConfigureMcp}
              />
            )}
          </div>
        </div>

        <footer className="flex min-h-[42px] items-center border-t border-border/60 bg-surface/35 px-5">
          <div className="min-w-0 flex-1 text-xs">
            {error ? <span className="text-danger">{error}</span> : <span className="text-text-3">管理技能和 MCP 来源。</span>}
          </div>
        </footer>
      </aside>
    </div>
  )
}

const tabOptions: Array<{ value: Tab; label: string }> = [
  { value: 'skills', label: '技能' },
  { value: 'mcp', label: 'MCP' },
]

const filterOptions: Array<{ value: Filter; label: string }> = [
  { value: 'all', label: '全部' },
  { value: 'loaded', label: '已加载' },
  { value: 'builtin', label: '内置' },
  { value: 'local', label: '本地' },
]

function SkillsView(props: {
  filteredSkills: SkillView[]
  query: string
  setQuery: (v: string) => void
  filter: Filter
  setFilter: (v: Filter) => void
  metrics: { total: number; loaded: number; local: number }
}) {
  const { filteredSkills, query, setQuery, filter, setFilter, metrics } = props

  const builtinSkills = filteredSkills.filter((s) => s.sourceKind === 'builtin')
  const localSkills = filteredSkills.filter((s) => s.sourceKind === 'local')
  return (
    <section className="overflow-hidden rounded-md border border-border/50 bg-surface">
      <div className="border-b border-border/45 px-4 py-3">
        <div className="mb-3 flex items-center justify-between gap-3">
          <div>
            <h3 className="text-sm font-semibold text-text">技能</h3>
            <p className="mt-0.5 text-[11px] text-text-3">
              共 {metrics.total} 个，已加载 {metrics.loaded} 个，本地 {metrics.local} 个
            </p>
          </div>
          <span className="font-mono text-[11px] tabular-nums text-text-3">{filteredSkills.length}/{metrics.total}</span>
        </div>
        <div className="flex flex-col gap-2 lg:flex-row lg:items-center">
          <div className="relative min-w-0 flex-1">
            <SearchIcon />
            <input
              className="field h-8 pl-8"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="搜索名称、描述、路径"
            />
          </div>
          <div className="flex flex-wrap gap-1">
            {filterOptions.map((option) => (
              <button
                key={option.value}
                type="button"
                className={cn(
                  'h-8 rounded-md px-2.5 text-[11px] font-medium transition-all active:scale-95',
                  filter === option.value ? 'bg-primary text-black' : 'bg-surface-3 text-text-2 hover:text-text',
                )}
                onClick={() => setFilter(option.value)}
              >
                {option.label}
              </button>
            ))}
          </div>
        </div>
      </div>
      <ResultStrip shown={filteredSkills.length} total={metrics.total} query={query} extra={`${metrics.loaded} 已加载`} onClear={() => setQuery('')} />
      <div className="max-h-[calc(100vh-250px)] min-h-[360px] overflow-y-auto scrollbar-gutter-stable">
        {builtinSkills.length > 0 && <SkillGroup title="内置" skills={builtinSkills} />}
        {localSkills.length > 0 && <SkillGroup title="本地技能" skills={localSkills} />}
        {filteredSkills.length === 0 && <EmptyRows title="没有匹配的 skill" detail="换个关键词或清除搜索条件。" onClear={() => setQuery('')} />}
      </div>
    </section>
  )
}

function SkillGroup(props: { title: string; subtitle?: string; skills: SkillView[] }) {
  const { title, subtitle, skills } = props
  return (
    <div className="border-b border-border/40 last:border-b-0">
      <div className="sticky top-0 z-10 flex items-center gap-2 border-b border-border/25 bg-surface-2/95 px-3 py-1.5 backdrop-blur">
        <span className="text-[11px] font-semibold text-text-2">{title}</span>
        {subtitle && <span className="text-[10px] text-text-3">{subtitle}</span>}
        <span className="h-px flex-1 bg-border/40" />
        <span className="text-[10px] text-text-3">{skills.length}</span>
      </div>
      {skills.map((skill) => (
        <SkillRow key={skill.name} skill={skill} />
      ))}
    </div>
  )
}

function SkillRow({ skill }: { skill: SkillView }) {
  const [expanded, setExpanded] = useState(false)
  const files = skill.files ?? []
  return (
    <div className={cn('border-b border-border/30 last:border-b-0', expanded && 'bg-surface-3/30')}>
      <button
        type="button"
        className="grid w-full grid-cols-[auto_minmax(120px,1fr)_auto] items-center gap-2 px-3 py-2 text-left transition-colors hover:bg-surface-3/60 active:scale-[0.997]"
        onClick={() => setExpanded((v) => !v)}
        aria-expanded={expanded}
      >
        <span className="shrink-0 text-text-3">
          <ChevronIcon open={expanded} />
        </span>
        <span className="min-w-0">
          <span className="flex min-w-0 items-center gap-2">
            <span className="truncate text-sm font-medium tracking-wide text-text">{skill.name}</span>
            {skill.loaded && <span className="rounded-sm bg-success/12 px-1.5 py-0.5 text-[10px] text-success">已加载</span>}
          </span>
        </span>
        <span className="flex shrink-0 items-center gap-1.5">
          <SourcePill skill={skill} />
          {files.length > 0 && <span className="rounded-sm bg-surface-3 px-1.5 py-0.5 text-[10px] text-text-3">{files.length} 个文件</span>}
        </span>
      </button>
      {expanded && (
        <div className="ml-8 mr-3 mb-3 grid gap-2 rounded-md border border-border/35 bg-surface/80 px-3 py-2.5 text-[11px] md:grid-cols-[minmax(0,1fr)_220px]">
          <div className="min-w-0 space-y-2">
            <KeyValue label="说明" value={skill.description || '暂无描述'} />
            <KeyValue label="路径" value={skill.dir || '内置 skill'} mono />
          </div>
          <div className="min-w-0">
            <div className="mb-1 font-medium text-text-3">附带文件</div>
            {files.length > 0 ? (
              <div className="max-h-28 overflow-y-auto rounded-md bg-surface-3/70 px-2 py-1.5">
                {files.map((file) => (
                  <div key={file} className="truncate font-mono text-text-2">{file}</div>
                ))}
              </div>
            ) : (
              <div className="rounded-md bg-surface-3/45 px-2 py-1.5 text-text-3">无额外文件</div>
            )}
          </div>
        </div>
      )}
    </div>
  )
}

function McpView(props: {
  servers: MCPServerView[]
  allServers: MCPServerView[]
  query: string
  setQuery: (v: string) => void
  filter: McpFilter
  setFilter: (v: McpFilter) => void
  onConfigure?: () => void
}) {
  const { servers, allServers, query, setQuery, filter, setFilter, onConfigure } = props
  const configCount = allServers.filter((s) => s.source === '配置').length
  const readyCount = allServers.filter((s) => s.status === 'ready').length
  const errorCount = allServers.filter((s) => s.status === 'error').length
  return (
    <section className="overflow-hidden rounded-md border border-border/50 bg-surface">
      <div className="border-b border-border/45 px-4 py-3">
        <div className="mb-3 flex items-center justify-between gap-3">
          <div>
            <h3 className="text-sm font-semibold text-text">MCP</h3>
            <p className="mt-0.5 text-[11px] text-text-3">
              共 {allServers.length} 个，可用 {readyCount} 个，异常 {errorCount} 个，全局配置 {configCount} 个
            </p>
          </div>
          <button type="button" className="primary-button gap-1.5" onClick={onConfigure}>
            <GearIcon />
            配置
          </button>
        </div>
        <div className="flex flex-col gap-2 lg:flex-row lg:items-center">
          <div className="relative min-w-0 flex-1">
            <SearchIcon />
            <input
              className="field h-8 pl-8"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="搜索 server 名称、来源或命令"
            />
          </div>
          <div className="shrink-0">
            <SegmentedFilter
              value={filter}
              options={[
                { value: 'all', label: '全部' },
                { value: 'enabled', label: '可用' },
                { value: 'disabled', label: '停用' },
                { value: 'config', label: '全局配置' },
              ]}
              onChange={(value) => setFilter(value as McpFilter)}
            />
          </div>
        </div>
      </div>
      <ResultStrip shown={servers.length} total={allServers.length} query={query} extra={`${readyCount} 可用`} onClear={() => setQuery('')} />
      <div className="max-h-[calc(100vh-250px)] min-h-[360px] divide-y divide-border/40 overflow-y-auto scrollbar-gutter-stable">
        {servers.map((srv) => (
          <McpRow key={`${srv.source}/${srv.name}`} server={srv} />
        ))}
        {servers.length === 0 && <EmptyRows title="没有匹配的 MCP server" detail="清除搜索或切换来源过滤。" onClear={() => setQuery('')} />}
      </div>
    </section>
  )
}

function McpRow({ server }: { server: MCPServerView }) {
  const cmd = server.url || [server.command, ...(server.args ?? [])].join(' ')
  return (
    <div className="grid gap-2 px-4 py-3 transition-colors hover:bg-surface-3/35 md:grid-cols-[minmax(0,1fr)_auto] md:items-center">
      <div className="min-w-0">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="truncate text-sm font-medium tracking-wide text-text">{server.name}</span>
          <StatusBadge status={server.status} />
          <span className="shrink-0 rounded-sm bg-accent/12 px-1.5 py-0.5 text-[10px] text-accent">{server.source}</span>
          {server.status === 'ready' && (
            <span className="shrink-0 rounded-sm bg-success/10 px-1.5 py-0.5 text-[10px] text-success">
              {server.toolCount ?? 0} tools
            </span>
          )}

        </div>
        <p className="mt-1 line-clamp-1 font-mono text-[11px] text-text-3">{cmd || '未配置命令'}</p>
        {server.status === 'error' && server.error && (
          <p className="mt-1 line-clamp-2 text-[11px] text-danger">{server.error}</p>
        )}
      </div>
    </div>
  )
}

function StatusBadge({ status }: { status?: string }) {
  const label = status === 'disabled' ? '已停用' : status || 'unknown'
  return (
    <span className={cn('shrink-0 rounded-sm px-1.5 py-0.5 text-[10px]', statusTone(status))}>
      {label}
    </span>
  )
}

function statusTone(status?: string): string {
  if (status === 'ready') return 'bg-success/12 text-success'
  if (status === 'error') return 'bg-danger/15 text-danger'
  if (status === 'starting' || status === 'authorizing') return 'bg-primary/12 text-primary'
  if (status === 'disabled') return 'bg-surface-3 text-text-3'
  return 'bg-warning/12 text-warning'
}

function ResultStrip({ shown, total, query, extra, onClear }: { shown: number; total: number; query: string; extra?: string; onClear: () => void }) {
  const hasQuery = query.trim().length > 0
  return (
    <div className="flex min-h-8 items-center gap-2 border-b border-border/40 px-3 text-[11px] text-text-3">
      <span className="min-w-0 flex-1 truncate">
        显示 {shown} / {total}
        {extra ? ` · ${extra}` : ''}
        {hasQuery ? ` · 搜索 "${query.trim()}"` : ''}
      </span>
      {hasQuery && (
        <button type="button" className="rounded-sm px-1.5 py-0.5 text-text-2 hover:bg-surface-3 hover:text-text" onClick={onClear}>
          清空
        </button>
      )}
    </div>
  )
}

function HeaderStat({ label, value }: { label: string; value: number | string }) {
  return (
    <span className="status-pill">
      <span className="mr-1 text-text-2">{value}</span>
      {label}
    </span>
  )
}

function EmptyRows({ title, detail, onClear }: { title: string; detail: string; onClear: () => void }) {
  return (
    <div className="px-4 py-10 text-center">
      <div className="mx-auto mb-3 flex h-9 w-9 items-center justify-center rounded-md bg-surface-3 text-text-3">
        <SearchEmptyIcon />
      </div>
      <div className="text-xs font-semibold text-text-2">{title}</div>
      <div className="mt-1 text-[11px] text-text-3">{detail}</div>
      <button type="button" className="secondary-button mt-3 h-7 px-2.5" onClick={onClear}>
        清除搜索
      </button>
    </div>
  )
}

function KeyValue({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  return (
    <div className="min-w-0">
      <div className="mb-0.5 font-medium text-text-3">{label}</div>
      <div className={cn('break-words text-text-2', mono && 'break-all font-mono')}>{value}</div>
    </div>
  )
}

function SegmentedFilter({
  value,
  options,
  onChange,
}: {
  value: string
  options: Array<{ value: string; label: string }>
  onChange: (value: string) => void
}) {
  return (
    <div className="flex flex-wrap gap-1 rounded-md bg-surface-2 p-1">
      {options.map((option) => (
        <button
          key={option.value}
          type="button"
          className={cn(
            'h-7 rounded px-2 text-[11px] font-medium transition-all active:scale-95',
            value === option.value ? 'bg-primary text-black' : 'text-text-3 hover:bg-surface-3 hover:text-text',
          )}
          onClick={() => onChange(option.value)}
        >
          {option.label}
        </button>
      ))}
    </div>
  )
}

function SourcePill({ skill }: { skill: SkillView }) {
  const tone = skill.sourceKind === 'local' ? 'bg-success/12 text-success' : 'bg-surface-3 text-text-2'
  return (
    <span className={cn('shrink-0 rounded-sm px-1.5 py-0.5 text-[10px]', tone)}>
      {skill.source}
    </span>
  )
}

function SearchIcon() {
  return (
    <svg className="pointer-events-none absolute left-2.5 top-1/2 -translate-y-1/2 text-text-3" width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" aria-hidden>
      <circle cx="11" cy="11" r="7" />
      <path d="m20 20-3.5-3.5" />
    </svg>
  )
}

function SearchEmptyIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <circle cx="11" cy="11" r="7" />
      <path d="m20 20-3.5-3.5" />
      <path d="m8.5 8.5 5 5" />
      <path d="m13.5 8.5-5 5" />
    </svg>
  )
}

function GearIcon() {
  return (
    <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <path d="M12 15.5a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7Z" />
      <path d="M19.4 15a1.7 1.7 0 0 0 .3 1.9l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.9-.3 1.7 1.7 0 0 0-1 1.6V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1-1.6 1.7 1.7 0 0 0-1.9.3l-.1.1A2 2 0 1 1 4.2 17l.1-.1a1.7 1.7 0 0 0 .3-1.9 1.7 1.7 0 0 0-1.6-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.6-1 1.7 1.7 0 0 0-.3-1.9l-.1-.1A2 2 0 1 1 7 4.2l.1.1a1.7 1.7 0 0 0 1.9.3h.1A1.7 1.7 0 0 0 10 3V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.6h.1a1.7 1.7 0 0 0 1.9-.3l.1-.1A2 2 0 1 1 19.8 7l-.1.1a1.7 1.7 0 0 0-.3 1.9v.1A1.7 1.7 0 0 0 21 10h.1a2 2 0 1 1 0 4H21a1.7 1.7 0 0 0-1.6 1Z" />
    </svg>
  )
}

function RefreshIcon({ spinning }: { spinning: boolean }) {
  return (
    <svg className={cn(spinning && 'animate-spin')} width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <path d="M20 12a8 8 0 1 1-2.3-5.7" />
      <path d="M20 4v6h-6" />
    </svg>
  )
}

function ChevronIcon({ open }: { open: boolean }) {
  return (
    <svg
      className={cn('transition-transform', open && 'rotate-90')}
      width="12"
      height="12"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2.4"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
    >
      <path d="m9 6 6 6-6 6" />
    </svg>
  )
}

function SparkIcon() {
  return (
    <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.1" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <path d="M12 3v4" />
      <path d="M12 17v4" />
      <path d="M3 12h4" />
      <path d="M17 12h4" />
      <path d="M12 8.5 13.2 11l2.3 1-2.3 1L12 15.5 10.8 13l-2.3-1 2.3-1L12 8.5Z" />
    </svg>
  )
}

function CloseIcon() {
  return (
    <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round" aria-hidden>
      <path d="M18 6 6 18" />
      <path d="m6 6 12 12" />
    </svg>
  )
}
