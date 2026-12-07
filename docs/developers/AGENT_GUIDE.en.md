# Writing a role package

[简体中文](AGENT_GUIDE.md)

Save this manifest as `.nekocode/roles/reader/role.yaml`. The directory name must match `id`. Install user-wide packages in `~/.nekocode/roles/`. One manifest can serve both a main session and a delegated task.

```yaml
schema_version: 2
id: reader
name: Reader
description: Review code and cite file locations.
instructions: Read the relevant files and distinguish verified findings from questions.
tools: [builtin/read, builtin/grep]
skills:
  - use: builtin/check
    load: on_demand
mcp:
  - use: user/handbook
    tools: [lookup]
    required: false
```

```sh
nekocode-tui role list
nekocode-tui role inspect project/reader --as main
nekocode-tui role inspect project/reader --as delegated
nekocode-tui --role project/reader
```

The default Standard agent can delegate with `task(profile="project/reader", prompt="…")`. Use qualified IDs for ambiguous names. Named main roles support Standard and Plan. A manifest with `model` restricts model selection. Delegated roles also receive a handoff tool. `run_as.delegated.allow_task_skills` defaults to false. Enabling it lets callers add model-invocable skills.

`max_steps` accepts 1–200. A delegated role defaults to 150 when omitted or zero. Use a configured reference such as `relay/fast-review` for `model`, or leave it empty to inherit the main model. `run_as.delegated.isolation` selects a shared workspace or worktree. Inbound `a2a.skills` entries supply `id`, `name`, `description` and `tags`.

## Binding skills and MCP

Qualify skills with `builtin/`, `user/`, `project/` or `self/`. `load: always` preloads the body. `on_demand` starts with a description and allows up to 16 KiB of formatted content. Dependencies are required by default. `required: false` allows a missing dependency to be skipped. `role inspect` checks the local manifest. Activation verifies MCP connectivity and selected methods. Missing required dependencies block startup. Restart after editing the main role manifest.

`self/` MCP comes from the role’s `.mcp.json`. `project/` and `user/` refer to their respective shared manifests. List allowed methods explicitly. Project and package stdio services run on the host. Interactive delegation can ask at startup. Main roles and unattended runs need prior approval. Run the first command to inspect the fingerprint, then the second after checking it. Use a qualified source for OAuth login too.

```sh
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main
nekocode-tui role mcp-approve user/debugger self/dev-tools --as main --fingerprint <fingerprint>
nekocode-tui role mcp-login user/debugger self/docs
```

## Continue with another role

Launch the new role in the original working directory and select the session with `/sessions`. Role fingerprints use the parsed manifest and bindings. Comments and indentation do not change identity. Public conversation carries over. Private tool records, images and todos remain bound to role and version. Missing historical authorship or version cannot be inferred.

## Isolated worktrees

`isolation: worktree` snapshots staged, unstaged and non-ignored new files in a repository with an existing commit. The subtask gets its own working directory, index, process and tool state, without MCP. Resume reuses the same copy. `shared` uses the current workspace. Both obey approval and sandbox rules.

Application checks the diff first, retains the copy on conflict and creates a rewind checkpoint for nonempty changes. The diff limit is 64 MiB. `/worktree remove <id>` cleans up only a clean copy. `--discard` explicitly discards its contents. Active copies are locked. [Inspect and apply worktrees](../users/tasks/TASK_GUIDE.en.md) · [Subtask handoff](AGENT_HARNESS.en.md)
