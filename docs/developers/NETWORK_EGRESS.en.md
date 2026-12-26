# Restricting shell network and sandbox access

[简体中文](NETWORK_EGRESS.md)

In the Linux native namespace sandbox and macOS Seatbelt sandbox, `permissions.sandbox` restricts shell rules by domain, filesystem read masks, and workspace write protections. Domain allowlists (`outbound_domains`) intersect across matching rules and the tool request; deny restrictions (`denied_domains`, `deny_read`) union across matching subcommands. Command approval is evaluated separately.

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

An omitted or null `outbound_domains` retains `network` behavior. `[]` requires an isolated offline environment. A nonempty set permits HTTP on port 80 and HTTPS CONNECT / SOCKS5 CONNECT on ports 80 and 443 (`HTTP_PROXY`, `HTTPS_PROXY`, `ALL_PROXY`, `SOCKS_PROXY`). Matching normalizes case, trailing dots, and IDNA, and supports exact domains plus constrained leading wildcards (`*.example.com`, matching subdomains only; single-label wildcards such as `*.com`, IPs, ports, and URLs are rejected). `denied_domains` always takes precedence over `outbound_domains` and is surfaced in approval prompts and persisted in project capability grants so remembered grants cannot drop domain exclusions. `host` mode is incompatible with domain restrictions.

By default, the proxy rejects private, loopback, link-local/IMDS, and mixed public/private DNS answers and dials the verified IP directly. For corporate/intranet environments, set `upstream_proxy` to an explicit `http://`, `https://`, `socks5://`, or `socks5h://` proxy URL (with optional credentials) or `"env"` to inherit host `HTTP_PROXY`/`HTTPS_PROXY`/`ALL_PROXY`/`NO_PROXY`; domain allowlist/denylist checks are still enforced before forwarding, and `NO_PROXY` targets fall back to direct verified dialing. Redirect destinations are checked separately. TLS passes through end to end. UDP, arbitrary ports, and local services remain unsupported. Denied requests return 403 / SOCKS5 refusal and are surfaced as structured `sandbox_egress_denied` diagnostics. Unavailable isolation returns `NetworkIsolationError` without falling back to host networking.

Writable roots automatically lock high-risk persistence paths (`.git/hooks`, `.git/config`, worktree `.git` pointer files, `.gitmodules`, `.vscode`, `.idea`, `.mcp.json`, and shell rc files — including nested monorepo subdirectories up to 3 levels deep). Set `allow_git_config: true` to leave `.git/config` writable. Common host credential paths (`~/.ssh`, `~/.aws`, `~/.gnupg`, `~/.kube`, `~/.docker/config.json`, `~/.npmrc`, `~/.netrc`, `~/.pypirc`) are hidden by default on Linux and macOS unless opened via `allow_read`. Global `shell` / `shell(*)` `deny_read` entries also apply to built-in file read tools (`read`, `grep`, `glob`, `list`, `tree`, `diff`).

Verify empty sets, intersections, wildcards, deny precedence, SOCKS5, DNS pinning, cancellation, and concurrent isolation. [Domain sets](../../tools/netpolicy) · [Sandbox implementations](../../tools/sandbox/impl)
