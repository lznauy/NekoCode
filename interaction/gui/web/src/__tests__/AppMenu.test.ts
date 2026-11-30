import {act,render,screen,fireEvent,waitFor} from '@testing-library/react';
import {createElement,forwardRef} from 'react';
import {it,expect,vi} from 'vitest';
import App from '../App';
const state=vi.hoisted(()=>({listeners:new Map<string,Set<Function>>(),list:vi.fn().mockResolvedValue([]),load:vi.fn(),currentHistory:vi.fn().mockResolvedValue({}),follow:vi.fn(),menu:vi.fn(),send:vi.fn()}));
function emit(name:string,payload:unknown){for(const cb of state.listeners.get(name)??[])cb(payload)}
vi.mock('../lib/wails.ts',()=>({
 safeEventsOn:(e:string,f:Function)=>{if(!state.listeners.has(e))state.listeners.set(e,new Set());state.listeners.get(e)!.add(f);return()=>state.listeners.get(e)?.delete(f)},
 safeListSessions:()=>state.list(),safeNewSession:async()=>{for(const cb of state.listeners.get('session:changed')??[])cb({id:'draft',reason:'new',changedId:'draft',currentChanged:true,messages:[]});return{id:'draft'}},safeLoadSession:(id:string,initial:boolean)=>state.load(id,initial),safeCurrentSessionHistory:()=>state.currentHistory(),safeDeleteSession:vi.fn(),
 safeInteractionMode:async()=>null,safeSetInteractionMode:vi.fn(),safeGetConfig:async()=>null,safeSkillManagementView:async()=>null,safeCurrentModel:async()=>'',safeCommandMenu:(input:string, owner?:string)=>state.menu(input, owner),
 safeSendMessage:(input:string,_images:unknown,owner:string,submissionID:string)=>{state.send(input,owner,submissionID);return Promise.resolve()},safeAbort:vi.fn(),safeDeleteClipboardImage:async()=>{},safeSaveClipboardImage:vi.fn(),safeClearSelectedSkill:vi.fn(),safeContextSnapshot:vi.fn(),safeQuit:vi.fn(),safeSelectSkill:vi.fn(),safeSwitchModel:vi.fn()
}));
vi.mock('../hooks/useTheme.ts',()=>({useTheme:()=>({theme:'dark',toggle:vi.fn()})}));
vi.mock('../hooks/useAutoScroll.ts',()=>({useAutoScroll:()=>({containerRef:{current:null},endRef:{current:null},follow:state.follow})}));
vi.mock('../components/session/index.ts',()=>({SessionSidebar:({onSwitch}:any)=>createElement('button',{onClick:()=>onSwitch('second')},'Switch session')}));
vi.mock('../components/layout/TopBar.tsx',()=>({TopBar:()=>null}));
vi.mock('../components/chat/MessageList.tsx',()=>({MessageList:forwardRef(()=>null)}));
vi.mock('../components/chat/EmptyState.tsx',()=>({EmptyState:()=>null}));
vi.mock('../components/settings/ConfigPanel.tsx',()=>({ConfigPanel:()=>null}));
vi.mock('../components/chat/ContextPanel.tsx',()=>({ContextPanel:()=>null}));
vi.mock('../components/settings/SkillPanel.tsx',()=>({SkillPanel:()=>null}));
it('menu selection must not submit an item for the previous input',async()=>{
state.menu.mockImplementation((input:string)=>input==='/index'?Promise.resolve({title:'Index',items:[{value:'/index rebuild',label:'Rebuild',submit:true}]}):new Promise(()=>{}));
render(createElement(App));await act(async()=>{});
const textbox=screen.getByRole('textbox');
fireEvent.change(textbox,{target:{value:'/index'}});
await waitFor(()=>expect(screen.getByText('Rebuild')).toBeTruthy());
fireEvent.change(textbox,{target:{value:'/model'}});
fireEvent.keyDown(textbox,{key:'Enter',code:'Enter'});
expect(state.send.mock.calls.some(([input]) => input === '/index rebuild')).toBe(false);
});


it('retires the open menu during a session switch and recovers it if the switch fails', async () => {
  let rejectSwitch!: (error: Error) => void
  state.load.mockReturnValueOnce(new Promise((_, reject) => { rejectSwitch = reject }))
  state.currentHistory.mockResolvedValueOnce({id: '', messages: []})
  const item = {value: '/a2a disable writer', label: '停用 writer', submit: true}
  state.menu.mockResolvedValue({title: 'A2A', items: [item]})
  render(createElement(App))
  const textbox = screen.getByRole('textbox')
  fireEvent.change(textbox, {target: {value: '/a2a'}})
  await screen.findByRole('button', {name: item.label})
  fireEvent.click(screen.getByRole('button', {name: 'Switch session'}))
  expect(screen.queryByRole('button', {name: item.label})).toBeNull()
  expect(textbox).toBeDisabled()
  await act(async () => rejectSwitch(new Error('cannot resume')))
  expect(await screen.findByRole('button', {name: item.label})).toBeEnabled()
  expect(textbox).toHaveValue('/a2a')
})

it('discards a late task list when a new session preserves the same input', async () => {
  let finishOld!: (menu: unknown) => void
  state.menu.mockReturnValueOnce(new Promise(resolve => { finishOld = resolve }))
    .mockResolvedValue({title: 'B tasks', items: [{label: 'task B', value: '/a2a status B', submit: true}]})
  render(createElement(App))
  const textbox = screen.getByRole('textbox')
  await waitFor(() => expect(textbox).toBeEnabled())
  fireEvent.change(textbox, {target: {value: '/a2a tasks'}})
  await waitFor(() => expect(state.menu).toHaveBeenLastCalledWith('/a2a tasks', ''))
  act(() => emit('session:changed', {id: 'second', reason: 'new', attachmentDraft: true, currentChanged: true}))
  await act(async () => finishOld({title: 'A tasks', items: [{label: 'task A', value: '/a2a status A', submit: true}]}))
  expect(screen.queryByText('task A')).toBeNull()
  expect(state.menu).toHaveBeenLastCalledWith('/a2a tasks', 'second')
  const task = await screen.findByRole('button', {name: 'task B'})
  await act(async () => { fireEvent.click(task) })
  expect(state.send).toHaveBeenLastCalledWith('/a2a status B', 'second', expect.any(String))
})

it.each([
  ['Enter', '/a2a status task-ref'],
  ['send button', 'Please review the draft in this chat'],
])('binds %s submission to the displayed session', async (via, input) => {
  state.menu.mockReturnValue(new Promise(() => {}))
  render(createElement(App))
  act(() => emit('session:changed', {id: 'first', reason: 'new', attachmentDraft: true, currentChanged: true}))
  const textbox = screen.getByRole('textbox')
  fireEvent.change(textbox, {target: {value: input}})
  // The other client's switch is committed but its UI event hasn't arrived.
  // Only the guarded bridge can reject the stale command.
  if (via === 'Enter') fireEvent.keyDown(textbox, {key: 'Enter', code: 'Enter'})
  else fireEvent.click(screen.getByRole('button', {name: '发送'}))
  await waitFor(() => expect(state.send).toHaveBeenLastCalledWith(input, 'first', expect.any(String)))
})

it('keeps the composer locked after the switch RPC until the new history arrives', async () => {
  state.menu.mockResolvedValue(null)
  state.load.mockResolvedValueOnce(null) // SelectSession publishes the switch history through an event.
  render(createElement(App))
  act(() => emit('session:changed', {id: 'first', reason: 'resume', messages: [{role: 'user', content: 'A'}]}))
  const textbox = screen.getByRole('textbox')
  fireEvent.change(textbox, {target: {value: 'follow up about A'}})
  await act(async () => { fireEvent.click(screen.getByRole('button', {name: 'Switch session'})) })
  expect(textbox).toBeDisabled()
  expect(screen.getByRole('button', {name: '发送'})).toBeDisabled()
  act(() => emit('session:changed', {id: 'second', reason: 'resume', messages: [{role: 'user', content: 'B'}]}))
  expect(textbox).toBeEnabled()
})

it('waits for initial history before accepting a draft that hydration would erase', async () => {
  let finish!: (messages: unknown[]) => void
  state.list.mockResolvedValueOnce([{id: 'first', msgCount: 1}])
  state.load.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  render(createElement(App))
  await waitFor(() => expect(state.load).toHaveBeenLastCalledWith('first', true))
  expect(screen.getByRole('textbox')).toBeDisabled()
  await act(async () => finish([{role: 'user', content: 'restored conversation'}]))
  const textbox = screen.getByRole('textbox')
  expect(textbox).toBeEnabled()
  fireEvent.change(textbox, {target: {value: '/a2a'}})
  expect(textbox).toHaveValue('/a2a')
})

it('keeps a rejected first draft after the newly allocated session is displayed', async () => {
  state.currentHistory.mockResolvedValueOnce({id: '', messages: []})
  render(createElement(App))
  const textbox = screen.getByRole('textbox')
  await waitFor(() => expect(textbox).toBeEnabled())
  fireEvent.change(textbox, {target: {value: 'retry me'}})
  fireEvent.click(screen.getByRole('button', {name: '发送'}))
  await waitFor(() => expect(state.send).toHaveBeenLastCalledWith('retry me', '', expect.any(String)))
  state.currentHistory.mockResolvedValueOnce({id: 'allocated', messages: []})
  await act(async () => {
    emit('agent:done', {error: 'session busy', rejectedSubmission: state.send.mock.lastCall![2]})
    emit('agent:status', {status: 'idle'})
  })
  expect(textbox).toHaveValue('retry me')
  fireEvent.click(screen.getByRole('button', {name: '发送'}))
  await waitFor(() => expect(state.send).toHaveBeenLastCalledWith('retry me', 'allocated', expect.any(String)))
})

it('recovers a missed switch from the current history and ignores a late copy of the event', async () => {
  state.load.mockResolvedValueOnce(null)
  const change = {id: 'second', sequence: 12, reason: 'resume', messages: [{role: 'user', content: 'B'}]}
  state.currentHistory.mockResolvedValue(change)
  render(createElement(App))
  act(() => emit('session:changed', {id: 'first', sequence: 10, reason: 'resume', messages: [{role: 'user', content: 'A'}]}))
  await act(async () => { fireEvent.click(screen.getByRole('button', {name: 'Switch session'})) })
  const textbox = screen.getByRole('textbox')
  expect(textbox).toBeDisabled()
  await waitFor(() => expect(textbox).toBeEnabled(), {timeout: 2200})
  fireEvent.change(textbox, {target: {value: '/a2a status B'}})
  act(() => emit('session:changed', change))
  act(() => emit('session:changed', {id: 'first', sequence: 11, reason: 'resume', messages: []}))
  expect(textbox).toHaveValue('/a2a status B')
  fireEvent.click(screen.getByRole('button', {name: '发送'}))
  await waitFor(() => expect(state.send).toHaveBeenLastCalledWith('/a2a status B', 'second', expect.any(String)))
})

it('uses the actual foreground session if reading the initial saved session fails', async () => {
  state.list.mockResolvedValueOnce([{id: 'unreadable', msgCount: 1}])
  state.load.mockRejectedValueOnce(new Error('cannot resume saved session'))
  state.currentHistory.mockResolvedValueOnce({}).mockResolvedValueOnce({id: 'actual', sequence: 9, messages: [{role: 'user', content: 'Current history'}]})
  state.menu.mockResolvedValue(null)
  render(createElement(App))
  await screen.findByText(/cannot resume saved session/)
  const textbox = screen.getByRole('textbox')
  await waitFor(() => expect(textbox).toBeEnabled())
  fireEvent.change(textbox, {target: {value: '/a2a status mine'}})
  fireEvent.click(screen.getByRole('button', {name: '发送'}))
  await waitFor(() => expect(state.send).toHaveBeenLastCalledWith('/a2a status mine', 'actual', expect.any(String)))
})

it('sends to the live draft on startup when the saved list contains older sessions', async () => {
  state.list.mockResolvedValueOnce([{id: 'archived', msgCount: 2}])
  state.currentHistory.mockResolvedValueOnce({id: 'live-draft', reason: 'resume', messages: []})
  state.menu.mockResolvedValue(null)
  render(createElement(App))
  const textbox = screen.getByRole('textbox')
  await waitFor(() => expect(textbox).toBeEnabled())
  fireEvent.change(textbox, {target: {value: 'continue the draft'}})
  fireEvent.click(screen.getByRole('button', {name: '发送'}))
  await waitFor(() => expect(state.send).toHaveBeenLastCalledWith('continue the draft', 'live-draft', expect.any(String)))
  expect(state.load).not.toHaveBeenCalledWith('archived', true)
})
