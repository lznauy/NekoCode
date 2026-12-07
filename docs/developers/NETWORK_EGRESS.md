# Shell 出站域名限制

[English](NETWORK_EGRESS.en.md)

在 Linux 原生沙箱中，`permissions.sandbox` 可给 Shell 规则设精确域名上限。规则与本次工具请求、多条命中规则均取交集，限制作用于整次调用。命令审批单独判断。

```json
{
  "permissions": {
    "sandbox": {
      "shell(curl *)": {
        "sandbox_mode": "workspace-write",
        "outbound_domains": ["example.com"]
      }
    }
  }
}
```


配置缺省或 null 沿用 `network`；`[]` 要求隔离断网。非空数组仅允许精确域名的 HTTP 80 和 HTTPS CONNECT 443。域名规范化大小写、尾点和 IDNA，不含子域名、通配符、IP、端口或 URL。`host` 模式与域集合不兼容。审批卡显示最终集合，持久授权绑定 `net.outbound` 与域集合。

代理拒绝私网、回环和混合公私 DNS 结果，拨号使用已验证 IP。重定向目标需重新匹配。TLS 端到端透传。UDP、任意端口、本机服务和上游代理链不受支持。目标拒绝返回 403 或 CONNECT 错误；无法建立命名空间时返回 `NetworkIsolationError`，不会切换到宿主网络。

验证覆盖空集、交集、DNS、取消和并发隔离。无法创建命名空间时集成测试可能跳过，请区分通过和跳过。[域集合实现](../../bot/extension/tool/runtime/netpolicy) · [原生沙箱](../../bot/extension/tool/runtime/sandbox/impl)
