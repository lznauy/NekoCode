# CI 与发布流水线

[English](CI_CD.en.md)

## 分支与触发条件

推送到 `master` 或向其提交 PR 时，[CI](../../.github/workflows/ci.yml) 按路径选择检查，`CI / gate` 汇总结果。发布调用同一编排并强制运行全部检查。

| 变化范围 | 检查 |
| --- | --- | --- |
| Go、模块文件、嵌入资源、离线评测、HTTP API 契约 | gofmt、build、test、vet、race、govulncheck、Windows 入口交叉编译、架构边界和离线评测。 |
| `website` 中非 Markdown 文件 | 官网 lint 与构建。 |
| `.github`、`scripts` | Actionlint、ShellCheck、安装器、路径分类和 Star History 生成器测试。 |
| Markdown | 离线检查本地链接及标题锚点。 |

## 发布门禁与构建

[Release](../../.github/workflows/release.yml) 验证完整 SemVer、远端 annotated tag 对象、剥离后的提交、checkout SHA 及中文更新日志的同名日期章节。手动触发须传已存在的 tag；验证、构建、发布使用该 tag 的 SHA。重跑不会包含之后合入 `master` 的修复。

Linux amd64/arm64 用 Zig 交叉编译，macOS 在对应 runner 上构建。`-trimpath` 和 `-ldflags` 将版本写入 `nekocode/internal/version.Version`。中间产物保留 7 天。普通 CI 只读，只有最终发布任务可写 Release、请求 OIDC token 和签发构建证明。安装器校验下载摘要后才替换程序，v0.4.2 使用内置摘要。[发布及失败处理清单](RELEASING.zh-CN.md)

## 仓库维护

[Star History](../../.github/workflows/update-star-history.yml) 每六小时或手动生成浅色、深色 SVG，写入独立 `star-history` 分支。首次启用先生成并验证资源，再在 README 引用。Go、npm 和 Actions 依赖由维护者按需提交 PR 更新。
