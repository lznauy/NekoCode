# Restricting shell network access

[简体中文](NETWORK_EGRESS.md)

In the native Linux sandbox, `permissions.sandbox` limits shell rules to exact domains. The effective set is the intersection of matching rules and the tool request, and applies to the whole call. Command approval is evaluated separately.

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


An omitted or null config field retains `network` behavior. `[]` requires an isolated offline environment. A nonempty set permits HTTP on 80 and HTTPS CONNECT on 443 for exact domains. Matching normalizes case, trailing dots and IDNA. Subdomains require separate entries. Wildcards, IPs, ports and URLs are rejected. Host mode is incompatible with a domain set. The approval card displays the effective set and a persistent grant binds `net.outbound` to that scope.

The proxy rejects private, loopback and mixed public/private DNS answers and dials the verified IP. Redirect destinations are checked separately. TLS passes through end to end. UDP, arbitrary ports, local services and upstream proxy chains are unsupported. A rejected destination returns 403 or a CONNECT error. Unavailable namespace isolation returns `NetworkIsolationError` without switching to host networking.

Verify empty sets, intersections, DNS handling, cancellation and concurrent isolation. Integration tests can skip when namespaces are unavailable. Distinguish skips from passes. [Domain sets](../../bot/extension/tool/runtime/netpolicy) · [Native sandbox](../../bot/extension/tool/runtime/sandbox/impl)
