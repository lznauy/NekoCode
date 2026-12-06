import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { MessageItem } from './MessageItem'
import { mapDisplayMessage } from '../../hooks/useSessions'
import { api } from '../../../wailsjs/go/models'
import type { Msg } from '../../types/events'

const toggleStep = vi.fn()
const userMsg: Msg = { id: '1', role: 'user', text: 'Hello world', streaming: false }
const assistantMsg: Msg = { id: '2', role: 'assistant', text: 'Hi there', streaming: false }
const streamingMsg: Msg = { id: '4', role: 'assistant', text: 'Thinking...', streaming: true }

describe('MessageItem', () => {
  it.each([
    { kind: 'text', blocks: [] },
    { kind: 'tool run', blocks: [{ toolName: 'shell', callId: 'call', content: 'ok' }] },
  ])('displays the configured role name in restored $kind history', ({blocks}) => {
    const restored = api.DisplayMessage.createFrom({role: 'assistant', roleId: 'project/editor', roleDisplayName: '编辑', content: '回复', blocks})
    render(<MessageItem msg={mapDisplayMessage(restored)} toggleStep={toggleStep} />)
    expect(screen.getByText('编辑')).toBeInTheDocument()
  })
  it.each(['process', 'shell', 'task_batch'])('renders persisted %s output in a completed run', (toolName) => {
    const msg: Msg = { id: 'completed', role: 'assistant', text: 'finished', streaming: false, phase: 'ready', steps: [
      { id: 'execution', toolName, args: '', output: 'persistent execution output', status: 'done', isError: false, collapsed: false },
    ] }
    render(<MessageItem msg={msg} toggleStep={toggleStep} />)
    expect(screen.getByText('persistent execution output')).toBeInTheDocument()
  })

  it('counts only confirmed file changes in restored history', () => {
    const restored = api.DisplayMessage.createFrom({ role: 'assistant', blocks: [
      { callId: 'pwd', toolName: 'shell', args: 'pwd' },
      { callId: 'inspect', toolName: 'diff' },
      { callId: 'denied', toolName: 'write', isError: true },
      { callId: 'same', toolName: 'write', fileChanged: false },
      { callId: 'changed', toolName: 'edit', fileChanged: true },
    ] })
    render(<MessageItem msg={mapDisplayMessage(restored)} toggleStep={toggleStep} />)
    expect(screen.getByText('改动 1')).toBeInTheDocument()
  })

  it('labels a failed run in its header', () => {
    render(<MessageItem msg={{...assistantMsg, phase: 'ready', runFailed: true}} toggleStep={toggleStep} />)
    expect(screen.getByText('失败')).toBeInTheDocument()
    expect(screen.queryByText('完成')).toBeNull()
  })

  it('renders user message text in a bubble', () => {
    render(<MessageItem msg={userMsg} toggleStep={toggleStep} />)
    expect(screen.getByText('Hello world')).toBeInTheDocument()
  })

  it('renders assistant message text without run metadata', () => {
    render(<MessageItem msg={assistantMsg} toggleStep={toggleStep} />)
    expect(screen.getByText('Hi there')).toBeInTheDocument()
  })

  it('labels system history separately from assistant messages', () => {
    render(<MessageItem msg={{id:'notice', role:'system', text:'Session notice', streaming:false}} toggleStep={toggleStep} />)
    expect(screen.getByText('system')).toBeInTheDocument()
    expect(screen.getByText('Session notice')).toBeInTheDocument()
  })

  it('shows streaming glyph when assistant fallback is streaming', () => {
    render(<MessageItem msg={streamingMsg} toggleStep={toggleStep} />)
    // StreamGlyph renders a filled "●" text node while streaming.
    expect(screen.getByText('●')).toBeInTheDocument()
  })

  it('does not show streaming glyph when not streaming', () => {
    render(<MessageItem msg={assistantMsg} toggleStep={toggleStep} />)
    expect(screen.queryByText('●')).toBeNull()
  })

  it.each(['', 'ts'])('copies fenced code exactly with language %j and keeps inline code separate', async lang => {
    const writeText = vi.fn().mockResolvedValue(undefined)
    Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText } })
    const text = ['Inline `value`', '', '```' + lang, '  first', '', 'last', '', '```'].join('\n')
    const { container } = render(<MessageItem msg={{...assistantMsg, text}} toggleStep={toggleStep} />)
    fireEvent.click(screen.getByRole('button', {name: '复制'}))
    await screen.findByText('已复制')
    expect(writeText).toHaveBeenCalledWith('  first\n\nlast\n')
    expect(screen.getByText('value').closest('pre')).toBeNull()
    expect(container.querySelector('pre pre')).toBeNull()
  })

  it('renders markdown content', () => {
    const mdMsg: Msg = { id: '5', role: 'assistant', text: '**bold** and `code`', streaming: false }
    render(<MessageItem msg={mdMsg} toggleStep={toggleStep} />)
    expect(screen.getByText('bold')).toBeInTheDocument()
    expect(screen.getByText('code')).toBeInTheDocument()
  })

  it('renders markdown image URLs as text instead of remote images', () => {
    const url = 'https://p3-aiop-sign.byteimg.com/tos-cn-i-vuqhorh59i/example.jpg?x-expires=1784486738&x-signature=test'
    const mdMsg: Msg = { id: '7', role: 'assistant', text: `![generated](${url})`, streaming: false }
    const { container } = render(<MessageItem msg={mdMsg} toggleStep={toggleStep} />)

    expect(container.querySelector('img')).toBeNull()
    expect(screen.getByText(`generated: ${url}`)).toBeInTheDocument()
  })

  it('renders RunCard when assistant message has Run metadata (steps)', () => {
    const runMsg: Msg = {
      id: '6',
      role: 'assistant',
      text: 'hello',
      streaming: true,
      phase: 'thinking',
      steps: [],
    }
    const { container } = render(<MessageItem msg={runMsg} toggleStep={toggleStep} />)
    // RunCard shows an active phase label and a rotating spinner glyph while streaming.
    // eslint-disable-next-line testing-library/no-container
    expect(container.querySelector('svg.animate-spin')).toBeTruthy()
    expect(screen.getByText('思考中')).toBeInTheDocument()
  })
})
