# 编写角色包

[English](AGENT_GUIDE.en.md)

将下列清单保存到 `.nekocode/roles/reader/role.yaml`，目录名须与 `id` 相同。用户级包放在 `~/.nekocode/roles/`。同一清单可供主会话或受托任务使用。

```yaml
schema_version: 2
id: reader
name: Reader
description: Review code and cite file locations.
instructions: Read the relevant files and distinguish verified findings from questions.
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
```

默认 Standard 主会话可用 `task(profile="project/reader", prompt="…")` 委托。角色重名时使用完整 ID。具名主角色可用 Standard 或 Plan，清单指定 `model` 时只能选择该模型。受托角色额外获得交接入口。`run_as.delegated.allow_task_skills` 默认关闭，开启后允许调用方追加可自动加载的技能。

`max_steps` 为 1–200，受托角色省略或填 0 时默认 150。`model` 填已配置的完整引用（如 `relay/fast-review`），留空跟随主模型。`run_as.delegated.isolation` 选择共享或独立工作树。入站 `a2a.skills` 每项提供 `id`、`name`、`description` 和 `tags`。

`max_tokens` 限制一次主任务或一次子任务尝试累计的输入与输出 token。预计输入达到剩余额度时停止，已发出的请求仍可能超额。省略时继承父级额度，显式 0 取消角色额度，负数无效。宿主设置的 `run_token_limit` 仍然生效。每次恢复重新计量，子任务用量不重复扣减父级额度。[用量与超额](STREAM_JSON.md#预算与限额)

### 在角色中启用只读工具编排

Standard 模式的前台角色可以在角色清单中声明：

```yaml
tools: [builtin/compose, builtin/read, builtin/grep, builtin/glob]
compose_max_calls: 24
```

省略 `compose_max_calls` 时默认为 12，也可以显式设置为 1 到 48 之间的整数。该字段只设置已启用的 compose 工具的预算。

模型可调用 `compose(code=...)`，用同步 JavaScript 串起有依赖的查询。外层函数体必须显式返回结果，例如用 `return main();` 调用自定义函数。只有末尾表达式或仅在内层函数中返回时，执行前检查会拒绝常见的漏写情形。例如，读取指针文件的第一行，再从该行所指的文件中取证：

```js
const next = tools.read("current.txt").match(/^1:(.+)$/m)[1].trim();
return tools.grep("release_id=", next);
```

小型 JSON 文件可以用 `tools.readJSON(path)` 直接取得解析后的值。它消耗一次原生读取，文件必须能在一次文本读取中完整返回；JSON 无效或结果被截断时会报错。

分段处理多个文件时，先用 `tools.remainingCalls()` 查询本段可用次数。每段脚本从角色配置的预算开始。若每组需要两次读取，剩余不足两次时，返回包含下一组位置和累计值的 JSON 字符串，下一段显式传入这些值继续。局部变量只在本次脚本内有效。

`tools.read({path, startLine, endLine})` 可取指定行，`tools.grep({pattern, path, glob, before, after})` 可控制匹配范围。独立查询可用 `tools.batch([{tool:"read",args:{path:"a.txt"}},{tool:"read",args:{path:"b.txt"}}])`。结果按输入顺序排列，每项含 `output` 或 `error`。符合并行条件的本地查询使用原生批执行器。所有子调用共享本段程序的调用预算。

默认直接返回的字符串上限为 4 KiB。超出时会报错，并用引号展示首尾各 128 个 UTF-16 码元，中间部分省略。如果所需证据位于省略处，可定向读取对应范围，或让脚本返回更小的汇总。

如果后续步骤需要完整结果，可在外层 compose 调用中传入 `save_result: true`。4 KiB 内仍内联返回；更大的字符串在 256 KiB 内可交给当前执行者的结果存储，沿用已加载凭据脱敏，返回短预览和文件引用。知道行号时可用 read 按行取回中段。知道客户 ID 等键值时，可用 grep 在结果文件中搜索；角色允许搜索时，回执会提示这一用法。超过 256 KiB 时需要缩小或拆分返回值。

角色需要反复执行同一段只读逻辑时，可以在角色 YAML 中定义 `compose_scripts`。例如，允许 `builtin/compose` 和 `builtin/read` 的角色可添加以下配置，然后调用 `compose({"script":"count_items","input":"items.json"})`。

```yaml
compose_scripts:
  count_items:
    description: "Count entries in the JSON array at the input path."
    code: |
      const rows = tools.readJSON(input);
      if (!Array.isArray(rows)) throw Error("Expected an array");
      return String(rows.length);
```

调用时 `script` 与 `code` 二选一。具名脚本接收可选字符串 `input`，默认空串，最多 8 KiB。每个角色最多声明 8 个脚本，名称沿用角色名格式，最长 64 字节。单行说明最多 256 字节，JS 函数体最多 8 KiB。工具定义只列脚本名和说明。脚本沿用当前角色的调用预算、权限和返回规则，内容变化会改变角色配置哈希。复用前请用代表性数据核对脚本逻辑。

对于格式固定的任务，脚本可以声明两个可选条件。下例只在最新用户消息中逐字出现“查询本期”且输入是 C 加四位数字时读取文件。

```yaml
compose_scripts:
  current:
    description: "按客户编号从本期 JSON 表查询，input 示例为 C0001"
    requires_text: 查询本期
    input_pattern: 'C[0-9]{4}'
    code: return JSON.stringify(tools.readJSON("current.json")[input] ?? null)
```

`requires_text` 区分大小写，按子串检查本次运行的最新用户文本。运行中收到的新指令会替换先前文本。引用和否定句也可能包含指定短语，改写措辞则可能失配。建议选用固定任务标记。声明 `input_pattern` 后必须传入字符串，按 Go 正则表达式匹配整个值。两个条件各限单行 256 字节，空值关闭对应检查。条件失败时，工具在执行 JS 和读取数据前返回错误，可按实际要求改用 `code`。

保存记录时可加外层参数 `record_label` 标识批次，例如 `{"record_header":"customer\trank","record_label":"五月","code":"return tools.tsv([{customer:'A',rank:1}])"}`。标签限单行 96 字节，需启用 `compose_records` 并返回记录对象或带表头的 TSV。

压缩后，框架按保存顺序列出最近至多四份已归档记录的标签和路径。目录最多占估算 512 token，且受剩余预算四分之一的限制。摘要同一行已包含路径和标签时，模型请求会省略该项。文件已删除、超出当前角色结果目录或会话混用角色时，目录会跳过相应引用。目录描述历史结果，源文件发生变化后需要重新核对。

对于通过 `compose` 内的原生 `read`（含 `tools.readJSON`）生成的保存记录，主代理在下一轮首次请求前检查最近四份可见记录的输入文件。框架按当前工作区权限在本地读取并比较 SHA-256，四份记录共享 4 MiB 的数据预算。内容变动时会提示模型重新计算当前值，历史问题仍可查原表。无权限、文件缺失、超出预算或重启后缺少版本信息时，模型会收到无法核验的提示。版本对照表只在执行器内存中保留。检测到变化且所有输入均可核验时，若最多有四个不同的源文件且每个请求路径不超过 96 字节，提示会列出经脱敏的原始请求路径。检查不会授予文件编辑权限。

检查只覆盖该次程序直接读取的文件。通过 `grep`、目录搜索、外部服务或其他记录间接获得的数据，以及本轮检查之后发生的修改，都需要另外核对。旧版保存且缺少依赖标记的记录不会自动检查。

对需要反复查询计算结果的角色，可在角色 YAML 中设置 `compose_records: true`（默认关闭，角色工具列表还需包含 `builtin/compose`）。外层设 `save_result: true`，程序可以直接 `return {answer: reply, record: rows.join("\n")}`。两个字段都是字符串。`answer` 最多 4 KiB，会和文件引用一起返回；`record` 最多 256 KiB，即使短于 4 KiB 也会单独保存。按行写入键值便于后续用 grep 查找。调用方用普通字符串返回时，仍按上面的大小规则处理。

如果后续步骤依赖固定列，可在同一次调用的外层传入 `record_header: "customer\trank\tdifference"`（分隔符是制表符）。程序返回带列名的 TSV 字符串。如果列名完全相同、只差顺序，compose 会按指定顺序移动每行对应的值，并在回执中给出数据行数。保存前检查最终脱敏文本的表头、行宽和空字段；缺列、重名或未知列会报错。只有表头表示零条数据。错误会指明行号；排名计算、行数和客户覆盖仍由工作流验证。

传入 `record_header` 就表示要保存表格，可以省略 `save_result`。只需文件时用 `return tools.tsv(rows)`，成功回执包含文件引用和数据行数；还需同时回答当前问题时用 `return {answer: reply, record: tools.tsv(rows)}`。显式传入 `save_result: false` 会在执行程序前报参数冲突。例如一行可以是 `{customer: "C0001", rank: 1, difference: 42}`。方法按外层表头选取对象自身的同名字段，自动生成表头和 TSV 文本，保持原行序。值可以是非空白字符串、有限数值或布尔值；空数组生成仅带表头的表。缺字段等错误会在 JavaScript 中抛出，程序可利用已有行修正并重试，无须再次读文件。格式化不占子工具调用预算，保存仍经过脱敏和最终校验。

角色已绑定 MCP 服务时，`tools.capability({action:"list",query:"关键词"})` 可查询目录，`inspect` 可查看参数。`call` 只允许角色授权且服务端明确声明 `readOnlyHint: true` 的方法。该标记是服务端声明，远程实现仍由服务提供方控制。调用时仍检查具体方法绑定和既有审批规则。

三个方法均返回普通工具的文本。每次子调用都检查当前角色、工作区和审批策略，执行或拒绝回执关联到外层调用。脚本在进程内独立的 QuickJS 运行时执行，JS 堆上限 16 MiB，子调用次数按角色配置，执行期限 15 秒，代码上限 8 KiB，默认内联返回上限 4 KiB。子代理和 Plan 模式使用各自已有的工具。

## 技能与 MCP 绑定

用 `builtin/`、`user/`、`project/`、`self/` 指定技能来源。`load: always` 预加载正文，`on_demand` 先给简介，格式化后限 16 KiB。依赖默认必需，`required: false` 允许缺失时跳过。`role inspect` 在本机检查清单，激活时检查 MCP 连接及具体方法。必需项缺失会阻止启动。更改主角色清单后重新启动。

`self/` MCP 来自角色目录的 `.mcp.json`，`project/` 和 `user/` 指向各自共享清单。明确列出允许的方法。项目或包内 stdio 服务在宿主上运行。交互委托可当场核对程序与参数，无人值守和主角色须预授权。先运行下面第一条查看指纹，核对后才执行第二条。OAuth 登录也用完整来源。

```sh
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main --fingerprint <fingerprint>
nekocode-tui role mcp-login user/debugger self/docs
```

## 换角色接着聊

从原工作目录以新角色启动，`/sessions` 选原会话。角色指纹基于解析后清单及绑定；注释、缩进调整不影响身份。公开对话保留，私有工具记录、图片及待办按角色和版本隔离。缺少作者或角色版本的历史不能推测归属。

## 独立工作副本

`worktree` 从 Git HEAD 创建。后台任务的 `snapshot` 还会复制暂存、未暂存和未被忽略的新文件。恢复任务时复用原副本。`shared` 直接使用主工作区。

主 Agent 用 `worktree_diff` 和 `worktree_apply` 审查、整合结果。单个任务传 `task_id`。批量处理时改传有序的 `task_ids` 数组，最多 32 个不同的任务。传给子 Agent 的任务正文包含分工标题和提示词。共享原始请求时，仍要说明每位子 Agent 负责的文件。通常让主 Agent 统一修改注册表、导入列表等共享文件。用户明确要求多个任务修改同一文件时遵循该分工。

审查时将每页的 `next_cursor` 作为下一次的 `cursor`。应用时传入相同的任务列表和末页的 `patch_id`。列表、次序或补丁发生变化都需要重新审查，包括只想合入其中一部分时。整批审查最多 64 MiB。

批量应用先检查整批目标文件的写入和编辑权限，再按顺序逐个执行。任一路径超出已授权的可写范围或需要额外审批时，预检会拒绝整批操作。当目标文本已有改动时，用任务初始基线、当前文件和任务结果进行三方合并。单项和批量 `worktree_apply` 都会跳过有冲突的文件，继续应用独立文件。Git 识别出的重命名会同时检查新旧路径。部分成功时，工具返回 `partially applied` 和冲突路径。整份预检失败则跳过该任务，其他错误会停止后续应用。即使工具返回错误，也要检查逐项结果，已应用的改动会保留在当前工作区。主 Agent 只补齐未应用的修改并验证，无需提交。整轮沿用同一回退检查点。

快照中相对原始 HEAD 新增或修改的文件可能包含用户尚未提交的内容。若子任务删除这些文件，或 Git 识别出它将这些文件重命名，`worktree_apply` 会保留原文件并报告冲突。文件与目录互换时也会保留冲突路径，避免只执行删除。发现超出分工的改动时，先让原任务修正补丁并重新审查。

合入前，系统会检查 Git 按当前路径的规则检出文件后能否还原父工作区的原始字节。如果换行转换会改写本地内容，该路径会报告冲突。Agent 工具仍可合入其他独立文件，手动应用则保留整份补丁供审查。

补丁是否已生效不明确时，可用 `worktree_verify(task_id)` 辅助判断。删除任务或会话时，只自动回收能确认与初始状态一致且从未应用过补丁的副本。仅在用户要求清理时使用 `worktree_remove(task_id)`，它只移除干净副本，移除后任务无法续跑。子 Agent 无权调用这四个工具。

### 外接应用

应用集成可直接使用结构化 [HTTP API](RUNTIME_HTTP_API.zh-CN.md#子任务工作树) 或 [Headless 控制请求](STREAM_JSON.md#子任务工作树)。各协议仍支持下方文本命令。

每轮发送一条斜杠命令。先用 `/worktree list --all` 查所属会话和任务 ID，切换到该会话后，用原始任务 ID 执行 `/worktree diff <id>`、`/worktree apply <id>`、`/worktree verify <id>` 或 `/worktree remove <id>`。命令返回文本，即使请求成功，也要读取消息判断有无冲突。手动 apply 命令应用当前补丁，不校验审查摘要。斜杠命令和结构化 API 按整份补丁应用，预检发现冲突时不写入任何文件。

| 协议 | 请求 | 读取结果 |
| --- | --- | --- |
| [HTTP](RUNTIME_HTTP_API.zh-CN.md) | POST `/input`，请求体为 `{"text":"/worktree list"}` | GET `/events?run_id=<run_id>&replay=1`，读取 `system_message` 事件的 `payload.content` |
| [Headless](STREAM_JSON.md) | `{"type":"user","uuid":"wt-1","message":{"role":"user","content":"/worktree list"}}` | 在 `result` 前读取 `type=system, subtype=message` 的 `message` |
| ACP | 用 `session/prompt` 发送单个文本块 `/worktree list` | 读取 `session/update` 中的 `agent_message_chunk` |

应用差异前预检，冲突保留副本，非空应用建立回退检查点。差异上限 64 MiB。`/worktree remove <id>` 仅清理干净副本，`--discard` 显式丢弃内容。活动副本受锁保护。[查看与应用工作树](../users/tasks/TASK_GUIDE.md) · [子任务交接](AGENT_HARNESS.md)
