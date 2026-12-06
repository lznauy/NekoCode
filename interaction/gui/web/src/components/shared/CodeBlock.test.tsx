import { act, fireEvent, render, screen } from '@testing-library/react'
import { expect, it, vi } from 'vitest'
import { CodeBlock } from './CodeBlock'
it.each([undefined, { writeText: vi.fn().mockRejectedValue(new Error('denied')) }])('does not claim success without clipboard acknowledgment', async (clipboard) => {
 Object.defineProperty(navigator, 'clipboard', { value: clipboard, configurable: true })
 render(<CodeBlock code="hello" lang="text" />)
 fireEvent.click(screen.getByRole('button', { name: '复制' }))
 expect(await screen.findByRole('alert')).toBeInTheDocument()
 expect(screen.queryByText('已复制')).not.toBeInTheDocument()
})
it('shows success after clipboard acknowledgment', async () => {
 Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn().mockResolvedValue(undefined) }, configurable: true })
 render(<CodeBlock code="hello" lang="text" />)
 fireEvent.click(screen.getByRole('button', { name: '复制' }))
 expect(await screen.findByText('已复制')).toBeInTheDocument()
})

it('keeps the latest clipboard result when two copy requests overlap', async () => {
  let rejectFirst!: (reason: Error) => void
  const first = new Promise<void>((_, reject) => { rejectFirst = reject })
  const writeText = vi.fn().mockReturnValueOnce(first).mockResolvedValueOnce(undefined)
  Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true })
  render(<CodeBlock code="hello" lang="text" />)
  const button = screen.getByRole('button', { name: '复制' })
  fireEvent.click(button)
  fireEvent.click(button)
  await screen.findByRole('button', { name: '已复制' })
  await act(async () => rejectFirst(new Error('first copy failed')))
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  expect(button).toHaveTextContent('已复制')
})
