# Capability gaps under consideration

[简体中文](COMPARISON_GAPS.md)

When comparing Claude Code, Codex, Pi and CodeBuddy, prioritize concrete user tasks, current behavior and reproducible acceptance criteria. Evaluate compatibility first for ecosystem gaps.

| Candidate | Trigger and acceptance criteria |
| --- | --- |
| `CwdChanged` hook (P2) | The project root is fixed at startup. If in-session switching is added, define session ownership and verify the event fires only after a committed switch. |
| `acceptEdits` | Check coverage for in-workspace edits, explicit ask/deny, Plan and external paths. Revisit only if a user needs behavior existing rules cannot express. |
| Child `permissionMode` | Children inherit parent approval settings. If a child needs per-call confirmation under an automatic parent, verify that it can only narrow access, revocation is immediate and deny rules and tool limits hold. |
| Network egress | Define target platforms and acceptance tests for non-Linux isolation, corporate proxy chains, SSH or UDP once a deployment needs them. [Current network boundary](../developers/NETWORK_EGRESS.en.md) |

A proprietary plugin marketplace, cloud collaboration, matching a competitor’s hook count, removing built-in approvals and simulating unreported provider costs are outside the current scope. Submit items independently, delivering shared prerequisites first.
