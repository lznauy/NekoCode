import { createRef } from 'react'
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { InputBar } from './InputBar'

function setup(overrides: Partial<Parameters<typeof InputBar>[0]> = {}) {
  const props = {
    text: '',
    busy: false,
    textareaRef: createRef<HTMLTextAreaElement>(),
    onChange: vi.fn(),
    onSend: vi.fn(),
    onStop: vi.fn(),
    onTextareaChange: vi.fn(),
    ...overrides,
  }
  const result = render(<InputBar {...props} />)
  return { ...result, props }
}

describe('InputBar', () => {
  const agents = { title: 'A2A', items: [
    { label: 'alpha', value: '/a2a enable alpha', actions: [{ label: '启用', value: '/a2a enable alpha' }] },
    { label: 'writer', value: '/a2a check writer', actions: [{ label: '检查', value: '/a2a check writer' }, { label: '停用', value: '/a2a disable writer' }] },
    { label: '配置示例', value: '/a2a setup', submit: true },
  ] }

  it('keeps hook details inside the browser and returns to the event list', () => {
    const { props } = setup({ text: '/hooks PreToolUse', commandMenu: {
      browse_root: '/hooks', title: 'PreToolUse', items: [{ label: 'read_before_write', value: '', description: 'guard · 已激活' }],
    } })
    expect(screen.getByText('read_before_write').closest('button')).toBeNull()
    fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Enter' })
    fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Escape' })
    expect(props.onChange).toHaveBeenCalledWith('/hooks')
    expect(props.onSend).not.toHaveBeenCalled()
  })

  it.each(['/hooks RunEnd', '\u0085/hooks\u0085RunEnd'])('keeps %j from submitting while the hook menu is pending', (text) => {
    const { props } = setup({ text })
    fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Enter' })
    expect(props.onSend).not.toHaveBeenCalled()
    expect(screen.queryByRole('button', {name: '发送'})).toBeNull()
  })

  it('lets Enter enter the action row without enabling the first agent just by opening /a2a', async () => {
    const user = userEvent.setup()
    const onSelectCommand = vi.fn()
    setup({ text: '/a2a', commandMenu: agents, onSelectCommand })
    await user.click(screen.getByRole('textbox'))
    await user.keyboard('{Enter}')
    expect(onSelectCommand).not.toHaveBeenCalled()
    expect(screen.getByRole('button', { name: '启用 alpha' })).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(onSelectCommand).toHaveBeenCalledExactlyOnceWith({ ...agents.items[0].actions![0], submit: true })
  })

  it('keeps the focused menu button in sync with arrow keys, Enter and Escape', async () => {
    const user = userEvent.setup()
    const onSelectCommand = vi.fn()
    setup({ text: '/a2a', commandMenu: agents, onSelectCommand })
    await user.tab()
    await user.tab()
    expect(screen.getByRole('button', { name: '检查 writer' })).toHaveFocus()
    await user.keyboard('{ArrowRight}')
    expect(screen.getByRole('button', { name: '停用 writer' })).toHaveFocus()
    await user.keyboard('{Enter}')
    expect(onSelectCommand).toHaveBeenCalledWith({ ...agents.items[1].actions![1], submit: true })
    await user.keyboard('{ArrowDown}')
    expect(screen.getByRole('button', { name: '配置示例' })).toHaveFocus()
    await user.keyboard('{Escape}')
    expect(screen.getByRole('textbox')).toHaveFocus()
    expect(screen.queryByRole('group')).not.toBeInTheDocument()
  })

  it('blocks menu clicks while a clipboard image is being attached', async () => {
    let finish!: () => void
    const onSelectCommand = vi.fn()
    setup({ text: '/a2a', commandMenu: agents, onSelectCommand, onPasteImages: () => new Promise(resolve => { finish = resolve }) })
    fireEvent.paste(screen.getByRole('textbox'), {
      clipboardData: { items: [{ kind: 'file', type: 'image/png', getAsFile: () => new File(['png'], 'test.png', { type: 'image/png' }) }] },
    })
    const action = screen.queryByRole('button', { name: '启用 alpha' })
    if (action) fireEvent.click(action)
    expect(onSelectCommand).not.toHaveBeenCalled()
    finish()
    await waitFor(() => expect(screen.getByRole('textbox')).toBeEnabled())
  })

  it.each([{ isComposing: true }, { keyCode: 229 }])('does not submit an IME confirmation %j', (composition) => {
    const onSend = vi.fn()
    const onSelectCommand = vi.fn()
    setup({ text: '中文', onSend, onSelectCommand })
    fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Enter', ...composition })
    expect(onSend).not.toHaveBeenCalled()
    expect(onSelectCommand).not.toHaveBeenCalled()
  })

  it('submits once when Enter is held down', () => {
    const { props } = setup({ text: 'hello' })
    const input = screen.getByRole('textbox')
    fireEvent.keyDown(input, { key: 'Enter' })
    fireEvent.keyDown(input, { key: 'Enter', repeat: true })
    expect(props.onSend).toHaveBeenCalledTimes(1)
  })

  it('renders textarea and send button', () => {
    setup()
    expect(screen.getByRole('textbox')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: /发送/ })).toBeInTheDocument()
  })

  it('calls onSend when Enter is pressed', () => {
    const onSend = vi.fn()
    setup({ text: 'hello', onSend })

    const textarea = screen.getByRole('textbox')
    fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: false })

    expect(onSend).toHaveBeenCalledTimes(1)
  })

  it('does not call onSend when Shift+Enter is pressed', () => {
    const onSend = vi.fn()
    setup({ text: 'hello', onSend })

    const textarea = screen.getByRole('textbox')
    fireEvent.keyDown(textarea, { key: 'Enter', shiftKey: true })

    expect(onSend).not.toHaveBeenCalled()
  })

  it('disables send button when text is empty', () => {
    setup({ text: '' })
    expect(screen.getByRole('button', { name: /发送/ })).toBeDisabled()
  })

  it('enables send button when text is non-empty', () => {
    setup({ text: 'hello' })
    expect(screen.getByRole('button', { name: /发送/ })).not.toBeDisabled()
  })

  it('shows stop button when busy', () => {
    setup({ busy: true })
    expect(screen.getByRole('button', { name: /停止/ })).toBeInTheDocument()
    expect(screen.queryByRole('button', { name: /发送/ })).toBeNull()
  })

  it('calls onStop when stop button is clicked', () => {
    const onStop = vi.fn()
    setup({ busy: true, onStop })

    fireEvent.click(screen.getByRole('button', { name: /停止/ }))
    expect(onStop).toHaveBeenCalledTimes(1)
  })

  it('disables textarea when busy', () => {
    setup({ busy: true })
    expect(screen.getByRole('textbox')).toBeDisabled()
  })

  it('calls onChange and onTextareaChange when typing', () => {
    const onChange = vi.fn()
    const onTextareaChange = vi.fn()
    setup({ onChange, onTextareaChange })

    const textarea = screen.getByRole('textbox')
    fireEvent.change(textarea, { target: { value: 'hi' } })

    expect(onChange).toHaveBeenCalledWith('hi')
    expect(onTextareaChange).toHaveBeenCalledTimes(1)
  })

  it('offers only the actions for each agent, on one row, by pointer and keyboard', () => {
    const onSelectCommand = vi.fn()
    const check = { label: '检查', value: '/a2a check reviewer' }
    const disable = { label: '停用', value: '/a2a disable reviewer' }
    const enable = { label: '启用', value: '/a2a enable writer' }
    setup({ text: '/a2a', onSelectCommand, commandMenu: { title: 'A2A', items: [
      { label: 'reviewer', value: check.value, tag: '已启用', actions: [check, disable] },
      { label: 'writer', value: enable.value, tag: '已停用', actions: [enable] },
    ] } })
    const reviewer = within(screen.getByRole('group', { name: 'reviewer' }))
    const writer = within(screen.getByRole('group', { name: 'writer' }))
    expect(reviewer.getAllByRole('button')).toHaveLength(2)
    expect(writer.getAllByRole('button')).toHaveLength(1)
    fireEvent.click(reviewer.getByRole('button', { name: '检查 reviewer' }))
    expect(onSelectCommand).toHaveBeenLastCalledWith({ ...check, submit: true })
    const input = screen.getByRole('textbox')
    fireEvent.keyDown(input, { key: 'ArrowRight' })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(onSelectCommand).toHaveBeenLastCalledWith({ ...disable, submit: true })
    fireEvent.keyDown(input, { key: 'ArrowDown' })
    fireEvent.keyDown(input, { key: 'Enter' })
    expect(onSelectCommand).toHaveBeenLastCalledWith({ ...enable, submit: true })
  })

  it('selects command menu items with the keyboard instead of sending text', () => {
	const onSend = vi.fn()
	const onSelectCommand = vi.fn()
	const items = [
	  { value: '/model fast', label: 'fast', submit: true },
	  { value: '/model deep', label: 'deep', description: 'More reasoning', submit: true },
	]
	setup({ text: '/model', onSend, onSelectCommand, commandMenu: { title: 'Models', items } })

	const textarea = screen.getByRole('textbox')
	fireEvent.keyDown(textarea, { key: 'ArrowDown' })
	fireEvent.keyDown(textarea, { key: 'Enter' })

	expect(onSelectCommand).toHaveBeenCalledWith(items[1])
	expect(onSend).not.toHaveBeenCalled()
  })

  it('closes the command menu with Escape', () => {
	setup({ commandMenu: { title: 'Commands', items: [{ value: '/model', label: '/model' }] } })
	expect(screen.getByText('Commands')).toBeInTheDocument()
	fireEvent.keyDown(screen.getByRole('textbox'), { key: 'Escape' })
	expect(screen.queryByText('Commands')).toBeNull()
  })

  it('routes pasted clipboard images to the attachment handler', async () => {
    const onPasteImages = vi.fn().mockResolvedValue(undefined)
    setup({ text: 'look ', onPasteImages })
    const image = new File(['png'], 'shot.png', { type: 'image/png' })
    const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
    textarea.setSelectionRange(5, 5)

    fireEvent.paste(textarea, {
      clipboardData: {
        items: [{ kind: 'file', type: 'image/png', getAsFile: () => image }],
      },
    })

    expect(onPasteImages).toHaveBeenCalledWith([image], 5, 5)
    await waitFor(() => expect(screen.getByText(/可粘贴图片/)).toBeInTheDocument())
  })

  it('removes an image placeholder atomically with Backspace', () => {
    const onChange = vi.fn()
    const marker = '[Image #1]'
    setup({
      text: marker,
      onChange,
      imageAttachments: [{ label: marker, path: '/tmp/paste.png' }],
    })
    const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
    textarea.setSelectionRange(marker.length, marker.length)

    fireEvent.keyDown(textarea, { key: 'Backspace' })

    expect(onChange).toHaveBeenCalledWith('')
  })

  it('deletes the entire second occurrence of a referenced image marker', () => {
    const label = '[Image #1]'
    const text = label + ' then ' + label
    const { props } = setup({ text, imageAttachments: [{ label, path: '/draft.png' }] })
    const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
    textarea.setSelectionRange(text.length, text.length)
    fireEvent.keyDown(textarea, { key: 'Backspace' })
    expect(props.onChange).toHaveBeenCalledWith(label + ' then ')
  })

  it.each(['Backspace', 'Delete'])('deletes the entire selection spanning attachments on %s', key => {
    const first = '[Image #1]', second = '[Image #2]'
    const text = 'keep ' + first + ' between ' + second + ' tail'
    const { props } = setup({ text, imageAttachments: [
      { label: first, path: '/a.png' }, { label: second, path: '/b.png' },
    ] })
    const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
    textarea.setSelectionRange(text.indexOf(first) + 2, text.indexOf(second) + 3)
    fireEvent.keyDown(textarea, { key })
    expect(props.onChange).toHaveBeenCalledWith('keep  tail')
  })

  it('replaces text selected from inside an attachment when typing on the keyboard', async () => {
    const label = '[Image #1]'
    const text = 'A' + label + ' and B'
    const { props } = setup({ text, imageAttachments: [{ label, path: '/draft.png' }] })
    const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
    textarea.focus()
    textarea.setSelectionRange(3, text.length - 1)
    await userEvent.keyboard('x')
    expect(props.onChange).toHaveBeenCalledWith('AxB')
  })

  it.each(['deleteContentBackward', 'deleteContentForward'])('removes an adjacent attachment on native %s', inputType => {
    const label = '[Image #1]'
    const { props } = setup({ text: 'A' + label + 'B', imageAttachments: [{ label, path: '/draft.png' }] })
    const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
    const cursor = inputType === 'deleteContentBackward' ? 1 + label.length : 1
    textarea.setSelectionRange(cursor, cursor)
    const event = new InputEvent('beforeinput', { cancelable: true, inputType })
    fireEvent(textarea, event)
    expect(event.defaultPrevented).toBe(true)
    expect(props.onChange).toHaveBeenCalledWith('AB')
  })

  it('replaces the whole image placeholder when text is pasted across part of it', () => {
    const onChange = vi.fn()
    const marker = '[Image #1]'
    setup({
      text: marker,
      onChange,
      imageAttachments: [{ label: marker, path: '/tmp/paste.png' }],
    })
    const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
    textarea.setSelectionRange(2, 5)

    fireEvent.paste(textarea, {
      clipboardData: { items: [], getData: () => 'replacement' },
    })

    expect(onChange).toHaveBeenCalledWith('replacement')
  })

})

it('selects a server-provided mode without changing the input draft', () => {
 const onSelectMode = vi.fn()
 const { props } = setup({text: 'unfinished [Image #1]', imageAttachments: [{label: '[Image #1]', path: '/draft.png'}], interactionMode: {selected: 'standard', options: [{id: 'standard', label: 'Standard', description: 'Execute'}, {id: 'plan', label: 'Plan', description: 'Read only'}]}, onSelectMode})
 fireEvent.change(screen.getByRole('combobox', {name: '工作模式'}), {target: {value: 'plan'}})
 expect(onSelectMode).toHaveBeenCalledWith('plan')
 expect(props.onChange).not.toHaveBeenCalled()
 expect(props.onSend).not.toHaveBeenCalled()
 expect(screen.getByRole('textbox')).toHaveValue('unfinished [Image #1]')
})

it('locks sending and mode selection during a pending mode mutation', () => {
 const {props} = setup({text: 'draft', controlsLocked: true, interactionMode: {selected: 'plan', options: [{id: 'plan', label: 'Plan', description: 'Read only'}]}})
 expect(screen.getByRole('combobox')).toBeDisabled()
 expect(screen.getByRole('button', {name: /发送/})).toBeDisabled()
 fireEvent.keyDown(screen.getByRole('textbox'), {key: 'Enter'})
 expect(props.onSend).not.toHaveBeenCalled()
})

it('shows the actual one-shot Plan policy while the saved selection is Standard', () => {
 setup({busy: true, activeMode: 'plan*', interactionMode: {selected: 'standard', options: [{id: 'standard', label: 'Standard', description: 'Execute'}, {id: 'plan', label: 'Plan', description: 'Read only'}]}})
 expect(screen.getByRole('combobox')).toHaveValue('plan')
 expect(screen.getByRole('combobox')).toBeDisabled()
 expect(screen.getByRole('option', {name: 'Plan*'})).toBeInTheDocument()
})

it.each(['insertText', 'insertCompositionText'])('replaces the whole attachment on native %s', (inputType) => {
  const label = '[Image #1]'
  const { props } = setup({ text: label, imageAttachments: [{ label, path: '/draft.png' }] })
  const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
  textarea.setSelectionRange(2, 5)
  fireEvent(textarea, new Event('beforeinput', { cancelable: true }))
  expect(props.onChange).not.toHaveBeenCalled()
  const event = new InputEvent('beforeinput', { cancelable: true, inputType, data: '中' })
  fireEvent(textarea, event)
  expect(event.defaultPrevented).toBe(true)
  expect(props.onChange).toHaveBeenCalledWith('中')
})

it.each(['insertLineBreak', 'insertParagraph'])('preserves a newline replacing an attachment with %s', (inputType) => {
  const label = '[Image #1]'
  const { props } = setup({ text: 'A' + label + 'B', imageAttachments: [{ label, path: '/draft.png' }] })
  const textarea = screen.getByRole('textbox') as HTMLTextAreaElement
  textarea.setSelectionRange(3, 5)
  const event = new InputEvent('beforeinput', { cancelable: true, inputType, data: null })
  fireEvent(textarea, event)
  expect(event.defaultPrevented).toBe(true)
  expect(props.onChange).toHaveBeenCalledWith('A\nB')
})
