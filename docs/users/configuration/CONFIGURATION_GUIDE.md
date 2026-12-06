# 模型、项目与权限配置

[返回用户指南](../USER_GUIDE.md#按模块查功能)

首次接入只需填写[第一个模型](../USER_GUIDE.md#接入第一个模型)。本页可按要修改的内容跳转到[模型参数](#配置模型)、[项目规范与索引](#项目工作空间)、[审批规则](#审批与权限)或[完整配置示例](#主配置完整示例)。

## 配置模型

- `active`：默认使用的完整模型引用，格式为 `服务名/模型别名`；未设置别名时使用模型 ID
- `protocol`：填 `openai` 或 `anthropic`，绝大多数 OpenAI 兼容服务（DeepSeek、通义、Kimi 等）都填 `openai`
- 可以配置多个模型，用 `/model` 命令随时切换

无需认证的 OpenAI/Anthropic 兼容服务可将 `api_key` 留空，请勿填写占位密钥；主模型和图像理解请求会省略空凭据的认证头。

同一服务下的模型共享 `base_url`、`api_key` 和默认 `protocol`。每条模型可以直接写模型 ID，也可以写成对象，按需设置别名、推理强度、上下文窗口、视觉能力或协议覆盖：

```json
{
  "models": [
    "deepseek-v4-flash",
    {"name": "coder", "model": "deepseek-v4-flash", "reasoning_effort": "high"}
  ]
}
```

上例放在名为 `deepseek` 的服务内时，两个模型分别引用为 `deepseek/deepseek-v4-flash` 和 `deepseek/coder`。更换 `coder` 对应的实际模型 ID 不影响引用；不同服务可以有同名模型。保存配置会保留字符串简写和 provider 分组。可在项目目录运行 `nekocode-tui model list --json` 查看配置的模型和默认选择，无需打开会话。

顶层配置字段名必须按示例使用小写形式，例如 `providers`，不能写成 `Providers`；同一个顶层字段也不能重复出现。存在这类歧义时，加载会直接报错，避免服务地址和凭据混用。

未设置 `context_window` 时，程序按“显式覆盖 → 公共模型目录 → 内置兼容表 → 系统默认”解析上下文窗口。公共目录按实际 API 地址和精确模型 ID 匹配；自建服务、中转别名或部署限制仍可手动覆盖。GUI 会显示“公共模型目录”来源。压缩模型使用相同规则。

程序附带离线模型规格快照，启动时会在后台检查 [Models.dev](https://models.dev/) 目录更新，缓存有效期为 24 小时；网络失败不影响启动。更新只写入 `~/.nekocode/cache/models-dev.json`，正常在下次启动时生效，当前对话的预算不会中途变化。设置 `NEKOCODE_MODEL_CATALOG_OFFLINE=1` 可禁用联网更新，继续使用本地数据。请求仅下载公开规格，不发送 API 密钥、配置或对话内容。输出预算会按模型上下文窗口及目录中的输出上限收紧，主模型、压缩模型和子任务共用同一限制，避免小窗口模型因固定输出预留而无法请求。推理参数和原生图片发送设置仍沿用现有配置。

### 推理强度、压缩与并发

- `reasoning_effort`：可选的模型推理强度，留空或设为 `auto` 时使用模型默认值。可选级别优先来自公共目录中对应服务和模型的 `reasoning_options`，当前服务缺少记录或有效字段时，再参考原厂同 ID 的能力，最后回退本地能力表。原厂参考会显示“当前服务未确认”；它不会改变上下文窗口，也不保证中转平台完整支持。`/effort` 和配置界面只展示当前模型支持的值；未匹配到公共目录且本地也不认识的模型退化为 `auto`；仅支持推理开关或 token 预算的记录不会被虚构为支持 low/high 等档位，`none`（界面显示为 Off）也只在模型明确支持关闭推理时出现。OpenAI 与 Anthropic 协议适配器只翻译已解析的生效值，不根据协议猜测模型能力

- `auto_compact_percent`：自动摘要压缩的上下文占用门限，范围 1～99，默认 80。达到门限后执行一次全量摘要替换；压缩后若仍达到模型窗口上限，才返回上下文已满错误

- `compaction_model` 可指定压缩模型，省略时跟随 `active`。子任务使用角色的模型设置。

- `max_concurrent_subagents` 控制同时运行的子任务数。省略或设为 0 时上限为 8。用设置界面保存后，后续调度使用新值。手动改文件后需重启。

## 项目工作空间

从某个目录启动 NekoCode，该目录就是本实例的项目根目录。启动时自动读取：

```text
my-project/
├── NEKOCODE.md                     # 项目规范
└── .nekocode/
    ├── .mcp.json                   # 项目 MCP
    ├── roles/<id>/role.yaml        # 项目角色，可随包附带 skills/ 和 .mcp.json
    ├── skills/
    │   └── <name>/SKILL.md         # 项目技能
    └── index.db                   # 自动生成的索引
```

各项独立可选，只有 `NEKOCODE.md` 也能生效；缺少 `.nekocode` 时继续使用用户级配置，不会为了加载配置而创建该目录。当前不向父目录查找项目，也不递归加载子目录的 `NEKOCODE.md`。Shell 中的 `cd` 不改变项目配置来源。

`NEKOCODE.md` 使用 UTF-8，最多 128 KiB。其内容持续作为项目指令提供给主 Agent 和受委托的子 Agent，压缩对话不会删除它；新建或恢复会话时重新读取当前版本。规范文件不授予文件访问权限。恢复会话时按保存的 `cwd` 识别项目，跨项目恢复会报错，需要从原目录打开。

使用 `/workspace` 查看根目录、项目配置路径和读取错误，使用 `/workspace reload` 刷新；管理界面的技能刷新也会更新这些配置。刷新在任务之间执行，不监听磁盘变化。格式错误时保留该文件上一份有效配置，其他文件继续加载；删除文件后刷新会撤销其配置。MCP 连接失败显示错误状态，不会自动改用同名全局服务。

`NEKOCODE.md` 是单个文件，可按需纳入版本管理。`.nekocode/roles/` 和 `.nekocode/skills/` 可按团队需要纳入版本管理。自动生成的 `.nekocode/index.db` 可加入项目的忽略规则。MCP 的 `env` 可能包含密钥，需要共享配置结构时，可提交脱敏的 `.mcp.example.json`，再由使用者复制为 `.mcp.json` 并填入本机配置。示例文件不会自动加载。会话、导出和日志继续保存在用户目录。当前仍是单实例绑定单项目，不提供运行中切换项目或同进程多项目执行。

项目 MCP 服务的格式和覆盖顺序见[项目 MCP 配置](EXTENSIONS_GUIDE.md#在项目中定义或覆盖服务)。

### 代码索引维护

在 NekoCode 输入框执行 `/index status`，查看索引根目录、已收录文件数、语言分布、最近成功同步时间（UTC）和文件监听状态。首次执行会初始化索引；未找到支持的项目标记时会提示不可用。统计只包含索引支持并实际收录的文件。

当索引初始化失败、结果缺失或监听不可用时，执行 `/index rebuild`。命令会停止旧监听，关闭旧库，将旧数据库及 SQLite 辅助文件保留在 `.nekocode/index-backup-*` 中，再重新扫描项目并启动监听。结果会显示备份路径；失败时备份仍保留，可修正文件权限等问题后重试。备份不自动清理。

打开索引时会校验 SQLite 库和图数据的格式。遇到不支持的版本时，运行 `/index rebuild` 会备份并重建索引。索引维护命令需等当前任务结束后执行。重建与本实例的索引查询互斥，查询会等待重建完成。同一项目的多个实例可以同时查询，但其他实例仍打开索引时会拒绝重建，不移动数据库或生成备份；关闭其他实例后重试。重建失败后仍可重新查询或再次重试。锁由操作系统在实例退出时释放，`.nekocode/index.lock` 和 `index-rebuild.lock` 保留在磁盘上，不要删除正在使用的锁文件。升级后首次重建前需关闭尚不支持索引锁的旧版本实例。

## 审批与权限

输入 `/permission` 查看当前会话可选的审批模式。

| 模式 | 何时需要确认 |
| --- | --- |
| manual | 按当前权限规则处理，需询问的操作由你决定。 |
| auto | 配置 Jev 后可用。符合自动放行条件的 Shell 命令直接执行，其余按权限规则处理。 |
| full | 允许的工具可跳过常规审批。显式拒绝规则和当前工作模式的工具限制仍然生效。 |

遇到审批卡时，按这次调用需要的范围选择。

- **仅本次允许**：只放行当前这一次工具调用
- **始终允许**：记住审批卡上显示的项目和授权范围。使用 MCP 时核对服务与方法，申请联网时核对域名集合
- **拒绝**：阻止本次操作
- 命令本身和能预先判断的网络、写目录等沙箱能力会合并在同一张审批卡中，不会连续问两次；运行后才能发现的额外能力仍会单独询问
- 审批内置 `edit` 修改时，可按文件名、行号和增删内容核对预览。终端的编号文本和 GUI 的差异视图来自同一次比较

### 工具权限规则

NekoCode 对有风险的操作默认会征求你的同意，规则按 **拒绝 > 询问 > 允许** 的优先级生效：

- **内置保护**：危险命令（如 `sudo`、`dd`）直接拒绝；删除文件、推送代码等操作会先询问；未读过的文件不允许修改
- **声明规则**：在 `config.json` 的 `permissions` 中提前声明，格式为 `工具(范围)`。命令执行工具填写 `shell`，网页抓取工具填写 `web_fetch`。

  ```json
  {
    "permissions": {
      "allow": ["shell(npm run *)"],
      "deny": ["shell(rm *)"]
    }
  }
  ```

- **MCP 工具规则**：模型通过 `capability` 代理调用 MCP 工具，但规则按 canonical **真实工具名**（`mcp__服务名__工具名`，如 `mcp__fs__read_file`）匹配和书写；审批弹窗、Hook、审计与 Ledger 也使用该名称，裸工具名即可（如 `"allow": ["mcp__fs__read_file"]`)，不需要 `(...)` 修饰符
  - 服务名以单个下划线结尾或方法名以单个下划线开头时，审批界面会显示转义后的名称。例如，服务 `docs_` 的 `read` 显示为 `mcp__docs%5F__read`，服务 `docs` 的 `_read` 显示为 `mcp__docs__%5Fread`。请使用审批界面显示的精确名称填写权限规则。填写 MCP 的允许规则时，服务名与方法名的大小写也要和审批界面一致。
  - 方法名本身含有括号或末尾的星号时，可在范围内用 `=` 指定完整名称。例如，`mcp__*(=mcp__project/Docs__lookup(v2))` 只匹配服务 `project/Docs` 的 `lookup(v2)`。选择「记住」也只批准所显示的具体方法。
  - 角色清单中，`project/docs` 表示项目来源的 `docs` 服务，对应 `mcp__project/docs__lookup`。默认 Agent 的 MCP 配置如果把服务本身命名为 `project/docs`，审批名称为 `mcp__project%2Fdocs__lookup`。`user/` 同理。具名角色的允许规则按来源和实际方法名匹配。
- 旧配置里的 `todo_write` 权限规则同时适用于 `todo_create` 和 `todo_update`。角色清单中的 `builtin/todo_write` 也会加载这两个工具。要分别控制创建和更新，可直接使用各自的名称。
- **审批时记住**：弹窗里选「始终允许」，后续调用在匹配该项目和目标范围时可自动放行。授权保存在 `~/.nekocode/permissions/<项目路径哈希>/permissions.json`
- **auto 模式（可选，需配置 Jev）**：`/permission auto` 开启后，未匹配用户 deny、ask、allow 的 shell 命令会交给 Jev 判断危险性——判定安全（置信度足够高）的命令直接执行，危险**或不确定**的照常按权限规则处理。硬拒绝规则和用户声明的规则优先于 Jev；内置规则是 Jev 判定危险或不可用时的回退。Jev 超时、请求失败、评分缺失或越界，以及命令超出判定限制时，会显示「jev判断失败」；需要审批时由用户手动确认。日志仅记录判定分数、缓存统计和输入摘要，不记录可能含密钥的命令或 URL 原文。auto 与 full 互斥：切到 full 会关闭 auto，反之亦然
- **动态 Shell**：命令替换、进程替换、动态命令名、`eval`、`source`、`bash -c` 和 shell heredoc 也可以由 Jev 对完整命令判断；auto 模式下有效的安全判定可直接放行，不再仅因动态结构二次询问。Jev 判定危险、判定失败或手动模式下仍保留结构化审批，动态结构会标注在审批卡上。用户显式 ask/deny 仍优先；宽泛的 `shell(*)` 本身不会绕过结构化审批，选择「始终允许」只会记住完整命令字面量，不会自动放宽成 glob

### Shell 出站域名白名单

Linux 原生沙箱可在 `permissions.sandbox` 的 Shell 规则中设置 `outbound_domains`，例如 `["registry.npmjs.org"]`，仅允许这些精确域名的 HTTP/HTTPS 连接（80/443）。Shell 工具也可按次请求域集合，不能突破配置上限；审批卡会展示目标域名。

空数组 `[]` 表示隔离断网；未填写时保持现有 `network` 布尔行为。域限制不能与 host 模式组合，网络隔离不可用时明确拒绝，不会降级为 Landlock 或宿主联网。私网、本地服务、SSH/UDP 和上游代理链不在支持范围。

完整示例、兼容边界及故障说明见 [Shell 网络域名限制](../../developers/NETWORK_EGRESS.md)。

### 清理项目授权

持久权限文件使用 v3。能力授权记录在 `capability_grants`，与持久规则一样绑定项目绝对路径。网络授权显式保存 `outbound_domains`，其中 `null` 表示不限域名、`[]` 表示禁止出站。遇到不支持的版本时，退出该项目的 NekoCode 实例，备份并移走 `~/.nekocode/permissions/<项目路径哈希>/permissions.json`。目录名是项目规范化绝对路径的 SHA-256。该文件也保存此项目的其他持久授权。

### Jev 设置

在 `config.json` 的 `jev.api_key` 中填写密钥，也可通过 `TYPESAFE_API_KEY` 环境变量提供。Jev 用于自动审批 Shell 命令，以及在[上下文压缩](../daily/SESSION_GUIDE.md#查看用量与压缩上下文)前筛选低相关结果。

| Jev 字段 | 用途 |
| --- | --- |
| `model`、`base_url` | 选择判定模型与服务地址。默认使用官方端点和 `jev-latest`。 |
| `keep_threshold` | 压缩时丢弃得分低于阈值的旧工具结果。范围 0～1，默认 0.2。设为 0 会保留全部结果。自动审批使用独立阈值。 |
| `enabled` | 设为 `false` 可保留密钥并暂时关闭 Jev。当前 auto 会切回 manual。 |

通过设置界面保存后立即生效，手动编辑配置文件后需重启。可在应用日志中搜索 `jev:` 查看判定记录。

## 配置文件位置

| 文件 | 用途 | 需要手改吗 |
|---|---|---|
| `~/.nekocode/config.json` | 模型、权限、工作区等主配置 | 需要（至少配一次模型） |
| `~/.nekocode/.mcp.json` | 全局 MCP 服务，所有项目共享 | 可选 |
| `~/.nekocode/.a2a.json` | [外部 A2A Agent](../integrations/A2A_GUIDE.md)，所有项目共享 | 可选 |
| `~/.nekocode/connect.json` | IM 平台凭证和配对状态 | 由 `/im` 命令管理 |
| `<项目>/NEKOCODE.md` | 项目规范，自动加载 | 可选 |
| `<项目>/.nekocode/.mcp.json` | 项目 MCP，覆盖同名全局定义 | 可选 |
| `~/.nekocode/roles/<id>/role.yaml`、`<项目>/.nekocode/roles/<id>/role.yaml` | 用户或项目角色；同目录的 `.mcp.json` 定义角色私有服务 | 可选 |
| `<项目>/.nekocode/skills/` | 项目技能目录 | 可选 |
| `~/.nekocode/permissions/<项目路径哈希>/permissions.json` | 「始终允许」记录的授权规则 | 审批时自动写入 |
| `~/.nekocode/memory.md` | 长期记忆，可用 Markdown 记录每轮需要参考的信息 | 可选 |
| `~/.nekocode/sessions/` | 会话存档 | 自动管理 |
| `~/.nekocode/exports/` | `/export` 导出的对话 | 自动管理 |

## 主配置完整示例

下面的 `config.json` 展示多个服务、压缩模型、图片工具、权限和项目外工作区。根据需要保留相应字段，并替换示例路径和凭据。

```json
{
  "active": "deepseek/deepseek",
  "compaction_model": "deepseek/deepseek",
  "providers": [
    {
      "name": "deepseek",
      "base_url": "https://api.deepseek.com/v1",
      "api_key": "sk-xxx",
      "protocol": "openai",
      "models": [
        {
          "model": "deepseek-v4-flash",
          "reasoning_effort": "medium",
          "name": "deepseek"
        }
      ]
    },
    {
      "name": "anthropic",
      "base_url": "https://api.anthropic.com",
      "api_key": "sk-ant-xxx",
      "protocol": "anthropic",
      "models": [
        {
          "model": "claude-sonnet-4-5",
          "reasoning_effort": "high",
          "name": "claude"
        }
      ]
    }
  ],
  "auto_compact_percent": 80,
  "max_concurrent_subagents": 8,
  "image_gen_models": [
    {
      "name": "jimeng",
      "provider": "jimeng",
      "api_key": "access-key",
      "secret_key": "secret-key",
      "model": "jimeng_t2i_v31",
      "base_url": "https://visual.volcengineapi.com"
    }
  ],
  "image_understand_models": [
    {
      "name": "fast",
      "provider": "tencent",
      "api_key": "your-tokenhub-key",
      "model": "hy-vision-2.0-instruct",
      "base_url": "https://tokenhub.tencentmaas.com/v1",
      "protocol": "openai"
    },
    {
      "name": "accurate",
      "provider": "tencent",
      "api_key": "your-tokenhub-key",
      "model": "hunyuan-t1-vision-20250916",
      "base_url": "https://tokenhub.tencentmaas.com/v1",
      "protocol": "openai"
    }
  ],
  "permissions": {
    "allow": ["shell(npm run *)", "read"],
    "ask": ["shell(git push *)"],
    "deny": ["shell(rm -rf *)"],
    "sandbox": {
      "shell(go test *)": {
        "sandbox_mode": "workspace-write",
        "network": false,
        "writable_roots": ["/tmp"]
      }
    }
  },
  "workspaces": [
    {
      "path": "/home/me/other-project",
      "access": "read-only"
    }
  ],
  "jev": {
    "api_key": "apikey-xxx"
  }
}
```

图片生成和理解字段见[图片模型设置](../daily/IMAGES.md#图片模型设置)。`workspaces` 允许访问项目外目录，`access` 可设为 `read-only` 或 `read-write`。

## 其他安装方式

- 指定版本：`curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/lznauy/NekoCode/master/scripts/install.sh | sh -s -- --version v0.5.0`
- 指定目录：`curl --proto '=https' --tlsv1.2 -fsSL https://raw.githubusercontent.com/lznauy/NekoCode/master/scripts/install.sh | sh -s -- --dir /你的/目录`
- 源码编译（需要 Go 1.26.11+）：`go build -o nekocode-tui ./cmd/tui`
