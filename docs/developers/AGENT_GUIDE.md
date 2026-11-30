# 自定义 Agent 指南

NekoCode 从用户目录和当前项目目录发现角色包。同一份 `role.yaml` 可以用作主 Agent，也可以由默认主 Agent 按 ID 委托。独立角色包使用 `schema_version: 2`。

## 创建一个独立角色

把下面的文件保存为项目中的 `.nekocode/roles/reader/role.yaml`。要在自己的多个项目中使用它，把整个 `reader/` 目录放在 `~/.nekocode/roles/`。每个角色占一个直接子目录，目录名与 YAML 的 `id` 相同。

```yaml
schema_version: 2
id: reader
name: 只读审查员
description: 阅读项目代码，给出带文件位置的审查意见。
instructions: 先读相关文件。回答时区分从代码确认的结论和需要作者确认的问题。
tools: [builtin/read, builtin/grep]
skills:
  - use: builtin/check
    load: on_demand
mcp:
  - use: user/handbook
    tools: [lookup]
    required: false
```

```sh
nekocode-tui role list
nekocode-tui role inspect project/reader --as main
nekocode-tui role inspect project/reader --as delegated
nekocode-tui --role project/reader
nekocode-tui exec --role project/reader "审查最近一次改动"
```

`builtin/coder` 和 `builtin/explore` 的 `role.yaml` 随二进制内嵌。可用 `nekocode-tui --role coder` 启动编码会话，或用 `nekocode-tui --role explore` 启动只读探索会话。主会话、委托和 `role inspect` 均支持完整 ID，同名时须写明来源。

以 `--role` 启动的主会话可选择 Standard 或 Plan。要用指定角色接续一个 Super Agent 会话，先用默认主助手打开该会话，执行 `/mode plan` 或 `/mode standard`，再以所需角色恢复。若角色清单指定了 `model`，会话的模型选择器只列出该模型。

在默认 Standard 对话里也可以要求“把审查委托给 `project/reader`”。主 Agent 通过 `task(profile="project/reader", prompt="审查最近一次改动")` 派发，受托角色额外获得提交任务结果的工具。用户和项目都装有 `reader` 时，使用完整的 `user/reader` 或 `project/reader`。只有一项匹配时可写短名。

| 配置 | 生效方式 |
| --- | --- |
| `run_as.delegated.allow_task_skills` | 默认关闭。开启后，调用方可通过 `task.skills` 追加允许模型调用的工作流，工具权限仍由角色清单决定。内置编码和探索角色均开启此项。 |
| `instructions` 和 `tools` | 角色指令进入系统提示词。列出的内置工具进入模型工具清单，执行器也检查角色允许的工具和目标。 |
| `skills` | 可写 `builtin/<id>`、`user/<id>`、`project/<id>` 和 `self/<id>`。后三种分别读取对应根目录的 `skills/<id>/SKILL.md`，其中 `self` 的根目录就是角色目录。`load: always` 将正文作为工作流材料提供给模型。默认的 `on_demand` 先提供简介，模型通过 `skill` 读取正文。按需输出连同格式标记和资源路径最多 16 KiB。超限时，必需项会在角色检查和绑定时报错，可选项会给出警告并略过。 |
| `mcp` | `user/<id>` 从 `~/.nekocode/.mcp.json` 取连接，`project/<id>` 从项目的 `.nekocode/.mcp.json` 取，`self/<id>` 从角色目录的 `.mcp.json` 取。角色必须列出具体方法。模型通过 `capability` 发现、查看和调用这些方法。每个包的私有连接有独立身份。 |
| `required` | Skill 和 MCP 引用默认为必需。缺失的必需项会阻止该角色启动或接受委托。`required: false` 允许略过缺失项；MCP 停用、无法连接或缺少所选方法时也可略过整个可选服务。错误的清单字段和损坏的 Skill 仍须修正。 |

`role inspect` 在本地检查配置并显示警告，实际启动或委托时才连接所选 MCP、校验服务提供的方法。引用了某个来源的 MCP 时，该来源的 `.mcp.json` 需要能整体解析。主角色运行期间可用 `/workspace reload` 重新绑定依赖。若删除必需依赖，后续运行会报告角色名和缺失项。改动主角色的 `role.yaml` 后重新启动。配置了 MCP 的受托角色目前使用 `shared` 工作区。

例如给用户角色 `debugger` 加上私有服务，在 `~/.nekocode/roles/debugger/.mcp.json` 保存以下内容。在同目录的 `role.yaml` 添加 `mcp: [{use: self/dev-tools, tools: [dep_graph]}]`，并将可执行文件放到 `bin/neko-devkit-mcp`。

```json
{"mcpServers":{"dev-tools":{"command":"./bin/neko-devkit-mcp","enabled":true}}}
```

带目录的相对命令从角色目录解析，服务仍在本次任务的工作目录运行。默认会话只加载共享定义。启动或委托该角色时，模型通过 `capability` 看到清单列出的方法。用 `nekocode-tui role inspect user/debugger` 可在离线状态检查声明，包括包内相对命令的目标文件是否存在。服务实际提供的方法在激活时检查。

在角色里启动 `self/` 或 `project/` 的 stdio 服务会以宿主身份运行程序。交互式委托首次启动时，核对审批中的程序、参数、工作目录和角色。可选仅允许这次启动，也可记住授权。主角色启动、无人值守任务或后台刷新需要事先授权。在项目目录运行：

```sh
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main --fingerprint 上一步显示的指纹
```

用于受托角色时将两条命令的 `--as main` 改为 `--as delegated`。第一条只显示将要启动的命令；第二条保存该项目、角色入口和启动定义的授权。修改角色清单、启动参数、配置的环境变量或更换可执行文件后需重新核对。直接执行脚本或用常见解释器直接启动脚本（如 `python service.py`）时，指纹包含入口文件内容。运行时导入的模块和读取的数据由程序决定。通过包运行器、模块选项或动态命令启动时，预览会标注仅限一次启动。此时两条命令只批准下次启动，后续运行需要再次核对。`user/` 复用用户自己配置的共享服务。

对具体 MCP 方法选择记住批准时，宿主同时记录服务配置、登录绑定和方法定义。更换地址、账号或方法参数后，下次调用会重新请求批准。stdio 服务也会核对启动时的程序和直接脚本入口。通过模块或包运行器间接启动时，记住的方法批准只适用于当前服务进程。

角色声明的 HTTP 服务可以在启动前登录。在项目目录执行 `nekocode-tui role mcp-login user/debugger self/docs`，用同一台机器的浏览器打开终端显示的链接，完成授权并等待连接就绪。登录只连接这一个服务，其凭据与其他角色和共享服务分别保存。共享服务使用完整来源，例如 `role mcp-login user/debugger user/docs` 或 `role mcp-login user/debugger project/docs`。默认会话的登录管理与选中同一来源的角色共用登录。即使连接名称和 URL 相同，个人和项目账号也分开保存。升级后，曾使用未记录来源的共享登录时，需要为相应来源重新登录。若某个工具单独要求更多权限，按报错提供的作用域运行 `role mcp-login <角色> <来源>/<服务> --scope "docs.write"`，服务提供自定义资源元数据时，可单独传 `--resource-metadata <URL>`。允许匿名列出工具的服务也会在显式登录时申请凭据。完成后重载角色以使用新凭据。`role mcp-logout <角色> <来源>/<服务>` 删除该连接在本机保存的凭据，服务停用或离线时也可执行。

当前版本支持上面的内置工具、Skill、共享和角色私有 MCP，以及用于公开名片的 `a2a.skills`。JS Tool、Hook 和出站 A2A 仍在[角色组合方案](../plan/ROLE_COMPOSITION.md)中。

## 换角色接着聊

宿主根据解析后的角色清单计算指纹。只调整 `role.yaml` 的注释、缩进或字段顺序，重新打开原会话时仍沿用该角色的对话和待办。修改角色指令、工具或实际绑定后，恢复会话时会按新的角色版本处理历史。主会话已有对话却缺少上下文角色或版本时，恢复会报错。跨角色读取助手和工具记录时，缺少作者身份的错误会指明消息序号。

例如 A 查过日志并提出两个选项，想让只有读文件权限的 B 接着评估第二个。先记下 A 的会话 ID。在原项目目录用 B 启动，通过 `/sessions` 选中这段对话，也可以把 ID 直接交给一次性命令。

```sh
nekocode-tui exec --role project/b --resume "$SESSION_ID" "按第二个方案继续，指出还要确认什么"
```

B 会收到自己的系统指令、Skill 和工具。近期用户原话与 A 的公开答复按顺序带入，A 的答复标明来源。工具执行记录只带可核对的调用状态、工具名和回执编号。旧参数、原始结果、私有工作流和内部推理留在原会话。A 说“查过”只算 A 的陈述。没有匹配回执的调用标为结果未知。换回 A 时也能看到 B 后续公开的答复。

长会话按当前模型预算带入近期对话。配置了 `builtin/context_refs` 的角色可用 `inspect` 和 `message.<序号>` 补读公开对话的有界摘录。历史中的图片和原始工具输出不会自动分享给新角色。子任务列表、结果分页和后台完成通知会核对委托角色及版本。委托者可以通过 `inputs` 把自己有权读取的指定结果分享给工作 Agent，接收方只获得这些结果的固定版本。

模型前缀由本次角色重建。换角色后的第一轮可能是冷缓存，后续是否命中由实际请求和供应商决定。一份会话同时只允许一个前台回合。另一窗口正在工作时会提示占用，已打开的窗口如落后于最新保存版本，需要重新打开该会话。进程在工具调用途中退出时，下次恢复会保留调用记录并标明结果未知。强制中断后的恢复不会自动重放该操作。

## 角色字段和委托入口

| v2 字段 | 用法 |
| --- | --- |
| `schema_version`、`id`、`instructions` | 版本填整数 2，包目录名与 ID 一致，指令必填。 |
| `name`、`description` | 角色展示名和用途，供用户和委托方选择。 |
| `tools`、`skills`、`mcp` | 按第一节声明可用能力。略去的类别为空。运行时根据声明装配 Skill 和 MCP 代理。 |
| `model`、`max_steps` | 模型可引用本机配置；子任务步数可设 1–200，省略或填 0 使用默认 150。 |
| `run_as.delegated.isolation` | 子任务可选 `shared` 或 `worktree`。主角色使用启动目录。 |
| `a2a.skills` | 接收 A2A 请求时名片上公开的技能。每项填写 `id`、`name`、`description`、`tags`。出站 A2A 委托尚未接入角色包。 |

Standard 主对话可通过 `agent_profiles` 查找角色，用 `task` 委托，在 `/tasks` 或 `Ctrl+G` 查看结果。角色所需的 Skill 写在包内清单，委托方不能临时追加权限。Super Agent 的 `task_submit` 始终委托 `builtin/executor`。该角色也从内嵌的 `role.yaml` 加载，可用 `nekocode-tui role inspect builtin/executor --as delegated` 查看指令。宿主在提交时按可委托工具和当前 MCP 方法确定工具清单，可用 `tool_scope="read_tools_only"` 收窄工具范围。见[工作模式](INTERACTION_MODES.md)。

角色清单必须使用 `schema_version: 2`。示例可通过 `nekocode-tui --role examples/subagent-demo/reviewer/role.yaml` 启动。

### 为 Agent 指定模型

在角色 YAML 中加入 `model: relay/fast-review`，其中 `relay/fast-review` 必须是已经配置的 完整模型引用（`服务名/模型名或别名`），不是供应商模型 ID，也不是自动识别的 `fast`/`small` 别名。省略或空字符串表示使用当前主对话模型。`agent_profiles` 会展示显式模型配置。

每次任务创建独立客户端，协议、端点、推理设置及上下文窗口跟随所选模型，输出限制沿用对应协议客户端的默认限制。Profile 工具白名单保持生效；选模型不会增加工具权限。子 Agent 仍使用文本任务输入，原生图片处理不随此字段开启。

`compaction_model` 继续独立用于压缩，不再决定子 Agent 的工作模型；压缩仍关闭推理。旧版依赖 `compaction_model` 执行子任务的配置，可在相应 Profile 中显式设置同名 `model`。

恢复任务时，宿主重新核对工作角色的工具、技能、MCP 连接、权限与模型接收端。绑定一致时保留历史，上下文窗口和推理设置使用当前模型的值。V1 Profile 仍可切换同一服务端点和凭据下的模型；V2 角色包还需匹配声明和实际使用的工作模型。绑定发生变化或旧记录缺少绑定时，可新建任务并交接已发布的结果。模型配置通过现有配置刷新或重启生效，运行中不切换；缺失模型不会静默回退。

### 共享工作区的子任务

Standard 的共享子任务可以使用项目文件和显式授权的目录。每个子任务有自己的工具输出目录，续跑时可以读取之前保存在这里的长输出。父会话和其他子任务的私有存储由宿主隔离。如果搜索起点包含私有存储，将搜索范围缩小到具体项目子目录即可。

共享子任务的 Shell 需要 Linux 原生命名空间来隔离私有目录。缺少该能力时，Shell 会返回隔离不可用，角色声明的其他工具仍按各自的权限运行。旧任务的历史文件访问权限无法核实时，可以从已发布的结果新建任务。

### 独立工作副本

在 v2 角色中设置 `run_as: {delegated: {isolation: worktree}}`，或委托时使用 `task(profile="coder", isolation="worktree", prompt="…")`。Standard 模式未设置时沿用共享工作区。Super 模式的新 general executor 在未指定 isolation 时，会对干净且已有提交的 Git 工作区自动使用 worktree；普通未提交改动会自动使用私有快照，显式 isolation=snapshot 也可选择快照；Git 状态不可用、子模块、未解决冲突、skip-worktree/assume-unchanged 索引标记或 required_tools 包含 MCP 时保留 shared。当前 cwd 未包含在提交树中时也保留 shared。带 after/inputs 的新任务必须显式指定 isolation，避免将纯报告交接误认为代码交接；验收上游副本代码应 resume_id 原任务。task_result 同步返回来源 isolation。启动前再次检查工作区，状态变化则明确失败，避免审查旧 HEAD。read_tools_only 和恢复任务不自动切换隔离方式。后台调度读取 max_concurrent_subagents（默认 8）；同一共享目录中的任务可以并行，内置编辑按文件校验读取版本。BackgroundTasks 与 task_list 提供 queue_reason 和 scheduling_note，TUI 显示对应等待原因。`agent_profiles` 展示 Profile 的配置；`task_list` 的已保存任务展示实际 isolation。

显式 worktree 副本从当前 Git HEAD 创建，不带主目录未提交、暂存或未跟踪的内容。Super 的 snapshot 副本使用私有索引捕获当前文件，包含暂存、未暂存及非忽略未跟踪内容，保留原 index 的 staged/unstaged 与 intent-to-add 语义；原分支、文件和 index 不变。私有 refs/nekocode/snapshots/<session>/<task> 固定快照基线，防止 GC 清理；Info.Base 使用该基线，SourceHead 保留原提交，因此 diff/apply 只包含后续 worker 增量。快照时两次扫描工作树并复核源索引与 HEAD，检测到变化则明确失败。项目必须已有 Git 提交；父级工作目录在 HEAD 中也必须存在。副本位于 `~/.nekocode/worktrees/<父会话>/<任务 ID>/tree`，保留父级相对仓库根的工作目录位置。每次执行独立创建 Shell、进程管理、LSP 和索引实例，文件缓存及内容快照独立，不能把子任务写入父会话的 rewind 记录。审批模式仍实时继承父级，`$WORKSPACE` 权限锚点指向子目录。副本内记住的命令、工具能力和外部目录授权仅对审批中列出的副本目录生效。父项目的能力拒绝规则仍适用。

首版支持内置工具。会捕获父级运行状态的扩展工具（包括 capability/MCP）不能直接复用，Profile 含这类工具时明确报错；可通过预加载的 `skills` 使用工作流说明。Git 管理操作禁用 hooks、文件过滤器、外部 diff、自动取回对象和远程协议；Git LFS 等过滤器生成的文件不会自动物化，子模块也不自动初始化。

恢复任务默认沿用保存的 isolation，复用原目录和改动，不能切换模式。失败、取消和异常退出保留副本；副本被清理后该任务不能再恢复，需要新建任务。创建中断留下的记录也能用显式 discard 清理。

结果通过以下命令管理（等当前任务结束后执行）：

- `/worktree list`：列出当前父会话保留的副本，包括创建失败的记录。
- `/worktree list --all`：跨父会话查看保留的副本及其 Git 状态。其余操作使用当前父会话的任务 ID。
- `/worktree diff <任务 ID>`：相对创建时的提交查看全部改动，包括新增的非忽略文件、已跟踪的忽略文件及子任务内的提交；暂存或提交后的强制添加文件也会保留，不改变子任务暂存区。
- `/worktree apply <任务 ID>`：预检查后应用到主工作副本；冲突报错并保留结果，不创建提交，也不自动解决冲突。多个任务和会话的应用由仓库共享锁串行执行。非空且预检通过的应用会捕获所有受影响路径并创建 `/rewind` 检查点；空差异和冲突不创建锚点。
- `/worktree remove <任务 ID>`：只清理没有改动或额外文件的副本。
- `/worktree remove <任务 ID> --discard`：明确丢弃副本中的全部内容，也适用于创建中断的半成品。任务历史与锁文件保留。

工作中的任务持有操作系统锁，管理命令不能操作其副本；进程退出会自动释放锁。应用后需在主目录审查和验证，再显式清理。Apply 与 patch 使用同一临时 index 的 raw `-z --no-renames` 计划捕获常规文件内容和权限；rename 捕获新旧两路径，symlink、gitlink 等检查点不支持的类型会拒绝应用。`/rewind` 不保证进程崩溃、外部并发写入或目录元数据恢复。单次差异输出限制为 64 MiB，超限报错并保留现场。不要删除正在使用的锁文件，也不要同时用外部编辑器或 Git 命令改写正在应用的主目录文件。

worktree 提供文件副本隔离；文件访问和命令执行仍由现有沙箱与权限规则约束，显式授予的宿主权限继续有效。

## 子任务证据

允许 evidence 的子代理会自动收到自己任务的近期凭证引用，受连续性投影总预算限制；引用本身不表示执行成功。子代理的 `nekocode_submit_result` 可选 `evidence_ids`（最多 16 个唯一的 evidence 引用），省略时保持原有交接方式。父宿主在子执行最终保存后核对该 task/attempt，并在 task 工具结果附上 resolved/unknown/wrong_scope/error 关联结果；resolved 仅证明记录关联，原执行失败仍会原样标出。父模型可通过 `evidence(task_id="…", attempt_id="…", action="list"/"inspect")` 重查当前会话下的指定子执行，不能选择其他父会话。
