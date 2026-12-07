# NekoCode 文档

[English](README.en.md)

第一次使用，从[安装、接入模型和首次对话](users/USER_GUIDE.md)开始。该指南也列出了日常操作、任务、配置和外部接入的入口。升级前查看[更新日志](users/releases/CHANGELOG.md)，遇到问题按[故障现象](users/support/TROUBLESHOOTING.md)排查。

## 二次开发

| 目标 | 指南 |
| --- | --- |
| 定义角色与工作流 | [角色包](developers/AGENT_GUIDE.md) · [技能](developers/SKILL_GUIDE.md) · [Hook](developers/HOOK_GUIDE.md) |
| 控制工具和任务 | [Go 工具](developers/TOOL_GUIDE.md) · [网络出口](developers/NETWORK_EGRESS.md) · [工作模式](developers/INTERACTION_MODES.md) · [子任务交接](developers/AGENT_HARNESS.md) |
| 嵌入应用或编写客户端 | [Runtime 应用](developers/RUNTIME_APP_GUIDE.md) · [HTTP/SSE](developers/RUNTIME_HTTP_API.zh-CN.md) · [Headless NDJSON](developers/STREAM_JSON.md) · [ACP](developers/ACP.md) · [A2A](developers/A2A.md) · [图片附件](developers/IMAGE_ATTACHMENTS.md) |

## 维护项目

[整体架构](maintainers/ARCHITECTURE.md) · [状态所有权与一致性](maintainers/ARCHITECTURE_BOUNDARIES.md) · [A2A 适配器](maintainers/A2A.md) · [CI/CD](maintainers/CI_CD.md) · [发布清单](maintainers/RELEASING.zh-CN.md) · [开发规划](plan/README.md)

## 参与与支持

[贡献指南](policy/CONTRIBUTING.md) · [行为准则](policy/CODE_OF_CONDUCT.zh-CN.md) · [项目治理](policy/GOVERNANCE.zh-CN.md) · [支持范围](policy/SUPPORT.zh-CN.md) · [安全报告](policy/SECURITY.zh-CN.md) · [MIT 许可证](../LICENSE)

## 文档维护

按主要读者选择目录。同一主题保留一对中英文页面，两页互链；其他页面引用对应语言的说明。现状变更写入所属指南，未交付设计写入规划。更新链接时同时检查仓库首页、包内指南和 CI 引用。项目首页见[简体中文](../README.zh-CN.md)，构建细节见[构建说明](../build/README.md)。
