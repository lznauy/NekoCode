import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import { ActivityRow } from './ActivityRow'
import type { ToolStep } from '../../types/events'

describe('ActivityRow', () => {
  it('displays a tool whose name is also a JavaScript object property', () => {
    render(<ActivityRow messageId="m" toggleStep={vi.fn()} step={{
      id: 'special', toolName: '__proto__', args: '{}', status: 'done', isError: false, collapsed: false,
    }} />)
    expect(screen.getByText('__proto__')).toBeInTheDocument()
  })

  it('shows the write failure when the proposed diff is still present', () => {
    render(<ActivityRow messageId="m" toggleStep={vi.fn()} step={{
      id: 'w', toolName: 'write', args: '{}', status: 'error', isError: true, collapsed: false,
      preview: '[write file.go]\n+1:replacement', output: 'read-only file system',
    }} />)
    expect(screen.getByText('read-only file system')).toBeInTheDocument()
    expect(screen.queryByText(/replacement/)).toBeNull()
  })

  it.each([
    ['{"command":"","target":"release"}', 'command: "", target: "release"'],
    ['path=notes,oldString=hello', 'path: "notes", oldString: "hello"'],
  ])('keeps all arguments visible for a custom tool using common field names', (args, expected) => {
    render(<ActivityRow messageId="m" toggleStep={vi.fn()} step={{
      id: 'lookup', toolName: 'mcp__server__lookup', args, status: 'done', isError: false, collapsed: false,
    }} />)
    expect(screen.getByText(expected)).toBeInTheDocument()
  })

  it.each(['preview', 'output'] as const)('shows gofmt diagnostics alongside the committed edit in %s', (field) => {
    const diagnostic = "gofmt: example.go:2:6: expected 'IDENT'\nexample.go:3:1: expected ')'"
    render(<ActivityRow messageId="m" toggleStep={vi.fn()} step={{
      id: 'e', toolName: 'edit', args: '{}', status: 'done', isError: false, collapsed: false,
      [field]: '[example.go#TAG]\n-2:func main() {}\n+2:func (\n---\n*2:func (\n' + diagnostic,
    }} />)
    expect(screen.getByRole('table')).toHaveTextContent('func (')
    expect(screen.getByText(/gofmt: example\.go/).textContent).toBe(diagnostic)
  })

  it('renders edit failure output as an error message', () => {
    const step: ToolStep = {
      id: 'edit-1',
      toolName: 'edit',
      args: 'path=/tmp/file.go,oldString=missing,newString=next',
      output: 'oldString was not found',
      status: 'error',
      isError: true,
      collapsed: false,
    }

    const toggleStep = vi.fn()

    render(<ActivityRow messageId="message" step={step} toggleStep={toggleStep} />)

    expect(screen.getByText('oldString was not found')).toBeInTheDocument()
    expect(screen.queryByRole('table')).toBeNull()
  })

  it('renders edit output as a diff table', () => {
    const step: ToolStep = {
      id: 'edit-success',
      toolName: 'edit',
      args: 'path=/tmp/file.go,oldString=changed,newString=original',
      output: '[/tmp/file.go#TAG]\n-1:changed\n+1:original\n',
      status: 'done',
      isError: false,
      collapsed: false,
    }
    const toggleStep = vi.fn()

    render(<ActivityRow messageId="message" step={step} toggleStep={toggleStep} />)

    expect(screen.getByRole('table')).toBeInTheDocument()
    expect(screen.getByText('changed')).toBeInTheDocument()
    expect(screen.getByText('original')).toBeInTheDocument()
  })

  it('calls toggleStep when the expand/collapse button is clicked', async () => {
    const step: ToolStep = {
      id: 'bash-1',
      toolName: 'shell',
      args: 'command=echo hello',
      output: 'hello\nworld',
      status: 'done',
      isError: false,
      collapsed: false,
    }
    const toggleStep = vi.fn()

    render(<ActivityRow messageId="message" step={step} toggleStep={toggleStep} />)
    const button = screen.getByRole('button')
    await userEvent.click(button)

    expect(toggleStep).toHaveBeenCalledTimes(1)
    expect(toggleStep).toHaveBeenCalledWith('message', step)
    expect(button).toHaveAttribute('aria-expanded', 'true')
    expect(screen.getByText('完成')).toBeInTheDocument()
  })

  it('renders blocked tools as blocked instead of execution errors', () => {
    const step: ToolStep = {
      id: 'bash-blocked',
      toolName: 'shell',
      args: 'command=rm -rf /tmp/example',
      output: 'command was blocked by policy',
      status: 'blocked',
      isError: true,
      collapsed: false,
    }
    const toggleStep = vi.fn()

    render(<ActivityRow messageId="message" step={step} toggleStep={toggleStep} />)

    expect(screen.getByText('阻止')).toBeInTheDocument()
    expect(screen.queryByText('错误')).toBeNull()
    expect(screen.getByText('command was blocked by policy')).toBeInTheDocument()
  })

  it.each([
    ['nixos__search', 'nixos', 'search'],
    ['mcp__nixos__search', 'nixos', 'search'],
    ['mcp__user%2Fmy%5F%5Fserver%5F__%5Ffind%252F', 'user/my__server_', '_find%2F'],
    ['literal%25__lookup', 'literal%25', 'lookup'],
  ])('renders server, tool and output for %s', (toolName, server, method) => {
    const step: ToolStep = {
      id: 'mcp-1',
      toolName,
      args: '{"query":"flakes"}',
      output: 'flake documentation',
      status: 'done',
      isError: false,
      collapsed: false,
    }
    const toggleStep = vi.fn()

    render(<ActivityRow messageId="message" step={step} toggleStep={toggleStep} />)

    expect(screen.getByText(`MCP · ${server}`)).toBeInTheDocument()
    expect(screen.getByText(method)).toBeInTheDocument()
    expect(screen.getByText('query: "flakes"')).toBeInTheDocument()
    expect(screen.getByText('flake documentation')).toBeInTheDocument()
  })

  it('renders write completion with tag but no diff as plain text', () => {
    const step: ToolStep = {
      id: 'write-no-diff',
      toolName: 'write',
      args: 'path=/tmp/file.go,content=same',
      output: '[/tmp/file.go#TAG] Written (4 chars)',
      status: 'done',
      isError: false,
      collapsed: false,
    }
    const toggleStep = vi.fn()

    render(<ActivityRow messageId="message" step={step} toggleStep={toggleStep} />)

    expect(screen.getByText('[/tmp/file.go#TAG] Written (4 chars)')).toBeInTheDocument()
    expect(screen.queryByRole('table')).toBeNull()
  })

  it('renders write diff output as a diff table', () => {
    const step: ToolStep = {
      id: 'write-diff',
      toolName: 'write',
      args: 'path=/tmp/file.go,content=next',
      output: '[/tmp/file.go#TAG]\n[write /tmp/file.go]\n-1:old\n+1:next\n',
      status: 'done',
      isError: false,
      collapsed: false,
    }
    const toggleStep = vi.fn()

    render(<ActivityRow messageId="message" step={step} toggleStep={toggleStep} />)

    expect(screen.getByRole('table')).toBeInTheDocument()
    expect(screen.getByText('old')).toBeInTheDocument()
    expect(screen.getByText('next')).toBeInTheDocument()
    expect(screen.queryByText('[write /tmp/file.go]')).toBeNull()
  })

})
