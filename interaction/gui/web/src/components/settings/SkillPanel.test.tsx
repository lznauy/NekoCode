import { act, fireEvent, render, screen } from '@testing-library/react'
import { beforeEach, expect, it, vi } from 'vitest'
import { SkillPanel } from './SkillPanel'
const refresh = vi.fn()
const readView = vi.fn()
vi.mock('../../lib/wails', () => ({ isWailsEnvironment: () => true, safeSkillManagementView: () => readView(), safeRefreshSkillManagement: () => refresh() }))
const view = (name: string) => ({ skills: [{ name, loaded: false, source: 'local', sourceKind: 'local' }], mcp: [] })
beforeEach(() => {
  refresh.mockReset()
  readView.mockReset().mockResolvedValue(view('existing-skill'))
})
it('preserves the extension list when refreshing is rejected', async () => {
 refresh.mockRejectedValue(new Error('runtime busy'))
 render(<SkillPanel open onClose={vi.fn()} />)
 expect(await screen.findByText('existing-skill')).toBeInTheDocument()
 fireEvent.click(screen.getByRole('button', { name: /刷新/ }))
 expect(await screen.findByText('runtime busy')).toBeInTheDocument()
 expect(screen.getByText('existing-skill')).toBeInTheDocument()
})
it('disables refresh while a run is active', async () => {
 render(<SkillPanel open busy onClose={vi.fn()} />)
 await screen.findByText('existing-skill')
 expect(screen.getByRole('button', { name: /刷新/ })).toBeDisabled()
})

it.each(['load', 'refresh'])('ignores a late %s after closing and reopening', async (operation) => {
  let finish!: (value: ReturnType<typeof view>) => void
  const pending = new Promise<ReturnType<typeof view>>(resolve => { finish = resolve })
  if (operation === 'load') readView.mockReturnValueOnce(pending)
  else refresh.mockReturnValueOnce(pending)
  const props = { onClose: vi.fn() }
  const panel = render(<SkillPanel open {...props} />)
  if (operation === 'refresh') {
    await screen.findByText('existing-skill')
    fireEvent.click(screen.getByRole('button', { name: /刷新/ }))
  }
  panel.rerender(<SkillPanel open={false} {...props} />)
  readView.mockResolvedValueOnce(view('current-skill'))
  panel.rerender(<SkillPanel open {...props} />)
  await screen.findByText('current-skill')
  await act(async () => finish(view('obsolete-skill')))
  expect(screen.getByText('current-skill')).toBeInTheDocument()
  expect(screen.queryByText('obsolete-skill')).not.toBeInTheDocument()
})
