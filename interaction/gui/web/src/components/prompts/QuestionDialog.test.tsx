import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { beforeEach, expect, it, vi } from 'vitest'
import QuestionDialog from './QuestionDialog'
const reply = vi.fn()
vi.mock('../../lib/wails', () => ({ safeReplyQuestion: (...args: unknown[]) => reply(...args) }))
beforeEach(() => { reply.mockReset(); reply.mockResolvedValue(undefined) })
const entry = (id: string, label: string) => ({ id, questions: [{ question: `${id}?`, options: [{ label }], custom: true }] })

it('keeps forward and reverse tab navigation in the active prompt', async () => {
  const user = userEvent.setup()
  render(<>
    <button>会话列表</button>
    <QuestionDialog entry={entry('one', 'YES')} onDone={vi.fn()} />
    <button>发送消息</button>
  </>)
  const first = screen.getByRole('button', { name: /YES/ })
  const last = screen.getByRole('button', { name: '回答' })
  expect(screen.getByRole('dialog')).toHaveFocus()
  await user.tab({ shift: true })
  expect(last).toHaveFocus()
  await user.tab()
  expect(first).toHaveFocus()
  await user.tab()
  expect(screen.getByRole('textbox')).toHaveFocus()
})

it('returns focus to the original control when the question closes', () => {
  render(<button>会话列表</button>)
  const previous = screen.getByRole('button', { name: '会话列表' })
  previous.focus()
  const prompt = render(<QuestionDialog entry={entry('one', 'YES')} onDone={vi.fn()} />)
  screen.getByRole('button', { name: '回答' }).focus()
  prompt.unmount()
  expect(previous).toHaveFocus()
})
it('resets selected and custom answers when the question changes', async () => {
 const { rerender } = render(<QuestionDialog entry={entry('old', 'OLD')} onDone={vi.fn()} />)
 fireEvent.change(screen.getByRole('textbox'), { target: { value: 'old custom' } })
 rerender(<QuestionDialog entry={entry('new', 'NEW')} onDone={vi.fn()} />)
 await act(async () => { fireEvent.click(screen.getByRole('button', { name: /回答|Answer/ })) })
 expect(reply).toHaveBeenCalledWith('new', [['NEW']], false)
})
it('waits for acknowledgment and prevents duplicate submissions', async () => {
 let finish!: () => void
 reply.mockReturnValue(new Promise<void>(resolve => { finish = resolve }))
 const done = vi.fn()
 render(<QuestionDialog entry={entry('one', 'YES')} onDone={done} />)
 const button = screen.getByRole('button', { name: /回答|Answer/ })
 fireEvent.click(button); fireEvent.click(button)
 expect(done).not.toHaveBeenCalled()
 expect(reply).toHaveBeenCalledTimes(1)
 await act(async () => finish())
 expect(done).toHaveBeenCalledTimes(1)
})
it('keeps the question available when submitting fails', async () => {
 const failed = Promise.reject(new Error('connection lost')); void failed.catch(() => {})
 reply.mockReturnValue(failed)
 const done = vi.fn()
 render(<QuestionDialog entry={entry('one', 'YES')} onDone={done} />)
 fireEvent.click(screen.getByRole('button', { name: /回答|Answer/ }))
 await waitFor(() => expect(screen.getByRole('alert')).toBeInTheDocument())
 expect(done).not.toHaveBeenCalled()
})
it('does not close a new question when an older submission finishes', async () => {
 let finish!: () => void
 reply.mockReturnValue(new Promise<void>(resolve => { finish = resolve }))
 const done = vi.fn()
 const { rerender } = render(<QuestionDialog entry={entry('old', 'OLD')} onDone={done} />)
 fireEvent.click(screen.getByRole('button', { name: /回答|Answer/ }))
 rerender(<QuestionDialog entry={entry('new', 'NEW')} onDone={done} />)
 await act(async () => finish())
 expect(done).not.toHaveBeenCalled()
 expect(screen.getByText('new?')).toBeInTheDocument()
})

it('submits only the custom answer to a single-choice question', async () => {
  render(<QuestionDialog entry={entry('one', 'YES')} onDone={vi.fn()} />)
  fireEvent.change(screen.getByRole('textbox'), { target: { value: '  later  ' } })
  await act(async () => fireEvent.click(screen.getByRole('button', { name: '回答' })))
  expect(reply).toHaveBeenCalledWith('one', [['later']], false)
})

it('allows switching back from a custom answer to a single option', async () => {
  render(<QuestionDialog entry={entry('one', 'YES')} onDone={vi.fn()} />)
  fireEvent.change(screen.getByRole('textbox'), { target: { value: 'later' } })
  fireEvent.click(screen.getByRole('button', { name: /YES/ }))
  await act(async () => fireEvent.click(screen.getByRole('button', { name: '回答' })))
  expect(reply).toHaveBeenCalledWith('one', [['YES']], false)
})

it('submits a selected multi-choice option only once when custom text matches it', async () => {
  const question = { ...entry('one', 'YES').questions[0], multiple: true }
  render(<QuestionDialog entry={{ id: 'one', questions: [question] }} onDone={vi.fn()} />)
  fireEvent.change(screen.getByRole('textbox'), { target: { value: ' YES ' } })
  await act(async () => fireEvent.click(screen.getByRole('button', { name: '回答' })))
  expect(reply).toHaveBeenCalledWith('one', [['YES']], false)
})

it('requires an answer to each question and still allows cancellation', async () => {
  const questions = [...entry('first', 'YES').questions, { question: 'Why?', custom: true }]
  render(<QuestionDialog entry={{ id: 'batch', questions }} onDone={vi.fn()} />)
  const answer = screen.getByRole('button', { name: '回答' })
  const input = screen.getAllByRole('textbox')[1]
  fireEvent.change(input, { target: { value: '   ' } })
  expect(answer).toBeDisabled()
  fireEvent.change(input, { target: { value: 'reason' } })
  expect(answer).toBeEnabled()
  fireEvent.change(input, { target: { value: '' } })
  await act(async () => fireEvent.click(screen.getByRole('button', { name: '取消' })))
  expect(reply).toHaveBeenCalledWith('batch', [], true)
})
