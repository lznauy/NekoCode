import {act,render,screen,fireEvent,waitFor} from '@testing-library/react';
import {createElement,forwardRef} from 'react';
import {it,expect,vi} from 'vitest';
import App from '../App';
const state=vi.hoisted(()=>({listeners:new Map<string,Set<Function>>(),load:vi.fn(),follow:vi.fn(),model:'p|old',config:vi.fn(),skills:vi.fn()}));
function emit(name:string,payload:unknown){for(const cb of state.listeners.get(name)??[])cb(payload)}
vi.mock('../lib/wails.ts',()=>({
 safeEventsOn:(e:string,f:Function)=>{if(!state.listeners.has(e))state.listeners.set(e,new Set());state.listeners.get(e)!.add(f);return()=>state.listeners.get(e)?.delete(f)},
 safeCurrentSessionHistory:async()=>({}),safeListSessions:async()=>[],safeNewSession:async()=>{for(const cb of state.listeners.get('session:changed')??[])cb({id:'draft',reason:'new',changedId:'draft',currentChanged:true,messages:[]});return{id:'draft'}},safeLoadSession:(id:string)=>state.load(id),safeDeleteSession:vi.fn(),
 safeInteractionMode:async()=>null,safeSetInteractionMode:vi.fn(),isWailsEnvironment:()=>true,safeRefreshSkillManagement:async()=>({skills:[{name:'rescanned-tool',sourceKind:'local'}],mcp:[]}),safeGetConfig:async()=>state.config(),safeSkillManagementView:async()=>state.skills(),safeCurrentModel:async()=>state.model,safeCommandMenu:async()=>null,
 safeSendMessage:async()=>{state.model='p|new'},safeAbort:vi.fn(),safeDeleteClipboardImage:async()=>{},safeSaveClipboardImage:vi.fn(),safeClearSelectedSkill:vi.fn(),safeContextSnapshot:vi.fn(),safeQuit:vi.fn(),safeSelectSkill:vi.fn(),safeSwitchModel:vi.fn()
}));
vi.mock('../hooks/useTheme.ts',()=>({useTheme:()=>({theme:'dark',toggle:vi.fn()})}));
vi.mock('../hooks/useAutoScroll.ts',()=>({useAutoScroll:()=>({containerRef:{current:null},follow:state.follow})}));
vi.mock('../components/session/index.ts',()=>({SessionSidebar:({onCreate}:any)=>createElement('button',{onClick:onCreate},'Create')}));
vi.mock('../components/layout/TopBar.tsx',()=>({TopBar:({model,models,onOpenSkills}:any)=>createElement('div',{},createElement('button',{onClick:onOpenSkills},'open skills'),createElement('span',{},'model:'+model),createElement('span',{},'choices:'+models.map((m: {name:string})=>m.name).join(',')))}));
vi.mock('../components/chat/MessageList.tsx',()=>({MessageList:forwardRef(()=>null)}));
vi.mock('../components/chat/EmptyState.tsx',()=>({EmptyState:()=>null}));
vi.mock('../components/settings/ConfigPanel.tsx',()=>({ConfigPanel:({onSaved}:any)=>createElement('button',{onClick:onSaved},'finish config save')}));
vi.mock('../components/chat/ContextPanel.tsx',()=>({ContextPanel:()=>null}));

it('model command must refresh the visible current model',async()=>{
render(createElement(App));await waitFor(()=>expect(screen.getByText('model:p / old')).toBeTruthy());
const textbox=screen.getByRole('textbox');
fireEvent.change(textbox,{target:{value:'/model new'}});
await act(async()=>{});
fireEvent.keyDown(textbox,{key:'Enter',code:'Enter'});
await act(async()=>{});
act(()=>{emit('agent:system',{content:'Switched to new'});emit('agent:done',{output:'',error:''});emit('agent:status',{status:'idle'})});
await act(async()=>{});
expect(screen.queryByText('model:p / new')).not.toBeNull();
});

it('clears the current model label when the runtime clears its selection', async () => {
  state.model = 'p|initial'
  render(createElement(App))
  await screen.findByText('model:p / initial')
  state.model = ''
  fireEvent.click(screen.getByRole('button', {name:'finish config save'}))
  await waitFor(() => expect(screen.getByText('model:')).toBeInTheDocument())
})

it('keeps refreshed model choices when an older configuration request completes last', async () => {
  let finish!: (value: unknown) => void
  state.config.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    .mockResolvedValueOnce({models:[{name:'current'}]})
  render(createElement(App))
  fireEvent.click(screen.getByRole('button', {name:'finish config save'}))
  await screen.findByText('choices:current')
  await act(async () => finish({models:[{name:'old'}]}))
  expect(screen.getByText('choices:current')).toBeInTheDocument()
})

it('keeps model choices available when the skill service returns an error', async () => {
  state.config.mockResolvedValueOnce({models:[{name:'current'}]})
  state.skills.mockRejectedValueOnce(new Error('skills unavailable'))
  render(createElement(App))
  expect(await screen.findByRole('alert')).toHaveTextContent('skills unavailable')
  expect(screen.getByText('choices:current')).toBeInTheDocument()
})

it('updates the chat skill picker after rescanning the workspace', async () => {
  state.skills.mockResolvedValue({skills:[], mcp:[]})
  render(createElement(App))
  fireEvent.click(screen.getByRole('button', {name:'open skills'}))
  const refresh = screen.getByRole('button', {name:'刷新'})
  await waitFor(() => expect(refresh).toBeEnabled())
  state.skills.mockResolvedValue({skills:[{name:'rescanned-tool',sourceKind:'local'}], mcp:[]})
  fireEvent.click(refresh)
  await screen.findByText('rescanned-tool')
  fireEvent.click(screen.getByRole('button', {name:'关闭技能管理'}))
  expect(await screen.findByRole('button', {name:/rescanned-tool/})).toBeInTheDocument()
})
