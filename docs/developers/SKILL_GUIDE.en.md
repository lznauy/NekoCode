# Writing a skill

[简体中文](SKILL_GUIDE.md)

Define the trigger and workflow in `.nekocode/skills/change-review/SKILL.md`. Each skill occupies one directory. `name` is its invocation ID. The model uses `description` to decide when to load the body.

```markdown
---
name: change-review
description: Use when the user requests a review of a code change.
---

Read the change and its direct callers. For each finding, give its location, trigger and impact. Record checks performed and conclusions still unverified.
```

Run `/workspace reload`, invoke `$change-review` with a review scope in a fresh session and check the active path and errors with `/skills`. Reloading leaves earlier skill text in history. Copy shared skills to the user skill directory. Reference a bundled skill as `self/change-review` in a role manifest. [Installation and precedence](../users/configuration/EXTENSIONS_GUIDE.en.md)

## Loading and permissions

- Omit `context` or use `inline`. `disable-model-invocation: true` allows only manual invocation and excludes the skill from model discovery, `task.skills` and role preloads. `context: fork`, `allowed-tools`, `agent`, `max_steps` and `context_window` fail validation even when empty.
- Put long checklists and templates in `references/` and `templates/` and state when to read them. The runtime supplies resource paths. Scripts do not run automatically. Write output to the workspace. If loading exceeds its budget, shorten the body or file list.
- In a role manifest, pair `use: project/change-review` with `load: always` or `on_demand`. The [role](AGENT_GUIDE.en.md) controls execution permissions, steps and tools. Use [hooks](HOOK_GUIDE.en.md) for deterministic event checks.
