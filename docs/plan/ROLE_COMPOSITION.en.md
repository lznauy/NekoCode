# Remaining role composition work

[简体中文](ROLE_COMPOSITION.md)

v2 role packages support main or delegated use by ID, built-in tools, skills, shared or private MCP and reopening a session under another role. See the [role guide](../developers/AGENT_GUIDE.en.md) for working fields and commands. The following designs remain open.

## Phase 3: role-scoped extensions

Add Goja tools, independent workflow hooks, private outbound A2A and a Standard `delegates` list. Discovery and offline inspection read metadata only. Connect services or execute callbacks when selected resources are activated. Run selected hooks in manifest order and preserve mandatory host policy precedence. Default sessions leave role-private resources inactive.

Publish tool names, descriptions and parameter schemas in stable request order. Pin the implementation for each task and retain valid bindings on failed updates. Reject pending execution after explicit removal or revocation. Inspection should show direct and delegated abilities, sources, required and optional dependencies, credential bindings and workspace limits. Shared services expose only each role’s selected methods.

Test in a fresh user directory with two roles using identically named private tools or MCP services concurrently. Cover unauthorized methods, missing required dependencies, optional services offline, isolated hook state, updates during approval, revocation, remote task identity and restart. Compare actual provider tools and message prefixes. Measure cache hits from reported usage.

## Phase 4 and separate handoff work

Move all entry points to v2 role loading and return an error on explicit legacy Plugin manifests. Deliver in-flight ownership transfer separately. Verify the incoming role’s workspace access and dependencies, pause new calls from the previous role, settle issued calls and invalidate unapproved ones. Then persist a single owner and handoff position. Route late receipts to their original call and do not resend a remote request with unknown outcome.

Transfer the user’s original constraints, public progress, remaining work and authorized evidence. Build new requests with the incoming role’s instructions, skills, tools and permissions. Test A → B → A, process exit, repeated handoffs, late receipts and isolated worktrees. Verify writes happen once and approvals stay with their origin. [Background resource leases](SUPER_AGENT_ASYNC.en.md)
