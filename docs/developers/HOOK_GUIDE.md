# 编写和调试 Hook

[English](HOOK_GUIDE.en.md)

Go 宿主用 `LoadPluginHooks` 加载 v1 配置，再向 Policy 注册条目。创建 `hooks.json` 和 `hooks/protect-env.js`，用下面的规则在写入前检查目标文件。`matcher` 按 Go 正则完整匹配工具名，`timeout` 单位为毫秒。

```json
{
  "version": 1,
  "PreToolUse": [
    {
      "id": "protect-env",
      "mode": "guard",
      "matcher": "write|edit",
      "hooks": [
        {
          "type": "js",
          "path": "hooks/protect-env.js",
          "timeout": 1000
        }
      ]
    }
  ]
}
```

```javascript
function hook(event) {
  const filename = String(event.args.path).split(/[\\/]/).pop();
  if (filename === ".env") {
    return {decision: {action: "reject", reason: "Use the example configuration file."}};
  }
  return null;
}
```

默认客户端和 v2 角色不会自动扫描 `hooks.json`。宿主须显式注册，`/hooks active` 或 `/hooks PreToolUse` 可检查实际启用项。Go 宿主也可直接注册 `policy.Hook`。配置事件完整字段见[插件契约](../../agent/policy/internal/plugin/README.md)。

## 事件、决定与状态

`SessionStart/End`、`RunStart/End`、`UserPromptSubmit`、`PreModel` 和 `Stop` 覆盖会话和模型生命周期。`PreToolUse` 可拒绝调用，`PostToolUse` 和 `PostToolUseFailure` 观察执行结果，`PostToolBatch` 包含被阻止的项。`FileChanged` 只观察内置 write/edit 的实际变更。另有 `SubagentStart/Stop` 和 `PreCompact/PostCompact`。

`guard` 出错时拒绝，`observer` 失败时记录诊断。合并优先级为 stop、reject、continue；提示全部保留。条目内动作依次执行，共用状态快照，各自的 `state_patch` 在整条成功后提交。JS 每次用新 VM，`state.ints` 和 `state.strings` 每条目限 256 项、64 KiB。普通状态按 run 重置，会话状态按会话重置。

显式 guard 仅适用于 `UserPromptSubmit`、`PreModel`、`PreToolUse`、`Stop`。未填写模式时，只有 `PreToolUse` 和 `Stop` 默认按 guard 处理失败；显式 observer 返回控制决定会记为错误。

### 观察审批与拒绝

`PermissionRequest`、`PermissionDenied` 只供观察。`args` 中的 `call_id`、`source`、`tool_args` 标识调用、审批或拒绝来源及参数快照；`kind` 和 `approval` 描述实际审批范围。父级观察可通过 `actor_id` 区分子任务。模式过滤或普通工具失败不会产生审批拒绝事件。

## 命令动作与诊断

命令从插件根目录启动，从 stdin 读一个 JSON 事件，stdout 写结果，stderr 写诊断。默认解析 JSON，文本提示设 `output_format: "text"`。非零退出视为失败。JS 和配置各限 1 MiB，默认超时 5000 ms，单动作最长 60000 ms，单事件预算 30 秒。命令输出每流限 4096 字节，结构化结果不能截断。

用 `Policy.Inspect()` 核实注册结果，按 `run_id` 和 `evaluation_id` 关联 `hook_audit`、`hook_command` 和 `hook_resolved`。修改 JS 后重新加载并注册。[可运行的 Go 宿主示例](../../examples/hooks-guard) · [事件和返回类型](../../agent/policy/contract/types.go)
