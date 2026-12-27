# 模型、项目与权限配置

[English](CONFIGURATION_GUIDE.en.md)

## 配置模型

`~/.nekocode/config.json` 的 `active` 写作 `provider/model`，其中 model 可用别名。每个 provider 共用 `base_url`、`api_key` 和默认 `protocol`（`openai`、`openai-responses` 或 `anthropic`）。模型条目可用 ID 字符串或对象。顶层字段用小写，禁止重名。用 `nekocode-tui model list --json` 检查，`/model` 切换。

`context_window` 优先于公共目录、内置兼容表和系统默认值。目录按服务地址和模型 ID 匹配，缓存 24 小时，更新在下次启动生效。设 `NEKOCODE_MODEL_CATALOG_OFFLINE=1` 可离线使用。`reasoning_effort` 留空或用 `auto` 采用模型默认值，`/effort` 列出已识别档位。

所有会话统一使用精简提示，连续出现相同失败时会给出提醒。普通任务的待办用于展示进度，Goal 和 Super Agent 保留交付检查。旧会话和模型配置中的引导策略会被忽略。

上下文紧张时，系统会优先缩短有完整存档的旧检索结果，按预计缺少的 token 数从旧到新处理，保留最近四批工具结果。仍然超出预算时再尝试摘要。

使用 `/goal delegate` 委托验收时，模型需要在当前运行中提供成功的工具执行记录。只更新待办、最后一次执行失败、测试未选中或进程仍在运行时，完成声明会转入人工复核。成功记录只能证明执行成功，交付是否符合需求仍由模型判断。可用 `/goal check <命令>` 指定独立验收命令。

`auto_compact_percent` 为 1–99，默认 80。`compaction_model` 默认跟随 `active`。`max_concurrent_subagents` 省略或为 0 时并发上限为 8。设置界面保存后影响后续调度，手改主配置后重启。

## 项目工作空间

从项目根目录启动。主 Agent 和子任务读取该目录的 UTF-8 `NEKOCODE.md`（最多 128 KiB），压缩后仍保留。文件访问由权限控制。`/workspace` 查看来源与错误，`/workspace reload` 在任务间刷新项目规范、角色、技能和 MCP。无效文件保留上次有效配置，删除后重载会撤销定义。

`/index status` 查看根目录、文件数、语言和监听状态。`/index rebuild` 将旧库保存在 `.nekocode/index-backup-*` 后重建。先关闭同项目中其他打开索引的实例，保留正在使用的锁文件。

## 审批与权限

用 `/permission` 选择模式。manual 按规则询问；auto 让 Jev 判断未匹配规则的 shell 调用，危险或无法判定时交给规则处理；full 跳过常规审批，仍受显式拒绝和模式限制。规则优先级为 deny、ask、allow。审批前核对调用、编辑预览、工作区和域名。「始终允许」记住所示项目及范围。

MCP 规则使用审批卡显示的完整名称（如 `mcp__fs__read_file`），保留大小写和转义。记住动态 shell 调用只绑定完整命令。v3 持久授权在 `permissions/<项目路径哈希>/permissions.json`；遇到不支持的版本先退出并备份，再移走对应文件重新授权。[Shell 出站域名限制](../../developers/NETWORK_EGRESS.md)

Jev 读取 `jev.api_key` 或 `TYPESAFE_API_KEY`。`enabled: false` 关闭 Jev。压缩筛选阈值 `keep_threshold` 默认 0.2，范围 0–1，设为 0 保留全部旧结果。审批使用单独阈值。

## 主配置完整示例

按需保留字段，替换路径和示例凭据。`workspaces[].access` 接受 `read-only` 或 `read-write`。[图片模型](../daily/IMAGES.md) · [其他配置文件位置](../support/DATA_DIRECTORY.md)

`image_understand_models` 配置一项就能使用 `fast` 和 `accurate`，名称可自定且须唯一。两种识图模式默认使用第一项。升级前配置了多个服务时，请把希望继续使用的服务放在首位。

如果视觉模型已在 `providers` 中配置，可将图片模型条目写成 `{"name":"vision","model_ref":"my-provider/my-vision"}`。把 `model_ref` 换成已有的服务商名和模型别名（无别名时用模型 ID）。该条目沿用所引用模型的地址、密钥、协议和模型 ID，不能单独覆盖这些字段。切换主模型不会改变引用。独立配置的写法见下方示例。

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
      "name": "vision",
      "provider": "tencent",
      "api_key": "your-tokenhub-key",
      "model": "hy-vision-2.0-instruct",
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

## 其他安装方式

安装脚本支持 `--version <tag>` 和 `--dir <path>`。从源码构建可运行 `go build -o nekocode-tui ./cmd/nekocode`，Go 版本见 [go.mod](../../../go.mod)。[默认安装](../USER_GUIDE.md)
