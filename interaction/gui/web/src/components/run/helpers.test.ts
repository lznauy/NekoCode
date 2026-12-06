import { describe, expect, it } from 'vitest'
import { compactArgs, editSummary, pathFromArgs } from './helpers'

describe('run helpers', () => {
  it('shows only the path for edit args formatted as key=value pairs', () => {
    const args = 'newString="next,value",oldString="old,value",path=/tmp/file.go,replaceAll=false'

    expect(compactArgs(args, 'edit')).toBe('/tmp/file.go')
    expect(pathFromArgs(args)).toBe('/tmp/file.go')
  })

  it('keeps bash command previews readable for key=value pairs', () => {
    expect(compactArgs('command=echo hello', 'shell')).toBe('echo hello')
  })

  it('preserves underscore-prefixed input keys in JSON and legacy previews', () => {
    expect(compactArgs('{"_id":7,"_preview":"hidden","_sub_callback":"private"}', 'lookup')).toBe('_id: 7')
    expect(compactArgs('__proto__=normal,_key=value,_preview=hidden', 'lookup')).toBe('__proto__: "normal", _key: "value"')
  })

  it('shows numeric arguments exactly even inside nested JSON', () => {
    const args = '{"ids":[9007199254740993,{"n":1e400}],"text":"x,}"}'
    expect(compactArgs(args, 'lookup')).toBe('ids: [9007199254740993,{"n":1e400}], text: "x,}"')
  })

  it('keeps Unicode characters intact at tool preview cutoffs', () => {
    const command = 'x'.repeat(116) + '🐈' + ' more'
    const text = 'x'.repeat(45) + '🐈' + ' more'
    for (const [args, tool] of [[command, 'shell'], [JSON.stringify({command}), 'shell'], [JSON.stringify({text}), 'lookup']]) {
      const preview = compactArgs(args, tool)
      expect(preview.endsWith('🐈…')).toBe(true)
    }
  })

  it('summarizes edit diffs from real diff rows only', () => {
    const content = [
      '[/tmp/file.go#TAG]',
      '[write /tmp/file.go]',
      'metadata: should not count',
      '-1:old',
      '+1:next',
      '---',
      '+notaline: ignored',
      '+2:trailer',
      '-x: ignored',
    ].join('\n')

    expect(editSummary(content)).toBe('+1 −1')
  })
})
