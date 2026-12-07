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

`isolation: worktree` 基于已有 Git 提交捕获当前暂存、未暂存及非忽略的新文件。子任务保留自己的工作目录、索引、运行进程和工具状态；不继承 MCP。恢复时复用同一副本。`shared` 则使用当前工作区。两者都受审批与沙箱约束。

应用差异前预检，冲突保留副本，非空应用建立回退检查点。差异上限 64 MiB。`/worktree remove <id>` 仅清理干净副本，`--discard` 显式丢弃内容。活动副本受锁保护。[查看与应用工作树](../users/tasks/TASK_GUIDE.md) · [子任务交接](AGENT_HARNESS.md)
