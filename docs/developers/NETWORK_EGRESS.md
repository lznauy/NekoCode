# Shell 出站域名与沙箱隔离限制

[English](NETWORK_EGRESS.en.md)

在 Linux 原生命名空间沙箱与 macOS Seatbelt 沙箱中，`permissions.sandbox` 可给 Shell 规则配置出站域名、敏感读屏蔽与工作区写保护。白名单（`outbound_domains`）对命中规则与本次请求取交集；拒绝类限制（`denied_domains`、`deny_read`）对所有命中子命令取并集。命令审批单独判断。

```json
{
  "permissions": {
    "sandbox": {
      "shell": {
        "deny_read": [".env"],
        "allow_read": ["~/.ssh/known_hosts"],
        "upstream_proxy": "env"
      },
      "shell(curl *)": {
        "sandbox_mode": "workspace-write",
        "outbound_domains": ["example.com", "*.npmjs.org"],
        "denied_domains": ["secret.npmjs.org"]
      }
    }
  }
}
```

`outbound_domains` 缺省或 null 沿用 `network`；`[]` 要求隔离断网。非空数组允许通过内置双协议代理访问 80/443 端口的 HTTP、HTTPS CONNECT 及 SOCKS5 CONNECT（自动注入 `HTTP_PROXY`、`HTTPS_PROXY`、`ALL_PROXY`、`SOCKS_PROXY`）。域名规范化大小写、尾点和 IDNA，支持精确域名与受控单前缀通配符（`*.example.com`，仅匹配子域名；拒绝 `*.com`、裸 IP、端口和 URL）。`denied_domains` 始终优先于 `outbound_domains`，并在审批卡片中展示、随项目长期授权持久化，防止后续请求丢弃已审批的黑名单限制。`host` 模式与域名限制不兼容。

代理默认拒绝私网、回环、链路本地/云元数据（IMDS）及混合公私 DNS 结果，并直接拨号已验证 IP。在需要串联企业/上游代理的内网环境中，可配置 `upstream_proxy` 为 `http://`、`https://`、`socks5://`、`socks5h://` 代理地址（支持认证凭据），或设为 `"env"` 继承宿主 `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`/`NO_PROXY`；本地代理仍会先校验白名单与 `denied_domains` 再向上游转发，`NO_PROXY` 目标回退为直接公网校验拨号。重定向目标会重新校验；TLS 端到端透传；不支持 UDP、任意端口和本机服务。被拒绝的请求返回 403 或 SOCKS5 拒绝码，并以结构化 `sandbox_egress_denied` 反馈；无法建立隔离时返回 `NetworkIsolationError`，绝不回退到宿主网络。

可写工作区默认只读锁定高危持久化路径（`.git/hooks`、`.git/config`、worktree `.git` 指针文件、`.gitmodules`、`.vscode`、`.idea`、`.mcp.json` 及 shell 启动脚本，覆盖 monorepo 1~3 层子目录）；如需允许改写 `.git/config` 可设置 `allow_git_config: true`。Linux 与 macOS 默认自动隐藏常见宿主机凭据路径（`~/.ssh`、`~/.aws`、`~/.gnupg`、`~/.kube`、`~/.docker/config.json`、`~/.npmrc`、`~/.netrc`、`~/.pypirc`），可通过 `allow_read` 按需放开。全局 `shell` / `shell(*)` 规则中的 `deny_read` 会自动同步生效到内置文件读取工具（`read`、`grep`、`glob`、`list`、`tree`、`diff`）。

验证覆盖空集、交集、通配符、黑名单优先、SOCKS5、DNS 绑定、取消和并发隔离。[域集合实现](../../tools/netpolicy) · [沙箱实现](../../tools/sandbox/impl)
