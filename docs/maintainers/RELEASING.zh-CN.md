# 发布清单

[English](RELEASING.md)

官方版本由发布负责人创建。补丁版本用于兼容修复；次版本可新增功能，须记录迁移步骤。1.0 前公开 Go API 可在次版本变更，每项不兼容改动都须进入更新日志。

1. 在干净的 `master` 选择已通过 CI 的提交。将两份更新日志的 `Unreleased` 条目移入 `docs/users/releases/vX.Y.Z.md`，以 `# vX.Y.Z - YYYY-MM-DD` 为标题，依次用 `## English` 和 `## 简体中文` 分节，两种语言都要列出不兼容改动与迁移步骤。在[中文](../users/releases/CHANGELOG.md)和[英文](../users/releases/CHANGELOG.en.md)更新日志的 `Unreleased` 下方添加 `## vX.Y.Z - YYYY-MM-DD`，链接到对应语言的章节。
2. 运行[贡献指南](../policy/CONTRIBUTING.md)中的本地验证，在至少一个支持平台启动 TUI，并在临时目录测试安装器。
3. 创建并推送带注释的 SemVer 标签，例如 `git tag -a vX.Y.Z -m "vX.Y.Z"`、`git push origin vX.Y.Z`。等待[发布流水线](CI_CD.md)完成。
4. 下载四个平台二进制、`sbom.spdx.json` 和 `SHA256SUMS`，运行 `sha256sum -c SHA256SUMS` 并核对构建证明。用 `sh scripts/install.sh --version <tag> --dir <temporary-directory>` 实装，检查 `go version -m` 和 TUI 版本。公告前审阅生成的 Release Notes。
5. 已公开产物或摘要错误时，立即删除错误 Release，修复后发布新补丁版本。不得移动已发布标签或替换同标签资产。
