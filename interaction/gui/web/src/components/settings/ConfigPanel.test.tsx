import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ConfigPanel } from './ConfigPanel'
import type { ConfigView, ModelConfig } from '../../types/config'
import { GetSkillManagement, GetConfig, ResolveModelProfile, SaveConfig, MCPAuthorizationAction } from '../../../wailsjs/go/main/App'

const config: ConfigView = {
  path: '/tmp/config.json',
  exists: true,
  active: 'openai/main',
  auto_compact_percent: 80,
  providers: [{ name: 'openai', api_key: '', protocol: 'openai', models: [{ name: 'main', model: 'gpt-5', reasoning_effort: 'medium' }] }],
  models: [
    {
      name: 'openai/main',
      provider: 'openai',
      api_key: '',
      model: 'gpt-5',
      base_url: '',
      protocol: 'openai',
      reasoning_effort: 'medium',
      profile: { context_window: 400000, context_window_source: 'model', reasoning_efforts: ['minimal', 'low', 'medium', 'high'] },
    },
  ],
  image_gen_models: [
    {
      name: 'image',
      provider: 'jimeng',
      api_key: '',
      secret_key: '',
      model: 'jimeng_t2i_v31',
      base_url: '',
    },
  ],
  image_understand_models: [],
  mcp_servers: {},
  jev: { api_key: 'test-key', model: 'jev-test', keep_threshold: 0.4 },
}

vi.mock('../../../wailsjs/go/main/App', () => ({
  GetConfig: vi.fn(() => Promise.resolve(config)),
  GetSkillManagement: vi.fn(() => Promise.resolve({ skills: [], mcp: [{ name: 'mcp-1', url: 'https://example.com/mcp', source: '配置', enabled: true, status: 'auth_required' }] })),
  MCPAuthorizationAction: vi.fn(() => Promise.resolve()),
  SaveConfig: vi.fn((cfg: ConfigView) => Promise.resolve({ ...cfg, mcp_revisions: { 'mcp-1': 'saved-revision' } })),
  ResolveModelProfile: vi.fn((model: ModelConfig) => Promise.resolve(
    model.context_window
      ? { context_window: model.context_window, context_window_source: 'override', reasoning_efforts: ['minimal', 'low', 'medium', 'high'] }
      : model.model.includes('deepseek')
        ? { context_window: 1048576, context_window_source: 'model', reasoning_efforts: ['none', 'high', 'max'] }
        : { context_window: 400000, context_window_source: 'model', reasoning_efforts: ['minimal', 'low', 'medium', 'high'] },
  )),
}))

vi.mock('../../../wailsjs/runtime/runtime', () => ({
  EventsOn: vi.fn(() => () => {}),
  Quit: vi.fn(),
}))

describe('ConfigPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    ;(window as unknown as { go?: unknown }).go = {}
  })

  afterEach(() => {
    delete (window as unknown as { go?: unknown }).go
  })

  it('clears the previous draft if reopening the configuration fails', async () => {
    const props = { onClose: vi.fn(), onSaved: vi.fn() }
    const panel = render(<ConfigPanel open {...props} />)
    fireEvent.change(await screen.findByLabelText('自动压缩门限 (%)'), { target: { value: '65' } })
    panel.rerender(<ConfigPanel open={false} {...props} />)
    vi.mocked(GetConfig).mockRejectedValueOnce(new Error('config unavailable'))
    panel.rerender(<ConfigPanel open {...props} />)
    await screen.findByText('config unavailable')
    expect(screen.queryByLabelText('自动压缩门限 (%)')).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: '保存配置' })).toBeDisabled()
  })

  it('preserves omitted protocols when editing an unrelated setting', async () => {
    const legacy = {
      ...config,
      providers: config.providers.map(({ protocol: _, ...provider }) => provider),
      image_understand_models: [{ name: 'vision', provider: 'openai', model: 'vision', api_key: '' }],
    }
    vi.mocked(GetConfig).mockResolvedValueOnce(legacy as never)
    render(<ConfigPanel open onClose={vi.fn()} onSaved={vi.fn()} />)
    fireEvent.change(await screen.findByLabelText('自动压缩门限 (%)'), { target: { value: '65' } })
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.providers).toEqual(legacy.providers)
    expect(saved.image_understand_models).toEqual(legacy.image_understand_models)
  })

  it.each(['http', 'stdio'])('shows the merged MCP transport after saving (%s)', async (transport) => {
    const local = { enabled: false, command: 'notes' }
    const remote = { enabled: false, command: '', url: 'https://notes.example/mcp' }
    const toRemote = transport === 'http'
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { notes: toRemote ? local : remote } } as never)
    vi.mocked(SaveConfig).mockResolvedValueOnce({ ...config, mcp_servers: { notes: toRemote ? remote : local } } as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    expect(await screen.findByLabelText('连接方式')).toHaveValue(toRemote ? 'stdio' : 'http')
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await screen.findByText('已保存并应用')
    expect(screen.getByLabelText('连接方式')).toHaveValue(transport)
    if (toRemote) expect(screen.getByLabelText('MCP URL')).toHaveValue(remote.url)
    else expect(screen.queryByLabelText('MCP URL')).toBeNull()
  })

  it('keeps the remote editor open when its saved URL is cleared', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { notes: { url: 'https://notes.example/mcp', command: '' } } } as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    fireEvent.change(await screen.findByLabelText('MCP URL'), { target: { value: '' } })
    expect(screen.getByLabelText('连接方式')).toHaveValue('http')
    expect(screen.getByLabelText('MCP URL')).toHaveValue('')
  })

  it('saves the HTTP opt-in for an internal MCP hostname', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    await user.click(await screen.findByRole('button', { name: '添加 MCP 服务' }))
    await user.selectOptions(screen.getByLabelText('连接方式'), 'http')
    const checkbox = screen.getByRole('checkbox', { name: '允许此服务使用明文 HTTP' })
    expect(checkbox).not.toBeChecked()
    await user.type(screen.getByLabelText('MCP URL'), 'http://mcp.lan:3000/mcp')
    await user.click(checkbox)
    await user.click(screen.getByRole('button', { name: '保存配置' }))
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.mcp_servers?.['mcp-1']).toMatchObject({ url: 'http://mcp.lan:3000/mcp', allow_insecure_http: true })
  })

  it('preserves MCP arguments and environment when only model settings change', async () => {
    const docs = { command: 'docs', enabled: true, args: [' spaced ', ''], env: { TOKEN: ' value ' } }
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { docs } } as never)
    render(<ConfigPanel open onClose={vi.fn()} onSaved={vi.fn()} />)
    fireEvent.change(await screen.findByLabelText('自动压缩门限 (%)'), { target: { value: '65' } })
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    expect(vi.mocked(SaveConfig).mock.calls[0][0].mcp_servers?.docs).toEqual(docs)
  })

  it('accepts multiline arguments and environment variables as typed', async () => {
    const user = userEvent.setup()
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { docs: { command: 'docs', enabled: true } } } as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    await user.type(await screen.findByLabelText('Args（每行一个）'), 'first option{Enter}second')
    await user.type(screen.getByLabelText('Env（每行 KEY=VALUE）'), 'TEAM=one two{Enter}__proto__= value ')
    await user.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const server = vi.mocked(SaveConfig).mock.calls[0][0].mcp_servers?.docs
    expect(server?.args).toEqual(['first option', 'second'])
    expect(Object.entries(server?.env ?? {})).toEqual([['TEAM', 'one two'], ['__proto__', ' value ']])
  })

  it('preserves configured request headers when saving an existing MCP server', async () => {
    const server = { command: '', enabled: true, url: 'https://docs.example/mcp', headers: { 'X-Tenant': 'tenant' } }
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { docs: server } } as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    expect(await screen.findByText('/tmp/.mcp.json')).toBeInTheDocument()
    await screen.findByDisplayValue(server.url)
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    expect(vi.mocked(SaveConfig).mock.calls[0][0].mcp_servers?.docs.headers).toEqual(server.headers)
  })

  it('saves a remote MCP before starting OAuth and preserves advanced settings', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    await user.click(await screen.findByRole('button', { name: '添加 MCP 服务' }))
    await user.selectOptions(screen.getByLabelText('连接方式'), 'http')
    await user.type(screen.getByLabelText('MCP URL'), 'https://example.com/mcp')
    await user.click(screen.getByText('OAuth 高级设置'))
    await user.type(screen.getByLabelText('预注册 Client ID（可选）'), 'public-client')
    await user.click(screen.getByRole('button', { name: '保存并授权' }))
    await waitFor(() => expect(MCPAuthorizationAction).toHaveBeenCalledWith('mcp-1', 'login', 'saved-revision'))
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.mcp_servers?.['mcp-1']).toMatchObject({ url: 'https://example.com/mcp', command: '', oauth_client_id: 'public-client' })
    expect(vi.mocked(SaveConfig).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(MCPAuthorizationAction).mock.invocationCallOrder[0])
  })

  it('keeps the displayed OAuth revision when a save merges another change', async () => {
    const name = 'mcp-1'
    const server = { command: '', enabled: true, url: 'https://example.com/mcp', oauth_client_id: 'first' }
    const original = { ...config, mcp_servers: { [name]: server }, mcp_revisions: { [name]: 'original' } }
    vi.mocked(GetConfig).mockResolvedValueOnce(original as never)
    vi.mocked(SaveConfig).mockResolvedValueOnce({ ...original, mcp_revisions: { [name]: 'replacement' },
      mcp_servers: { [name]: { ...server, oauth_client_id: 'second' } } } as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    fireEvent.click(await screen.findByRole('button', { name: '保存并授权' }))
    await waitFor(() => expect(MCPAuthorizationAction).toHaveBeenCalledWith(name, 'login', 'original'))
  })

  it('rejects authorization when a project override has the same name and URL', async () => {
    const server = { command: '', enabled: true, url: 'https://example.com/mcp' }
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { docs: server } } as never)
    const readView = vi.mocked(GetSkillManagement)
    await readView.withImplementation(async () => ({
      skills: [], mcp: [{ ...server, name: 'docs', source: '/project/.nekocode/.mcp.json', status: 'auth_required' }],
    }) as never, async () => {
      render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
      fireEvent.click(await screen.findByRole('button', { name: '保存并授权' }))
      expect(await screen.findByText(/当前生效的服务与此配置不同，请检查同名项目配置/)).toBeInTheDocument()
      expect(MCPAuthorizationAction).not.toHaveBeenCalled()
    })
  })

  it('labels original provider effort as unconfirmed for the current service', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, models: [] } as never)
    vi.mocked(ResolveModelProfile).mockResolvedValueOnce({
      context_window: 400000, context_window_source: 'model',
      reasoning_efforts: ['low', 'high', 'max'], reasoning_source: 'origin',
      reasoning_reference: 'zhipuai/glm-5.3-flash',
    } as never)
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    expect(await screen.findByText('原厂参考（zhipuai/glm-5.3-flash），当前服务未确认')).toBeInTheDocument()
  })

  it('finishes resolving an edited model after leaving the models tab', async () => {
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    fireEvent.change(await screen.findByDisplayValue('gpt-5'), {target: {value: 'gpt-5-next'}})
    fireEvent.click(screen.getByRole('button', {name: '概览'}))
    const save = screen.getByRole('button', {name: '保存配置'})
    expect(save).toBeDisabled()
    await waitFor(() => expect(save).toBeEnabled())
    fireEvent.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
  })

  it('keeps focus while editing model name', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)

    const input = await screen.findByDisplayValue('main')
    await user.click(input)
    await user.type(input, '-dev')

    await waitFor(() => expect(input).toHaveValue('main-dev'))
    expect(document.activeElement).toBe(input)
    await user.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.active).toBe('openai/main-dev')
    expect(saved.jev).toEqual(config.jev)
  })

  it('resolves model defaults after the model id changes', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)

    const modelID = await screen.findByDisplayValue('gpt-5')
    await user.clear(modelID)
    await user.type(modelID, 'deepseek-v4-flash')

    await waitFor(() => expect(ResolveModelProfile).toHaveBeenLastCalledWith(expect.objectContaining({ model: 'deepseek-v4-flash' })))
    expect(ResolveModelProfile).toHaveBeenLastCalledWith(expect.not.objectContaining({ api_key: expect.anything() }))
    await waitFor(() => expect(screen.getByPlaceholderText('自动 · 1,048,576')).toBeInTheDocument())
    expect(screen.getByText('Auto（模型默认）')).toBeInTheDocument()
  })

  it('persists only an explicit per-model context override', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)

    const override = await screen.findByPlaceholderText('自动 · 400,000')
    await user.type(override, '96000')
    const save = screen.getByRole('button', { name: '保存配置' })
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)

    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.providers[0].models[0]).toMatchObject({ context_window: 96000 })
    expect(saved.providers[0].models[0]).not.toHaveProperty('profile')
  })

  it('adds and saves an image understanding model', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)

    await user.click(await screen.findByRole('button', { name: '添加理解模型' }))
    const modelIDs = screen.getAllByLabelText('模型 ID')
    await user.type(modelIDs[modelIDs.length - 1], 'gpt-5-mini')
    await user.click(screen.getByRole('button', { name: '保存配置' }))

    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.image_understand_models).toEqual([
      expect.objectContaining({ name: 'vision-1', protocol: 'openai', model: 'gpt-5-mini' }),
    ])
  })

  it('shares connection settings, preserves shorthand and updates both selections when a provider is renamed', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config,
      active: 'relay/model-a', compaction_model: 'relay/model-b',
      providers: [{ name: 'relay', base_url: 'https://example.com/v1', api_key: 'shared-key', protocol: 'openai', models: ['model-a', 'model-b'] }],
      models: ['model-a', 'model-b'].map((model) => ({ ...config.models[0], name: `relay/${model}`, model })),
    } as never)
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    const providerName = await screen.findByLabelText('服务名称')
    expect(screen.getAllByLabelText('API Key')).toHaveLength(1)
    await user.clear(providerName)
    await user.type(providerName, 'gateway')
    await user.clear(screen.getByLabelText('API Key'))
    await user.type(screen.getByLabelText('API Key'), 'replacement-key')
    const save = screen.getByRole('button', { name: '保存配置' })
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.providers).toEqual([{ name: 'gateway', base_url: 'https://example.com/v1', api_key: 'replacement-key', protocol: 'openai', models: ['model-a', 'model-b'] }])
    expect(saved.active).toBe('gateway/model-a')
    expect(saved.compaction_model).toBe('gateway/model-b')
  })

  it('keeps explicit protocol and vision overrides when the provider protocol changes', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config,
      providers: [{ ...config.providers[0], models: [{ name: 'main', model: 'gpt-5', protocol: 'openai', vision: false }] }],
    } as never)
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    await user.click(await screen.findByLabelText('默认协议'))
    await user.click(screen.getByRole('button', { name: 'anthropic' }))
    const save = screen.getByRole('button', { name: '保存配置' })
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.providers[0].protocol).toBe('anthropic')
    expect(saved.providers[0].models[0]).toMatchObject({ protocol: 'openai', vision: false })
  })

  it('rejects duplicate aliases inside a provider', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    await user.click(await screen.findByRole('button', { name: '添加模型' }))
    await user.type(screen.getAllByLabelText('模型 ID')[1], 'model-b')
    await user.type(screen.getAllByLabelText('模型别名（可选）')[1], 'main')
    expect(screen.getByText('模型名称重复：openai/main')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: '保存配置' })).toBeDisabled()
  })
  it('changing from inherited protocol to the identical explicit protocol remains saveable', async () => {
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    const save = await screen.findByRole('button', { name: '保存配置' })
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(await screen.findByLabelText('协议'))
    expect(ResolveModelProfile).not.toHaveBeenCalled()
    await user.click(screen.getAllByRole('button', { name: 'openai' }).slice(-1)[0])
    await waitFor(() => expect(save).toBeEnabled())
  })

  it('a temporary duplicate provider name does not switch the active connection', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config,
      active: 'first/main', compaction_model: 'first/main',
      providers: ['first', 'second'].map((name) => ({ name, api_key: `${name}-secret`, protocol: 'openai', models: [{name: 'main', model: 'gpt-5'}] })),
      models: ['first', 'second'].map((name) => ({ ...config.models[0], name: `${name}/main`, provider: name })),
    } as never)
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    await screen.findAllByLabelText('服务名称')
    const input = screen.getAllByLabelText('服务名称')[0]
    await user.clear(input)
    await user.type(input, 'second')
    await user.clear(input)
    await user.type(input, 'first')
    const save = screen.getByRole('button', { name: '保存配置' })
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.active).toBe('first/main')
    expect(saved.compaction_model).toBe('first/main')
  })

  it('changing an explicit protocol back to the identical inherited protocol remains saveable', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config,
      providers: [{ ...config.providers[0], models: [{name: 'main', model: 'gpt-5', protocol: 'openai'}] }],
    } as never)
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    await user.click(await screen.findByLabelText('协议'))
    expect(ResolveModelProfile).not.toHaveBeenCalled()
    await user.click(screen.getByRole('button', {name: '跟随服务'}))
    const save = screen.getByRole('button', {name: '保存配置'})
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.providers[0].models[0]).not.toHaveProperty('protocol', 'openai')
  })

  it('a temporary duplicate model alias keeps the selected row', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config,
      active: 'openai/first', compaction_model: 'openai/first',
      providers: [{ ...config.providers[0], models: ['first', 'second'].map((name) => ({name, model: 'gpt-5'})) }],
      models: ['first', 'second'].map((name) => ({ ...config.models[0], name: `openai/${name}` })),
    } as never)
    const user = userEvent.setup()
    render(<ConfigPanel open initialTab="models" onClose={vi.fn()} onSaved={vi.fn()} />)
    const input = (await screen.findAllByLabelText('模型别名（可选）'))[0]
    await user.clear(input)
    await user.type(input, 'second')
    await user.clear(input)
    await user.type(input, 'first')
    const save = screen.getByRole('button', {name: '保存配置'})
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.active).toBe('openai/first')
    expect(saved.compaction_model).toBe('openai/first')
  })

  it('retains manual selections after deleting an earlier provider and excludes internal row keys from saves', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config,
      active: 'first/main', compaction_model: '',
      providers: ['first', 'second'].map((name) => ({ name, protocol: 'openai', models: [{name: 'main', model: 'gpt-5'}] })),
      models: ['first', 'second'].map((name) => ({ ...config.models[0], name: `${name}/main`, provider: name })),
    } as never)
    const user = userEvent.setup()
    render(<ConfigPanel open onClose={vi.fn()} onSaved={vi.fn()} />)
    await user.click(await screen.findByLabelText('当前模型'))
    await user.click(screen.getByRole('button', {name: 'second/main'}))
    await user.click(screen.getByLabelText('上下文压缩模型'))
    await user.click(screen.getAllByRole('button', {name: 'second/main'}).slice(-1)[0])
    await user.click(screen.getByRole('button', {name: '模型'}))
    await user.click(screen.getAllByRole('button', {name: '删除服务'})[0])
    const save = screen.getByRole('button', {name: '保存配置'})
    await waitFor(() => expect(save).toBeEnabled())
    await user.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    const saved = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(saved.active).toBe('second/main')
    expect(saved.compaction_model).toBe('second/main')
    expect(saved.providers).toHaveLength(1)
    expect(saved.providers[0].name).toBe('second')
    expect(saved).not.toHaveProperty('activeModelKey')
    expect(saved).not.toHaveProperty('compactionModelKey')
    expect(saved.providers[0]).not.toHaveProperty('uiKey')
  })

it('ignores a config load from an earlier opening', async () => {
  let resolveOld!: (value: ConfigView) => void
  vi.mocked(GetConfig).mockReturnValueOnce(new Promise(resolve => { resolveOld = resolve }) as never)
  vi.mocked(GetConfig).mockResolvedValueOnce(config as never)
  const props = { onClose: vi.fn(), onSaved: vi.fn(), initialTab: 'models' as const }
  const view = render(<ConfigPanel {...props} open />)
  view.rerender(<ConfigPanel {...props} open={false} />)
  view.rerender(<ConfigPanel {...props} open />)
  const name = await screen.findByDisplayValue('main')
  fireEvent.change(name, { target: { value: 'my-edited-draft' } })
  await act(async () => resolveOld(config))
  expect(screen.getByDisplayValue('my-edited-draft')).toBeInTheDocument()
})

  it('rejects a duplicate MCP name without replacing either configuration', async () => {
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: {
      one: { command: 'first', enabled: true }, two: { command: 'second', enabled: true },
    } } as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    const name = await screen.findByLabelText('服务名称')
    fireEvent.change(name, { target: { value: 'two' } })
    fireEvent.blur(name)
    expect(screen.getByText('MCP 服务名称重复：two')).toBeInTheDocument()
    expect(name).toHaveValue('one')
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalled())
    expect(vi.mocked(SaveConfig).mock.calls[0][0].mcp_servers).toEqual({
      one: expect.objectContaining({ command: 'first', enabled: true }),
      two: expect.objectContaining({ command: 'second', enabled: true }),
    })
  })

  it('preserves edits made while saving and leaves them unsaved', async () => {
    let finish!: (value: ConfigView) => void
    vi.mocked(SaveConfig).mockReturnValueOnce(new Promise(resolve => { finish = resolve }) as never)
    render(<ConfigPanel open onClose={vi.fn()} onSaved={vi.fn()} />)
    const percent = await screen.findByLabelText('自动压缩门限 (%)')
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    fireEvent.change(percent, { target: { value: '65' } })
    await act(async () => finish(config))
    expect(percent).toHaveValue('65')
    expect(screen.queryByText('已保存')).not.toBeInTheDocument()
  })

  it('submits the opening snapshot and adopts the merged baseline for the next save', async () => {
    let finish!: (value: ConfigView) => void
    vi.mocked(SaveConfig).mockReturnValueOnce(new Promise(resolve => { finish = resolve }) as never)
    render(<ConfigPanel open onClose={vi.fn()} onSaved={vi.fn()} />)
    const percent = await screen.findByLabelText('自动压缩门限 (%)')
    const save = screen.getByRole('button', { name: '保存配置' })
    fireEvent.click(save)
    expect(vi.mocked(SaveConfig).mock.calls[0][1]).toEqual(config)
    fireEvent.change(percent, { target: { value: '65' } })
    const merged = { ...config, max_concurrent_subagents: 5 }
    await act(async () => finish(merged))
    fireEvent.click(save)
    await waitFor(() => expect(SaveConfig).toHaveBeenCalledTimes(2))
    const [draft, base] = vi.mocked(SaveConfig).mock.calls[1]
    expect(draft).toMatchObject({ auto_compact_percent: 65, max_concurrent_subagents: 5 })
    expect(base).toEqual(merged)
  })

  it('shows concurrent edits to the same setting without discarding the pending value', async () => {
    let finish!: (value: ConfigView) => void
    vi.mocked(SaveConfig).mockReturnValueOnce(new Promise(resolve => { finish = resolve }) as never)
    render(<ConfigPanel open onClose={vi.fn()} onSaved={vi.fn()} />)
    const percent = await screen.findByLabelText('自动压缩门限 (%)')
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    fireEvent.change(percent, { target: { value: '65' } })
    await act(async () => finish({ ...config, auto_compact_percent: 70 }))
    expect(percent).toHaveValue('65')
    expect(screen.getByText(/其他窗口也修改了 auto_compact_percent/)).toBeInTheDocument()
  })

  it('round-trips a service name that is also a JavaScript object property', async () => {
    const server = { command: 'docs', enabled: false }
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { old: server } } as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    const name = await screen.findByLabelText('服务名称')
    fireEvent.change(name, { target: { value: '__proto__' } })
    fireEvent.blur(name)
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalledTimes(1))
    const sent = vi.mocked(SaveConfig).mock.calls[0][0] as unknown as ConfigView
    expect(Object.entries(sent.mcp_servers ?? {})).toEqual([['__proto__', server]])
  })

  it('preserves merged MCP services along with edits made during the save', async () => {
    const notes = { command: 'notes-original', enabled: false }
    const previous = { command: 'removed-in-other-window', enabled: false }
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { notes, previous } } as never)
    let finish!: (value: ConfigView) => void
    vi.mocked(SaveConfig).mockReturnValueOnce(new Promise(resolve => { finish = resolve }) as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    const field = await screen.findByDisplayValue('notes-original')
    fireEvent.change(field, { target: { value: 'notes-1' } })
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalledTimes(1))
    fireEvent.change(field, { target: { value: 'notes-2' } })
    const docs = { command: 'docs', enabled: false }
    await act(async () => finish({ ...config, mcp_servers: { notes: { ...notes, command: 'notes-1' }, docs } }))
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalledTimes(2))
    const sent = vi.mocked(SaveConfig).mock.calls[1][0] as unknown as ConfigView
    expect(sent.mcp_servers).toEqual({ docs, notes: { ...notes, command: 'notes-2' } })
  })

  it('shows overlapping MCP edits before the next save and keeps both the draft and other saved fields', async () => {
    const notes = { command: 'original', enabled: false, args: ['old'] }
    vi.mocked(GetConfig).mockResolvedValueOnce({ ...config, mcp_servers: { notes } } as never)
    let finish!: (value: ConfigView) => void
    vi.mocked(SaveConfig).mockReturnValueOnce(new Promise(resolve => { finish = resolve }) as never)
    render(<ConfigPanel open initialTab="mcp" onClose={vi.fn()} onSaved={vi.fn()} />)
    const command = await screen.findByDisplayValue('original')
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    await waitFor(() => expect(SaveConfig).toHaveBeenCalledTimes(1))
    fireEvent.change(command, { target: { value: 'mine' } })
    await act(async () => finish({ ...config, mcp_servers: { notes: { ...notes, command: 'theirs', args: ['new'] } } }))
    expect(screen.getByText(/其他窗口也修改了 MCP 服务 notes/)).toBeInTheDocument()
    expect(command).toHaveValue('mine')
    expect(screen.getByDisplayValue('new')).toBeInTheDocument()
    expect(SaveConfig).toHaveBeenCalledTimes(1)
  })

  it('ignores a save response from an earlier opening', async () => {
    let finish!: (value: ConfigView) => void
    vi.mocked(SaveConfig).mockReturnValueOnce(new Promise(resolve => { finish = resolve }) as never)
    const onSaved = vi.fn()
    const props = { onClose: vi.fn(), onSaved }
    const view = render(<ConfigPanel {...props} open />)
    await screen.findByLabelText('自动压缩门限 (%)')
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }))
    view.rerender(<ConfigPanel {...props} open={false} />)
    view.rerender(<ConfigPanel {...props} open />)
    await waitFor(() => expect(screen.queryByText('正在识别配置文件...')).not.toBeInTheDocument())
    const percent = screen.getByLabelText('自动压缩门限 (%)')
    fireEvent.change(percent, { target: { value: '65' } })
    await act(async () => finish(config))
    expect(percent).toHaveValue('65')
    expect(onSaved).toHaveBeenCalledTimes(1)
  })

})
