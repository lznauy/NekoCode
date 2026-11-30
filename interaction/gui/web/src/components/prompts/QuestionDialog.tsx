import { usePromptSubmission } from './usePromptSubmission'
import { PendingPrompts } from './PendingPrompts'
import { useMemo, useState } from 'react'
import { safeReplyQuestion } from '../../lib/wails'
import type { QuestionEvent } from '../../types/events'

export interface QuestionEntry extends QuestionEvent {}

function QuestionDialog(props: { entry: QuestionEntry; onDone: () => void; pendingCount?: number; pendingPreview?: string[] }) {
  return <QuestionDialogRequest key={props.entry.id} {...props} />
}

function QuestionDialogRequest({
  entry,
  onDone,
  pendingCount = 0,
  pendingPreview = [],
}: {
  entry: QuestionEntry
  onDone: () => void; pendingCount?: number; pendingPreview?: string[]
}) {
  const initial = useMemo(
    () => entry.questions.map((q) => (q.options?.[0]?.label ? [q.options[0].label] : [])),
    [entry.questions],
  )
  const [answers, setAnswers] = useState<string[][]>(initial)
  const [custom, setCustom] = useState<string[]>(() => entry.questions.map(() => ''))

  const { dialog, submitting, submitError, submit } = usePromptSubmission(onDone, '提交未成功，请重试。')

  const merged = entry.questions.map((q, i) => {
    const picked = answers[i] ?? []
    const extra = custom[i]?.trim()
    if (!q.custom || !extra) return picked
    return q.multiple ? [...new Set([...picked, extra])] : [extra]
  })
  const complete = merged.every(row => row.length > 0)
  const reply = (rejected: boolean) =>
    submit(() => safeReplyQuestion(entry.id, rejected ? [] : merged, rejected))

  return (
    <div className="fixed inset-0 z-[60] flex items-end justify-center bg-black/45 px-3 py-4 backdrop-blur-[2px] sm:items-center">
      <section
        ref={dialog}
        tabIndex={-1}
        role="dialog"
        aria-modal="true"
        aria-labelledby="question-title"
        className="flex max-h-[calc(100dvh-32px)] w-full max-w-2xl flex-col overflow-hidden card-radius border border-border/70 bg-surface-2 surface-shadow"
      >
        <header className="shrink-0 border-b border-border/45 px-4 py-3">
          <PendingPrompts count={pendingCount} previews={pendingPreview} />
          {entry.subAgentID && <p className="mb-2 break-all text-xs text-text-3">子任务：{entry.subAgentID}</p>}
          <div className="mb-1 font-mono text-[11px] text-primary">question</div>
          <h2 id="question-title" className="text-[14px] font-semibold text-text">
            需要你补充信息
          </h2>
        </header>

        <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-4 py-4">
          {entry.questions.map((q, index) => (
            <section key={`${q.question}-${index}`} className="space-y-3">
              <div>
                <div className="mb-1 text-[11px] font-medium uppercase tracking-wide text-text-3">
                  {q.header || `Question ${index + 1}`}
                </div>
                <div className="text-[13px] font-medium leading-relaxed text-text">
                  {q.question}
                </div>
              </div>

              {q.options && q.options.length > 0 && (
                <div className="space-y-2">
                  {q.options.map((option) => {
                    const active = (q.multiple || !custom[index]?.trim()) && answers[index]?.includes(option.label)
                    return (
                      <button
                        key={option.label}
                        type="button"
                        disabled={submitting}
                        onClick={() => {
                          if (!q.multiple) setCustom(prev => prev.map((value, i) => i === index ? '' : value))
                          setAnswers((prev) => {
                            const next = prev.map((row) => [...row])
                            if (q.multiple) {
                              const row = new Set(next[index] ?? [])
                              if (row.has(option.label)) row.delete(option.label)
                              else row.add(option.label)
                              next[index] = [...row]
                            } else {
                              next[index] = [option.label]
                            }
                            return next
                          })
                        }}
                        className={`w-full rounded-md border px-3 py-2 text-left active:scale-[0.99] ${
                          active
                            ? 'border-primary/60 bg-primary/10 text-text'
                            : 'border-border/45 bg-surface hover:bg-surface-3/60 text-text-2'
                        }`}
                      >
                        <div className="flex items-start gap-2">
                          <span className="mt-0.5 font-mono text-[12px] text-primary">
                            {q.multiple ? (active ? '[x]' : '[ ]') : active ? '(*)' : '( )'}
                          </span>
                          <span className="min-w-0">
                            <span className="block text-[13px] font-medium">{option.label}</span>
                            {option.description && (
                              <span className="mt-0.5 block text-[12px] leading-relaxed text-text-3">
                                {option.description}
                              </span>
                            )}
                          </span>
                        </div>
                      </button>
                    )
                  })}
                </div>
              )}

              {q.custom && (
                <input
                  disabled={submitting}
                  value={custom[index] ?? ''}
                  onChange={(e) => {
                    const value = e.currentTarget.value
                    setCustom((prev) => {
                      const next = [...prev]
                      next[index] = value
                      return next
                    })
                  }}
                  placeholder="自定义回答"
                  className="h-9 w-full rounded-md border border-border/45 bg-surface px-3 text-[13px] text-text outline-none focus:border-primary/60"
                />
              )}
            </section>
          ))}
        </div>

        <footer className="flex shrink-0 flex-col gap-2 border-t border-border/45 bg-surface-2 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
          {submitError ? <p role="alert" className="text-[12px] text-danger">{submitError}</p> : <p className="text-[12px] text-text-3">{submitting ? '正在提交…' : '回答将返回给当前任务。'}</p>}
          <div className="flex justify-end gap-2">
            <button type="button" disabled={submitting} onClick={() => void reply(true)} className="secondary-button h-8 px-3">
              取消
            </button>
            <button type="button" disabled={submitting || !complete} onClick={() => void reply(false)} className="primary-button h-8 px-3">
              回答
            </button>
          </div>
        </footer>
      </section>
    </div>
  )
}

export default QuestionDialog
