import { render, screen, within } from '@testing-library/react'
import { expect, it } from 'vitest'
import { isUnifiedDiffContent } from '../../lib/diffFormat'
import { UnifiedDiff } from './UnifiedDiff'

it.each([
  {path: 'file.txt', lines: [null]},
  {path: 'file.txt', lines: [{kind: 'add', text: {value: 'corrupt'}}]},
  {path: {}, lines: []},
])('shows the readable diff if its structured copy is malformed', model => {
  const encoded = btoa(JSON.stringify(model))
  const content = ['[write file.txt]', '-1:old text', '+1:new text', '---', 'EDIT_PREVIEW_JSON_B64 ' + encoded].join('\n')
  render(<UnifiedDiff content={content} defaultCollapsed={false} />)
  expect(screen.getByText('file.txt')).toBeInTheDocument()
  expect(screen.getByText('old text')).toBeInTheDocument()
  expect(screen.getByText('new text')).toBeInTheDocument()
})

it('keeps the missing newline marker on the correct side of a write preview', () => {
  const marker = '\\ No newline at end of file'
  for (const lines of [['-1:line', marker, '+1:line'], ['-1:line', '+1:line', marker]]) {
    const view = render(<UnifiedDiff content={['[write file.txt]', ...lines].join('\n')} skipHeader />)
    const rows = screen.getAllByRole('row')
    const texts = rows.map(row => within(row).getAllByRole('cell')[2].textContent)
    expect(texts).toEqual(lines.map(line => line === marker ? marker : 'line'))
    view.unmount()
  }
})

it('renders the write path and counts only numbered rows before the separator', () => {
  const content = ['[write dir/a#1].txt]', '+2:new:text', '+meta:ignored', 'note:ignored', '---', '-3:trailer'].join('\r\n')
  render(<UnifiedDiff content={content} defaultCollapsed={false} />)
  expect(screen.getByText('dir/a#1].txt')).toBeInTheDocument()
  expect(screen.getByText('+1')).toBeInTheDocument()
  expect(screen.getByText('−0')).toBeInTheDocument()
  expect(screen.getAllByRole('row')).toHaveLength(1)
  expect(screen.getByText('new:text').textContent).toBe('new:text')
})

it('renders numbered rows without a file header', () => {
  render(<UnifiedDiff content={'+2:only row'} defaultCollapsed={false} />)
  expect(screen.getByRole('cell', { name: 'only row' })).toBeInTheDocument()
})

it('recognizes a write header without edits and ignores numbered rows in a trailer', () => {
  expect(isUnifiedDiffContent('[write dir/a#1].txt]\r\n(no changes)')).toBe(true)
  expect(isUnifiedDiffContent('status\n---\n+1:metadata')).toBe(false)
})
