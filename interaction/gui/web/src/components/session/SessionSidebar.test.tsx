import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { SessionSidebar } from './SessionSidebar'

const session = { id: 'notes', cwd: '/project', updatedAt: 1, createdAt: 1, msgCount: 2 }
const props = () => ({
  sessions: [session], currentId: 'notes', loading: false,
  onCreate: vi.fn(), onSwitch: vi.fn().mockResolvedValue(null), onDelete: vi.fn(),
})

it('keeps opening and deleting a saved session independently keyboard accessible', async () => {
  const handlers = props()
  const user = userEvent.setup()
  render(<SessionSidebar {...handlers} />)
  const open = screen.getByRole('button', { name: /notes.*project/ })
  const remove = screen.getByRole('button', { name: '删除会话 notes' })
  expect(open).not.toContainElement(remove)
  open.focus()
  await user.keyboard('{Enter}')
  expect(handlers.onSwitch).toHaveBeenCalledWith('notes')
  await user.tab()
  expect(remove).toHaveFocus()
  await user.keyboard('{Enter}')
  expect(handlers.onSwitch).toHaveBeenCalledTimes(1)
  expect(handlers.onDelete).not.toHaveBeenCalled()
  expect(screen.getByRole('button', { name: '取消' })).toHaveFocus()
  await user.keyboard('{Enter}')
  expect(screen.getByRole('button', { name: '删除会话 notes' })).toHaveFocus()
  await user.keyboard('{Enter}')
  await user.click(screen.getByRole('button', { name: '确认删除' }))
  expect(handlers.onDelete).toHaveBeenCalledWith('notes')
})

it('keeps the sidebar controls named when collapsed', async () => {
  const handlers = props()
  const user = userEvent.setup()
  render(<SessionSidebar {...handlers} />)
  await user.click(screen.getByRole('button', { name: '收起会话列表' }))
  await user.click(screen.getByRole('button', { name: '新建会话' }))
  expect(handlers.onCreate).toHaveBeenCalledOnce()
  await user.click(screen.getByRole('button', { name: '展开会话列表' }))
  expect(screen.getByRole('button', { name: /notes.*project/ })).toBeInTheDocument()
})

it('shows when a session was created even after recent activity', () => {
  const now = Math.floor(Date.now() / 1000)
  const sessions = [{ ...session, createdAt: now - 2 * 86400, updatedAt: now }]
  render(<SessionSidebar {...props()} sessions={sessions} />)
  expect(screen.getByText('2 天前')).toBeInTheDocument()
})

it('marks an unavailable session creation time as unknown', () => {
  render(<SessionSidebar {...props()} sessions={[{ ...session, createdAt: 0 }]} />)
  expect(screen.getByText('创建时间未知')).toBeInTheDocument()
})
