# 安全策略

[English](SECURITY.md)

安全修复覆盖最新带标签版本和 `master`。请通过私有渠道报告漏洞，避免在公开 issue 中披露。[邮件](mailto:lznauyfine@gmail.com) · [GitHub 私有漏洞报告（启用时）](https://github.com/lznauy/NekoCode/security/advisories/new)

附上版本或提交 SHA、影响、最小复现及已知缓解措施。维护者会在七天内确认收到完整报告，修复时间另定。请与维护者协调公开披露时间，为用户预留升级时间。

报告范围包括提示词注入、工具权限、Shell 与文件边界、凭据和日志泄露、出站请求、安装器及本机会话存储。涉及这些边界的改动应说明威胁模型，并增加相应的回归测试。

CI 用 `govulncheck` 检查可达漏洞。调用日志保存用量、端点来源和诊断哈希，省略提示词、请求正文、回复及凭据。工具执行受权限规则与沙箱限制。发布提供校验和、SBOM 及构建证明；安装器验证摘要后才替换程序。[审批配置](../users/configuration/CONFIGURATION_GUIDE.md) · [发布流程](../maintainers/CI_CD.md)
