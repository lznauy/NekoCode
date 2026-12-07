# Replacing resources during background work

[简体中文](SUPER_AGENT_ASYNC.md)

Background tasks can already retain their tools across foreground session switches. Extension removal, MCP replacement and full configuration rebuilds still wait for active users. [Current scheduling boundaries](../developers/INTERACTION_MODES.en.md)

Lease each concrete service instance. Bind new tasks to its replacement, let older tasks release the original on completion or cancellation, and destroy it after the last lease. Logout and revocation take effect immediately.

Test same-name replacement, extension removal, queued cancellation, startup failure, duplicate release and shutdown. Check for premature closure and leaks. Restart still requires explicit recovery and worktrees still require explicit application.
