import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { expect, it, vi } from 'vitest'
import { Select } from './Select'

it('returns keyboard focus to the control after dismissing or choosing an option', async () => {
  const user = userEvent.setup()
  const onChange = vi.fn()
  render(<Select value="a" options={[{ value: 'a', label: 'Alpha' }, { value: 'b', label: 'Beta' }]} onChange={onChange} />)
  const trigger = screen.getByRole('button', { name: 'Alpha' })
  for (const key of ['{Escape}', '{Enter}']) {
    await user.click(trigger)
    await user.tab()
    await user.tab()
    expect(screen.getByRole('button', { name: 'Beta' })).toHaveFocus()
    await user.keyboard(key)
    expect(trigger).toHaveFocus()
    expect(screen.queryByRole('button', { name: 'Beta' })).toBeNull()
  }
  expect(onChange).toHaveBeenCalledTimes(1)
  expect(onChange).toHaveBeenCalledWith('b')
})
