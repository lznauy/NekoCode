import { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react'
import { isHooksBrowserInput } from '../../lib/commandInput'
import { cn } from '../../lib/classnames'
import type { GUICommandMenu, GUIInteractionMode } from '../../lib/wails'
import type { SkillView } from '../../types/skills'
import type { ImageInputAttachment } from '../../hooks/useChat'

interface InputBarProps {
  text: string
  busy: boolean
  stopping?: boolean
  interactionMode?: GUIInteractionMode | null
  activeMode?: string
  controlsLocked?: boolean
  onSelectMode?: (id: string) => void
  skills?: SkillView[]
  selectedSkill?: string
  textareaRef: React.RefObject<HTMLTextAreaElement>
  onChange: (text: string) => void
  onSend: () => void
  onStop: () => void
  onTextareaChange: () => void
  onSelectSkill?: (name: string) => void
  onClearSkill?: () => void
  commandMenu?: GUICommandMenu | null
  onSelectCommand?: (item: GUICommandMenu['items'][number]) => void
  imageAttachments?: ImageInputAttachment[]
  onPasteImages?: (files: File[], start: number, end: number) => Promise<void>
}

export function InputBar({
  text,
  busy,
  stopping = false,
  interactionMode,
  activeMode = '',
  controlsLocked = false,
  onSelectMode,
  skills = [],
  selectedSkill,
  textareaRef,
  onChange,
  onSend,
  onStop,
  onTextareaChange,
  onSelectSkill,
  onClearSkill,
  commandMenu: availableMenu,
  onSelectCommand,
  imageAttachments = [],
  onPasteImages,
}: InputBarProps) {
	const [commandIndex, setCommandIndex] = useState(0)
	const [actionIndex, setActionIndex] = useState<number | null>(null)
	const [menuDismissed, setMenuDismissed] = useState(false)
	const [pastingImages, setPastingImages] = useState(false)
  const commandMenu = busy || controlsLocked || pastingImages ? null : availableMenu
  const shellRef = useRef<HTMLDivElement>(null)
  const menuRef = useRef<HTMLDivElement>(null)
  const [menuHeight, setMenuHeight] = useState(240)
  useLayoutEffect(() => {
    const element = shellRef.current
    if (!element || !commandMenu || menuDismissed) return
    const measure = () => setMenuHeight(Math.max(0, element.getBoundingClientRect().top - 60))
    measure()
    window.addEventListener('resize', measure)
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measure)
    observer?.observe(element)
    return () => { window.removeEventListener('resize', measure); observer?.disconnect() }
  }, [commandMenu, menuDismissed])
  useEffect(() => {
    const selected = menuRef.current?.querySelector<HTMLElement>('[data-command-selected="true"]')
    selected?.scrollIntoView?.({ block: 'nearest', inline: 'nearest' })
  }, [commandIndex, commandMenu, menuDismissed, menuHeight])

	useEffect(() => {
	  setCommandIndex(0)
	  setActionIndex(null)
	  setMenuDismissed(false)
	}, [commandMenu])
  const browseRoot = commandMenu?.browse_root
  const browsing = Boolean(browseRoot) || (!imageAttachments.length && isHooksBrowserInput(text))
  const detail = Boolean(browseRoot && text.trim().toLowerCase() !== browseRoot)
  const previousPage = useRef('')
  const returnFromBrowser = useCallback(() => {
    if (detail) previousPage.current = text.trim().toLowerCase()
    onChange(detail && browseRoot ? browseRoot : '')
    textareaRef.current?.focus()
  }, [browseRoot, detail, onChange, text, textareaRef])
  useEffect(() => {
    if (!commandMenu?.browse_root || detail || !previousPage.current) return
    const index = commandMenu.items.findIndex(row => row.value.toLowerCase() === previousPage.current)
    previousPage.current = ''
    if (index >= 0) setCommandIndex(index)
  }, [commandMenu, detail])
  const handleChange = useCallback(
    (e: React.ChangeEvent<HTMLTextAreaElement>) => {
      onChange(e.target.value)
      onTextareaChange()
    },
    [onChange, onTextareaChange],
  )

  const replaceAtomicSelection = useCallback((start: number, end: number, inserted: string) => {
    const range = expandImageSelection(text, imageAttachments, start, end)
    if (range.start === start && range.end === end) return false
    const next = text.slice(0, range.start) + inserted + text.slice(range.end)
    onChange(next)
    const textarea = textareaRef.current
    requestAnimationFrame(() => {
      const cursor = range.start + inserted.length
      textarea?.setSelectionRange(cursor, cursor)
      onTextareaChange()
    })
    return true
  }, [imageAttachments, onChange, onTextareaChange, text, textareaRef])

  function focusMenuButton(row: number, column: number) {
    menuRef.current?.querySelector<HTMLButtonElement>(`button[data-row="${row}"][data-column="${column}"]`)?.focus()
  }

  const navigateMenu = useCallback((event: React.KeyboardEvent<HTMLElement>, row: number, column: number | null, moveFocus: boolean) => {
    if (!commandMenu || menuDismissed || event.nativeEvent.isComposing || event.nativeEvent.keyCode === 229) return false
    if (event.key === 'Escape') {
      event.preventDefault()
      if (browseRoot) returnFromBrowser()
      else setMenuDismissed(true)
      if (moveFocus) textareaRef.current?.focus()
      return true
    }
    const items = commandMenu.items
    if (!items.length || event.shiftKey || event.ctrlKey || event.metaKey || event.altKey) return false
    let nextRow = row
    let nextColumn = 0
    if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
      nextRow = (row + (event.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length
    } else if (event.key === 'ArrowLeft' || event.key === 'ArrowRight') {
      const count = items[row]?.actions?.length ?? 0
      if (count < 2) return false
      nextColumn = ((column ?? 0) + (event.key === 'ArrowRight' ? 1 : -1) + count) % count
    } else {
      return false
    }
    event.preventDefault()
    setCommandIndex(nextRow)
    setActionIndex(nextColumn)
    if (moveFocus) focusMenuButton(nextRow, nextColumn)
    return true
  }, [commandMenu, menuDismissed, textareaRef, browseRoot, returnFromBrowser])

  function hoverCommandRow(index: number) {
    if (index !== commandIndex && !menuRef.current?.contains(document.activeElement)) {
      setCommandIndex(index)
      setActionIndex(null)
    }
  }

  const handleKeyDown = useCallback(
    (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
      if (busy || controlsLocked || pastingImages) return
      if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) return
	  const atomic = imageMarkerForKey(text, imageAttachments, e.currentTarget.selectionStart, e.currentTarget.selectionEnd, e.key)
	  if (atomic) {
		e.preventDefault()
		const textarea = e.currentTarget
		const next = text.slice(0, atomic.start) + text.slice(atomic.end)
		onChange(next)
		requestAnimationFrame(() => {
		  textarea.setSelectionRange(atomic.start, atomic.start)
		  onTextareaChange()
		})
		return
	  }
	  if (cursorInsideImageMarker(text, imageAttachments, e.currentTarget.selectionStart) && e.key.length === 1 && !e.ctrlKey && !e.metaKey) {
		e.preventDefault()
		return
	  }
	  const items = menuDismissed ? [] : (commandMenu?.items ?? [])
	  const rowIndex = Math.min(commandIndex, items.length - 1)
	  if (navigateMenu(e, rowIndex, actionIndex, false)) return
	  const row = items[rowIndex]
      if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault()
		if (row?.actions?.length && actionIndex === null) {
		  focusMenuButton(rowIndex, 0)
		  return
		}
		const action = row?.actions?.[actionIndex ?? 0]
		if (action) onSelectCommand?.({ ...action, submit: true })
		else if (row?.value) onSelectCommand?.(row)
		else if (!browsing) onSend()
      }
    },
	[busy, controlsLocked, pastingImages, browsing, commandIndex, actionIndex, commandMenu, imageAttachments, menuDismissed, navigateMenu, onChange, onSelectCommand, onSend, onTextareaChange, text],
  )

  const handlePaste = useCallback((e: React.ClipboardEvent<HTMLTextAreaElement>) => {
    const files = Array.from(e.clipboardData.items)
      .filter((item) => item.kind === 'file' && item.type.startsWith('image/'))
      .map((item) => item.getAsFile())
      .filter((file): file is File => file !== null)
    const start = e.currentTarget.selectionStart
    const end = e.currentTarget.selectionEnd
	const range = expandImageSelection(text, imageAttachments, start, end)
	if (files.length === 0 || !onPasteImages) {
	  if (range.start === start && range.end === end) return
	  e.preventDefault()
	  replaceAtomicSelection(start, end, e.clipboardData.getData('text/plain'))
	  return
	}
    e.preventDefault()
    setPastingImages(true)
    void onPasteImages(files, range.start, range.end).finally(() => {
      setPastingImages(false)
      requestAnimationFrame(onTextareaChange)
    })
  }, [imageAttachments, onPasteImages, onTextareaChange, replaceAtomicSelection, text])

  useEffect(() => {
    const textarea = textareaRef.current
    if (!textarea) return
    const handleBeforeInput = (event: InputEvent) => {
      if (!event.cancelable) return
      const type = event.inputType
      if (!type?.startsWith('insert') && !type?.startsWith('delete')) return
      const lineBreak = type === 'insertLineBreak' || type === 'insertParagraph'
      const inserted = lineBreak ? '\n' : (event.data ?? '')
      if (replaceAtomicSelection(textarea.selectionStart, textarea.selectionEnd, inserted)) {
        event.preventDefault()
      }
    }
    textarea.addEventListener('beforeinput', handleBeforeInput)
    return () => textarea.removeEventListener('beforeinput', handleBeforeInput)
  }, [replaceAtomicSelection, textareaRef])

  const displayMode = busy && activeMode ? activeMode.replace(/\*$/, '') : interactionMode?.selected
  const oneShotMode = busy && activeMode.endsWith('*')

  return (
    <div className="border-t border-border/50 bg-surface-2 px-5 pb-5 pt-3">
      <div ref={shellRef} className="relative mx-auto flex w-full max-w-[980px] flex-col gap-2 card-radius border border-border/60 bg-surface p-2.5 transition-colors focus-within:border-primary/70">
		{commandMenu && !menuDismissed && (
		  <div style={{ maxHeight: menuHeight }} className="absolute inset-x-0 bottom-full z-30 mb-2 flex flex-col overflow-hidden rounded-lg border border-border/60 bg-surface-2">
			<div className="flex shrink-0 items-center justify-between border-b border-border/50 px-3 py-2">
			  <span className="text-[11px] font-semibold tracking-wide text-text-2">{commandMenu.title || 'Commands'}</span>
			  {browseRoot ? (
                <span className="shrink-0 text-[11px] text-text-2">{detail ? 'Esc 返回' : '↑↓ 选择 · Enter 查看 · Esc 关闭'}</span>
              ) : <span className="text-[10px] text-text-3">↑↓ 选择 · {(commandMenu.items[commandIndex]?.actions?.length ?? 0) > 1 && '←→ 操作 · '}Enter {commandMenu.items[commandIndex]?.actions?.length && actionIndex === null ? '进入操作' : '确认'} · Esc 关闭</span>}
			</div>
			<div ref={menuRef} className="min-h-0 max-h-60 overflow-y-auto p-1.5"
			  onKeyDown={e => {
				const button = (e.target as HTMLElement).closest<HTMLButtonElement>('button[data-row]')
				if (!button) return
				if (e.key === 'Enter' && (e.repeat || e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229)) e.preventDefault()
				else navigateMenu(e, Number(button.dataset.row), Number(button.dataset.column), true)
			  }}>
			  {commandMenu.items.length === 0 ? (
				<div className="px-2 py-4 text-center text-[11px] text-text-3">{commandMenu.empty || '暂无可选项'}</div>
			  ) : commandMenu.items.map((item, index) => browseRoot && !item.value ? (
                <div key={item.label} data-command-selected={index === commandIndex}
                  className={cn('flex flex-wrap items-baseline gap-x-3 px-2.5 py-1.5', index === commandIndex && 'bg-primary/10')}>
                  <span className="break-all font-mono text-xs text-text">{item.label}</span>
                  <span className="text-[11px] text-text-2">{item.description}</span>
                </div>
              ) : item.actions?.length ? (
				<div key={item.value} role="group" aria-label={item.label} data-command-selected={index === commandIndex}
				  className={cn('flex items-center gap-2 rounded-md px-2.5 py-1.5', index === commandIndex && 'bg-primary/12')}
				  onMouseEnter={() => hoverCommandRow(index)}>
				  <span title={item.label} className="min-w-0 truncate font-mono text-xs font-medium text-primary">{item.label}</span>
				  <span className="shrink-0 text-[11px] text-text-2">{item.tag}</span>
				  <span title={item.description} className="min-w-0 flex-1 truncate text-[11px] text-text-3">{item.description}</span>
				  {item.actions.map((action, column) => (
					<button key={action.value} type="button" data-row={index} data-column={column} aria-label={`${action.label} ${item.label}`}
					  onFocus={() => { setCommandIndex(index); setActionIndex(column) }}
					  onClick={() => onSelectCommand?.({ ...action, submit: true })}
					  className={cn('shrink-0 whitespace-nowrap rounded px-2 py-1 text-[11px] hover:bg-surface-3 focus-visible:ring-1 focus-visible:ring-primary',
						index === commandIndex && column === actionIndex ? 'bg-primary/15 text-primary' : 'text-text-2')}>
					  {action.label}
					</button>
				  ))}
				</div>
			  ) : (
				<button
				  key={`${item.value}-${index}`}
				  type="button"
                  data-command-selected={index === Math.min(commandIndex, commandMenu.items.length - 1)}
				  data-row={index} data-column={0}
				  onFocus={() => { setCommandIndex(index); setActionIndex(0) }}
				  onMouseEnter={() => hoverCommandRow(index)}
				  onClick={() => onSelectCommand?.(item)}
				  className={cn(
					'flex w-full items-start gap-3 rounded-md px-2.5 py-2 text-left transition-colors',
					index === commandIndex ? 'bg-primary/12 text-text' : 'text-text-2 hover:bg-surface-3',
				  )}
				>
				  <span className="min-w-36 font-mono text-[12px] font-medium text-primary">{item.label || item.value}</span>
				  {item.description && <span className="line-clamp-2 text-[11px] leading-4 text-text-3">{item.description}</span>}
				</button>
			  ))}
			</div>
		  </div>
		)}
        <textarea
          ref={textareaRef}
          value={text}
          onChange={handleChange}
          onKeyDown={handleKeyDown}
          onPaste={handlePaste}
          disabled={busy || controlsLocked || pastingImages}
          rows={1}
          placeholder={busy ? '正在处理...' : pastingImages ? '正在附加图片...' : '描述要修改、排查或构建的内容'}
          className="mx-1 my-0.5 max-h-[min(180px,30dvh)] min-h-[24px] w-full resize-none bg-transparent text-sm leading-[1.5] text-text outline-none placeholder:text-text-3 disabled:opacity-40"
        />
        <div className="flex min-h-[30px] items-center gap-2 px-1">
          {!!interactionMode?.options?.length && (
            <label className="inline-flex h-7 shrink-0 items-center gap-1 rounded-md bg-surface-2 px-2 text-[11px] text-primary">
              <span>Mode:</span>
              <select aria-label="工作模式" title={busy ? '当前任务结束后可切换模式' : '选择工作模式'}
                disabled={busy || controlsLocked} value={displayMode}
                onChange={event => onSelectMode?.(event.target.value)}
                className="max-w-28 bg-surface-2 text-[11px] outline-none focus-visible:ring-1 focus-visible:ring-primary disabled:opacity-60">
                {!interactionMode.options.some(option => option.id === displayMode) && <option value={displayMode}>{interactionMode.selected}?</option>}
                {interactionMode.options.map(option => <option key={option.id} value={option.id}>{option.label}{oneShotMode && option.id === displayMode ? '*' : ''}</option>)}
              </select>
            </label>
          )}
          <div className="group relative flex h-[30px] items-center">
            <button
              type="button"
              disabled={busy || controlsLocked}
              className={cn(
                'inline-flex h-7 max-w-[220px] items-center rounded-md px-2.5 text-[11px] font-medium leading-none transition-all active:scale-95',
                selectedSkill ? 'bg-primary/15 text-primary' : 'bg-surface-2 text-text-3 hover:bg-surface-3 hover:text-text',
              )}
            >
              <span className="truncate">{selectedSkill ? `Skill: ${selectedSkill}` : 'Skill'}</span>
            </button>
            <div className="invisible absolute bottom-full left-0 z-50 mb-1 max-h-72 w-72 overflow-y-auto pill-radius border border-border/70 bg-surface p-1 opacity-0 surface-shadow transition-all group-focus-within:visible group-focus-within:opacity-100 group-hover:visible group-hover:opacity-100">
              {selectedSkill && (
                <button
                  type="button"
                  disabled={busy || controlsLocked}
                  onClick={onClearSkill}
                  className="mb-1 block w-full rounded px-2 py-1.5 text-left text-[11px] text-danger hover:bg-danger/10"
                >
                  清除当前 Skill
                </button>
              )}
              {skills.map((skill) => (
                <button
                  key={skill.name}
                  type="button"
                  disabled={busy || controlsLocked}
                  onClick={() => onSelectSkill?.(skill.name)}
                  className="block w-full rounded px-2 py-1.5 text-left hover:bg-surface-3"
                >
                  <span className="block truncate text-[12px] font-medium text-text">{skill.name}</span>
                  <span className="line-clamp-1 text-[10px] text-text-3">{skill.description || skill.source}</span>
                </button>
              ))}
              {skills.length === 0 && (
                <div className="px-2 py-3 text-center text-[11px] text-text-3">暂无可用 skill</div>
              )}
            </div>
          </div>
          <span className="hidden h-7 items-center text-[10.5px] leading-none text-text-3 lg:inline-flex">
            {pastingImages ? '正在附加图片…' : 'Enter 发送 · Shift+Enter 换行 · 可粘贴图片'}
          </span>
          <span className="flex-1" />
          {busy ? (
            <button
              type="button"
              onClick={onStop}
              disabled={stopping}
              className="flex h-7 min-w-20 items-center justify-center gap-1.5 rounded-md bg-danger/90 px-3 text-[12.5px] font-medium leading-none text-white transition-all hover:bg-danger active:scale-95"
            >
              <span className="h-2.5 w-2.5 rounded-sm bg-white/90" /> {stopping ? '正在停止…' : '停止'}
            </button>
          ) : (
            <button
              type="button"
              onClick={browsing ? returnFromBrowser : onSend}
              disabled={controlsLocked || !text.trim() || pastingImages}
              className="flex h-7 min-w-20 items-center justify-center gap-1.5 rounded-md bg-primary px-3 text-[12.5px] font-semibold leading-none text-black transition-all hover:brightness-110 active:scale-95 disabled:cursor-default disabled:opacity-25 disabled:active:scale-100"
            >
              {browsing ? (detail ? '返回' : '关闭') : <>发送 <SendIcon /></>}
            </button>
          )}
        </div>
      </div>
    </div>
  )
}

function imageMarkerForKey(text: string, images: ImageInputAttachment[], selectionStart: number, selectionEnd: number, key: string) {
  if (key !== 'Backspace' && key !== 'Delete') return null
  for (const image of images) {
    const start = text.indexOf(image.label)
    if (start < 0) continue
    const end = start + image.label.length
    const selected = selectionStart < end && selectionEnd > start
    const backward = selectionStart === selectionEnd && key === 'Backspace' && selectionStart > start && selectionStart <= end
    const forward = selectionStart === selectionEnd && key === 'Delete' && selectionStart >= start && selectionStart < end
    if (selected || backward || forward) return { start, end }
  }
  return null
}

function cursorInsideImageMarker(text: string, images: ImageInputAttachment[], cursor: number): boolean {
  return images.some((image) => {
    const start = text.indexOf(image.label)
    return start >= 0 && cursor > start && cursor < start + image.label.length
  })
}

function expandImageSelection(text: string, images: ImageInputAttachment[], selectionStart: number, selectionEnd: number) {
  let start = selectionStart
  let end = selectionEnd
  for (const image of images) {
    const markerStart = text.indexOf(image.label)
    if (markerStart < 0) continue
    const markerEnd = markerStart + image.label.length
    const overlaps = start < markerEnd && end > markerStart
    const inside = start === end && start > markerStart && start < markerEnd
    if (overlaps || inside) {
      start = Math.min(start, markerStart)
      end = Math.max(end, markerEnd)
    }
  }
  return { start, end }
}

function SendIcon() {
  return (
    <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" aria-hidden>
      <path d="m22 2-7 20-4-9-9-4Z" />
      <path d="M22 2 11 13" />
    </svg>
  )
}
