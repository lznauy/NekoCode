import { useState } from 'react'
import { cn } from '../../lib/classnames'
import type { api } from '../../../wailsjs/go/models'
type SessionMeta = api.SessionMeta

interface SessionItemProps {
  session: SessionMeta
  active: boolean
  onClick: () => void
  onDelete: () => void
}

export function SessionItem({ session, active, onClick, onDelete }: SessionItemProps) {
  const age = formatAge(session.updatedAt)
  const [deletion, setDeletion] = useState<'idle' | 'confirming' | 'cancelled'>('idle')

  if (deletion === 'confirming') {
    return (
      <div
        className="relative w-full card-radius border border-danger/35 bg-surface-3 px-3 py-2.5 text-left animate-slide-in"
      >
        <p className="text-[12px] text-text mb-2">
          删除 <span className="text-text font-medium">{session.id}{session.name ? ` [${session.name}]` : ''}</span>？
        </p>
        <p className="text-[10px] text-text-3 mb-3">操作不可撤销。</p>
        <div className="flex gap-2">
          <button
            type="button"
            onClick={() => {
              setDeletion('idle')
              onDelete()
            }}
            className="flex-1 rounded-md bg-danger/90 px-2.5 py-1.5 text-[12px] font-medium text-white transition-all hover:bg-danger active:scale-95"
          >
            确认删除
          </button>
          <button
            type="button"
            autoFocus
            onClick={() => setDeletion('cancelled')}
            className="rounded-md border border-border px-3 py-1.5 text-[12px] text-text-2 transition-all hover:bg-surface-2 hover:text-text active:scale-95"
          >
            取消
          </button>
        </div>
      </div>
    )
  }

  return (
    <div className="group relative">
      <button
        type="button"
        onClick={onClick}
        aria-current={active ? 'true' : undefined}
        className={cn(
          'block w-full card-radius border py-2.5 pl-3 pr-9 text-left transition-all active:scale-[0.99]',
          'border-transparent hover:border-border/80 hover:bg-surface-2',
          active && 'bg-surface-3 border-primary/40',
        )}
      >
        <span className={cn('block truncate text-[13px] font-medium', active ? 'text-primary' : 'text-text-2 group-hover:text-text')}>
          {session.id}
          {session.name && <span className="ml-2 text-[11px] font-normal text-text-3">[{session.name}]</span>}
        </span>
        <span className="block truncate text-[11px] text-text-3">{session.cwd}</span>
        <span className="mt-1 flex items-center gap-1.5 text-[10px] text-text-3">
          <span>{session.msgCount} 条</span>
          <span className="opacity-40">·</span>
          <span>{age}</span>
        </span>
      </button>
      <button
        type="button"
        autoFocus={deletion === 'cancelled'}
        onClick={() => setDeletion('confirming')}
        aria-label={`删除会话 ${session.id}`}
        data-tooltip="删除会话"
        data-tooltip-align="end"
        className="tooltip-anchor absolute right-2 top-2 rounded-md p-1 text-text-3 opacity-0 transition-all group-focus-within:opacity-100 group-hover:opacity-100 hover:bg-danger/10 hover:text-danger active:scale-95"
      >
        <TrashIcon />
      </button>
    </div>
  )
}

function TrashIcon() {
  return (
    <svg
      xmlns="http://www.w3.org/2000/svg"
      width="13"
      height="13"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden
    >
      <path d="M3 6h18M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2" />
    </svg>
  )
}

function formatAge(ts: any): string {
  // time.Time 序列化为 ISO 字符串，统一转为毫秒时间戳
  const ms = typeof ts === 'number' ? ts * 1000 : new Date(ts).getTime()
  const diff = (Date.now() - ms) / 1000
  if (diff < 60) return '刚刚'
  if (diff < 3600) return `${Math.floor(diff / 60)} 分钟前`
  if (diff < 86400) return `${Math.floor(diff / 3600)} 小时前`
  return `${Math.floor(diff / 86400)} 天前`
}
