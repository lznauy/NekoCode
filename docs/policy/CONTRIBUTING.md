# 贡献指南

[English](CONTRIBUTING.en.md)

从 [go.mod](../../go.mod) 指定的 Go 版本开始。交叉编译 CGO 依赖可用 Zig；开发 `website` 官网需 Node.js 20.9.0 或更高版本。涉及公开接口、依赖或安全边界时，先按[治理约定](GOVERNANCE.zh-CN.md)讨论。

## 代码与验证

每个改动聚焦一个任务。保留错误和取消语义，注释解释约束或取舍。新增行为与修复应有对应的可观察行为测试。修改提示词时核对 `agent/prompt` 的字节级 golden 测试。用 gofmt 格式化修改的 Go 文件，并运行：

```sh
go build ./...
make -f build/makefile test
go vet ./...
make -f build/makefile test TEST_FLAGS=-race
govulncheck ./...
```

全量测试通过 Make 为每个包分配临时用户目录。直接运行 `go test` 仍可能写入本机诊断日志。单独测试一个包时，在仓库根目录运行 `go test -exec="sh '$PWD/scripts/test-home.sh'" ./internal/app` 也能隔离日志。

子任务回归可运行下列命令。可选的真实模型验收读取本机配置并产生调用费用。

```sh
go test ./client/tui -run 'Hundred|TaskListRefresh|TaskHistory' -count=1
go test ./tools/executor -run TaskQueue -count=1
NEKOCODE_SUBAGENT_LIVE=1 go test ./internal/app -run '^TestSubagentLiveModelAcceptance$' -count=1 -v
```

## 提交与文档

提交应可独立回滚，说明改动、原因及关联 issue。按 [PR 模板](../../.github/PULL_REQUEST_TEMPLATE.md)填写摘要、测试计划和手工验证结果。用户可见变化补入[更新日志](../users/releases/CHANGELOG.md)。同步维护相关主题的中英文版，目录与链接约定见[文档入口](../README.md)。

安全敏感改动说明威胁模型、信任边界和失败行为，并检查新依赖的维护状态。[架构边界](../maintainers/ARCHITECTURE_BOUNDARIES.md) · [CI 门禁](../maintainers/CI_CD.md) · [行为准则](CODE_OF_CONDUCT.zh-CN.md)
