import {act,render,renderHook,screen,fireEvent,waitFor} from '@testing-library/react';
import {createElement,forwardRef} from 'react';
import {it,expect,vi} from 'vitest';
import App from '../App';
const state=vi.hoisted(()=>({listeners:new Map<string,Set<Function>>(),load:vi.fn(),list:vi.fn().mockResolvedValue([]),select:vi.fn().mockResolvedValue(undefined),follow:vi.fn()}));
function emit(name:string,payload:unknown){for(const cb of state.listeners.get(name)??[])cb(payload)}
vi.mock('../lib/wails.ts',()=>({
 safeEventsOn:(e:string,f:Function)=>{if(!state.listeners.has(e))state.listeners.set(e,new Set());state.listeners.get(e)!.add(f);return()=>state.listeners.get(e)?.delete(f)},
 safeCurrentSessionHistory:async()=>({}),safeListSessions:()=>state.list(),safeNewSession:async()=>{for(const cb of state.listeners.get('session:changed')??[])cb({id:'draft',reason:'new',changedId:'draft',currentChanged:true,messages:[]});return{id:'draft'}},safeLoadSession:(id:string)=>state.load(id),safeDeleteSession:vi.fn(),
 safeInteractionMode:async()=>null,safeSetInteractionMode:vi.fn(),safeGetConfig:async()=>null,safeSkillManagementView:async()=>null,safeCurrentModel:async()=>'',safeCommandMenu:async()=>null,
 safeSendMessage:async()=>{},safeAbort:vi.fn(),safeDeleteClipboardImage:async()=>{},safeSaveClipboardImage:vi.fn(),safeClearSelectedSkill:vi.fn(),safeContextSnapshot:vi.fn(),safeQuit:vi.fn(),safeSelectSkill:state.select,safeSwitchModel:vi.fn()
}));
vi.mock('../hooks/useTheme.ts',()=>({useTheme:()=>({theme:'dark',toggle:vi.fn()})}));
vi.mock('../hooks/useAutoScroll.ts',()=>({useAutoScroll:()=>({containerRef:{current:null},follow:state.follow})}));
vi.mock('../components/session/index.ts',()=>({SessionSidebar:({onCreate,onDelete}:any)=>createElement('div',null,
  createElement('button',{onClick:onCreate},'Create'),
  createElement('button',{onClick:()=>onDelete('archived')},'Delete archived session'))}));
vi.mock('../components/layout/TopBar.tsx',()=>({TopBar:()=>null}));
vi.mock('../components/chat/MessageList.tsx',()=>({MessageList:forwardRef(()=>null)}));
vi.mock('../components/chat/EmptyState.tsx',()=>({EmptyState:()=>null}));
vi.mock('../components/settings/ConfigPanel.tsx',()=>({ConfigPanel:()=>null}));
vi.mock('../components/chat/ContextPanel.tsx',()=>({ContextPanel:()=>null}));
vi.mock('../components/settings/SkillPanel.tsx',()=>({SkillPanel:()=>null}));
vi.mock('../components/chat/InputBar.tsx',()=>({InputBar:({onSelectSkill,selectedSkill,controlsLocked}:any)=>createElement('button',{disabled:controlsLocked,onClick:()=>onSelectSkill('hunt')},'Selected:'+selectedSkill)}));
it('clears selected skill after new session resets backend skill',async()=>{
render(createElement(App));await act(async()=>{});
fireEvent.click(screen.getByRole('button',{name:'Selected:'}));
await act(async()=>{});
expect(screen.getByRole('button',{name:'Selected:hunt'})).toBeTruthy();
fireEvent.click(screen.getByRole('button',{name:'Create'}));
await act(async()=>{});
expect(screen.getByRole('button',{name:'Selected:'})).toBeTruthy();
});

it('ignores a skill selection acknowledgment from the previous session', async () => {
  let finish!: () => void;
  state.select.mockReturnValueOnce(new Promise<void>(resolve => { finish = resolve }));
  render(createElement(App)); await act(async () => {});
  act(() => emit('session:changed', {id:'old-draft',reason:'resume',currentChanged:true,messages:[]}));
  fireEvent.click(screen.getByRole('button', {name:'Selected:'}));
  expect(state.select).toHaveBeenCalledWith('hunt', 'old-draft');
  act(() => emit('session:changed', {id:'new-draft',reason:'new',currentChanged:true,messages:[]}));
  await act(async () => finish());
  expect(screen.getByRole('button', {name:'Selected:'})).toBeTruthy();
});

it('keeps the selected skill and scroll position when session metadata is renamed', async () => {
  render(createElement(App)); await act(async () => {});
  fireEvent.click(screen.getByRole('button', {name:'Selected:'}));
  await act(async () => {});
  const before = state.follow.mock.calls.length;
  act(() => emit('session:changed', {id:'current', reason:'rename', changedId:'current', currentChanged:false, messages:[]}));
  await act(async () => {});
  expect(screen.getByRole('button', {name:'Selected:hunt'})).toBeTruthy();
  expect(state.follow.mock.calls.length).toBe(before);
});

it('applies a pending skill selection after deleting another session', async () => {
  let finish!: () => void;
  state.select.mockReturnValueOnce(new Promise<void>(resolve => { finish = resolve }));
  render(createElement(App)); await act(async () => {});
  act(() => emit('session:changed', {id:'current', reason:'resume', currentChanged:true, messages:[]}));
  fireEvent.click(screen.getByRole('button', {name:'Selected:'}));
  expect(state.select).toHaveBeenCalledWith('hunt', 'current');
  fireEvent.click(screen.getByRole('button', {name:'Delete archived session'}));
  await act(async () => finish());
  expect(screen.getByRole('button', {name:'Selected:hunt'})).toBeTruthy();
});

it('locks the composer until the skill choice is acknowledged', async () => {
  let finish!: () => void
  state.select.mockReturnValueOnce(new Promise<void>(resolve => { finish = resolve }))
  render(createElement(App))
  const button = screen.getByRole('button', {name:'Selected:'})
  await waitFor(() => expect(button).toBeEnabled())
  fireEvent.click(button)
  expect(button).toBeDisabled()
  await act(async () => finish())
  expect(screen.getByRole('button', {name:'Selected:hunt'})).toBeEnabled()
})
