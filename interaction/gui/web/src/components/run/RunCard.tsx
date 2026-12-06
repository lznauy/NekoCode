// RunCard: 一次 assistant run 的"工作卡"。
// 性能与视觉平衡: 保留 rounded/border/bg (视觉边界), 去除 shadow-sm;
// 运行态只让 13px 状态图标旋转, 避免整块卡片参与持续重绘。
import { memo } from 'react'
import type { ReactNode } from 'react'
import type { Msg, ToggleToolStep } from '../../types/events'
import { MarkdownBody } from '../shared/MarkdownBody'
import { ActivityRow } from './ActivityRow'
import { ImageGrid } from './ImageGrid'
import { TasksList } from './TasksList'
import { ThinkingCard } from './ThinkingCard'

import { persistentTool } from '../../lib/toolPolicy'

interface RunCardProps {
  msg: Msg
  toggleStep: ToggleToolStep
}

const PHASE_LABEL: Record<NonNullable<Msg['phase']>, string> = {
  ready: '就绪',
  waiting: '待机…',
  thinking: '思考中',
  reasoning: '组织回答',
  running: '使用工具',
}

export const RunCard = memo(function RunCard({ msg, toggleStep }: RunCardProps) {
  const streaming = msg.streaming
  const phase = msg.phase ?? (streaming ? 'thinking' : 'ready')
  // 运行结束后显示保留的工具结果和错误。
  const allSteps = msg.steps ?? []
  const steps = streaming ? allSteps : allSteps.filter(s => persistentTool(s.toolName) || s.isError)
  const toolCount = allSteps.length
  const changeCount = allSteps.filter((step) => step.fileChanged).length
  const visibleToolCount = steps.length
  const hiddenToolCount = Math.max(0, toolCount - visibleToolCount)
  const activity = msg.activity
  const tokenPrompt = msg.tokens?.prompt ?? 0
  const tokenCompl = msg.tokens?.completion ?? 0
  const statusLabel = streaming ? PHASE_LABEL[phase] : msg.runFailed ? '失败' : '完成'

  return (
    <div className="card-radius flex w-full flex-col gap-2 border border-border/60 bg-surface p-4">
      {/* —— Header —— */}
      <header className="flex min-w-0 flex-col gap-2 border-b border-border/40 pb-2 text-[12px] text-text-2" aria-live="polite">
        <div className="flex min-w-0 items-center gap-2">
          {streaming ? (
            <RunSpinner />
          ) : msg.runFailed ? (
            <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-md bg-danger/12 text-danger" aria-hidden>×</span>
          ) : (
            <span className="flex h-5 w-5 shrink-0 items-center justify-center rounded-md bg-success/12 text-success" aria-hidden>
              <CheckIcon />
            </span>
          )}
          <span className="min-w-0 font-medium text-text">{statusLabel}</span>
          {msg.subagents && msg.subagents.length > 0 && (
            <span className="ml-auto inline-flex h-5 shrink-0 items-center gap-1 rounded-md bg-accent/10 px-1.5 text-[10px] text-accent">
              <BranchIcon />
              并行 {msg.subagents.length}
            </span>
          )}
        </div>
        <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-[11px]">
          {(tokenPrompt > 0 || tokenCompl > 0) && (
            <StatusPill>↑{fmt(tokenPrompt)} ↓{fmt(tokenCompl)}</StatusPill>
          )}
          {toolCount > 0 && (
            <StatusPill>
              工具 {hiddenToolCount > 0 ? `${visibleToolCount}/${toolCount}` : toolCount}
            </StatusPill>
          )}
          {hiddenToolCount > 0 && <StatusPill>归档 {hiddenToolCount}</StatusPill>}
          {activity && activity.reads > 0 && <StatusPill>读取 {activity.reads}</StatusPill>}
          {activity && activity.searches > 0 && <StatusPill>搜索 {activity.searches}</StatusPill>}
          {activity && activity.fetches > 0 && <StatusPill>网页 {activity.fetches}</StatusPill>}
          {activity && activity.other > 0 && <StatusPill>其他 {activity.other}</StatusPill>}
          {changeCount > 0 && <StatusPill>改动 {changeCount}</StatusPill>}
          {(msg.compactCount ?? 0) > 0 && (
            <StatusPill>compact {msg.compactCount}</StatusPill>
          )}
          {toolCount === 0 && !(tokenPrompt > 0 || tokenCompl > 0) && !activity && (
            <span className="text-text-3">{streaming ? '等待模型响应' : '无工具调用'}</span>
          )}
        </div>
      </header>

      {/* —— Tasks —— */}
      {streaming && msg.todos && msg.todos.length > 0 && <TasksList todos={msg.todos} />}

      {/* —— 工具步骤 —— */}
      {visibleToolCount > 0 && (
        <section className="w-full overflow-hidden rounded-md border border-border/45 bg-surface-2/35">
          <div className="flex min-h-8 items-center gap-2 border-b border-border/35 px-3 text-[11px] text-text-3">
            <span className="font-semibold text-text-2">工具调用</span>
            <span className="font-mono tabular-nums">{visibleToolCount}</span>
            {hiddenToolCount > 0 && <span className="ml-auto font-mono tabular-nums">已归档 {hiddenToolCount}</span>}
          </div>
          <div className="flex w-full min-w-0 flex-col gap-2 p-2">
            {steps.map((s, index) => (
              <ActivityRow key={JSON.stringify([s.subAgentId ?? '', s.id, index])} messageId={msg.id} step={s} toggleStep={toggleStep} />
            ))}
          </div>
        </section>
      )}

      {/* —— 生成图片 —— */}
      {msg.images && msg.images.length > 0 && <ImageGrid images={msg.images} />}

      {/* —— reasoning —— */}
      <ThinkingCard reasoning={msg.reasoning ?? ''} done={!!msg.reasoningDone} />

      {/* —— output —— */}
      {streaming && msg.streamText && <TransientOutput text={msg.streamText} />}
      {msg.text ? (
        <div className="min-w-0 text-sm leading-relaxed text-text [overflow-wrap:break-word]">
          {streaming ? <StreamText text={msg.text} /> : <MarkdownBody text={msg.text} />}
        </div>
      ) : streaming ? (
        // 占位横线: header 已表达运行态, 这里只做视觉铺垫, 不重复文字标签。
        <div className="h-px w-[120px] bg-border/40" />
      ) : null}
    </div>
  )
})

function StreamText({ text }: { text: string }) {
  return <div className="whitespace-pre-wrap [overflow-wrap:break-word]">{text}</div>
}

function TransientOutput({ text }: { text: string }) {
  const lines = tailContent(text, 6)
  if (!lines.length) return null
  return (
    <div className="rounded-md bg-surface-2/55 px-3 py-2 text-[12px] leading-relaxed text-text-2">
      <div className="mb-1 text-[10px] font-medium uppercase tracking-[0.14em] text-text-3">临时输出</div>
      <div className="whitespace-pre-wrap [overflow-wrap:break-word]">{lines.join('\n')}</div>
    </div>
  )
}

function StatusPill({ children }: { children: ReactNode }) {
  return <span className="status-pill">{children}</span>
}

function tailContent(text: string, maxLines: number): string[] {
  const normalized = text.replace(/\r\n/g, '\n').replace(/\r/g, '\n').trimEnd()
  if (!normalized.trim()) return []
  const lines = normalized
    .split('\n')
    .map((line) => line.trimEnd())
    .filter((line) => !isNoise(line) && line.trim() !== '')
  return lines.slice(-maxLines)
}

function isNoise(line: string): boolean {
  const s = line.trim()
  return s !== '' && !/[A-Za-z0-9\u0080-\uFFFF]/.test(s)
}

function RunSpinner() {
  return (
    <span className="inline-flex h-5 w-5 items-center justify-center rounded-md bg-primary/12 text-primary" aria-hidden>
      <svg className="animate-spin" width="13" height="13" viewBox="0 0 24 24" fill="none">
        <path d="M12 3a9 9 0 1 1-6.4 2.7" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" />
      </svg>
    </span>
  )
}

function CheckIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.5" aria-hidden>
      <path d="m5 12 4 4L19 6" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

function BranchIcon() {
  return (
    <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" aria-hidden>
      <path d="M6 3v6a3 3 0 0 0 3 3h9" strokeLinecap="round" strokeLinejoin="round" />
      <path d="M6 21v-6a3 3 0 0 1 3-3" strokeLinecap="round" strokeLinejoin="round" />
    </svg>
  )
}

function fmt(n: number): string {
  if (n >= 1000) return (n / 1000).toFixed(1) + 'k'
  return String(n)
}
