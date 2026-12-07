# NekoCode documentation

[简体中文](README.md)

Start with [installation, model setup and your first conversation](users/USER_GUIDE.en.md). The guide also links to everyday commands, task management, configuration and integrations. Before upgrading, check the [changelog](users/releases/CHANGELOG.en.md). For errors, start with [troubleshooting by symptom](users/support/TROUBLESHOOTING.en.md).

## Building on NekoCode

| Goal | Guides |
| --- | --- |
| Define roles and workflows | [Role packages](developers/AGENT_GUIDE.en.md) · [Skills](developers/SKILL_GUIDE.en.md) · [Hooks](developers/HOOK_GUIDE.en.md) |
| Control tools and execution | [Go tools](developers/TOOL_GUIDE.en.md) · [Network egress](developers/NETWORK_EGRESS.en.md) · [Work modes](developers/INTERACTION_MODES.en.md) · [Subtask handoff](developers/AGENT_HARNESS.en.md) |
| Embed an app or write a client | [Runtime applications](developers/RUNTIME_APP_GUIDE.en.md) · [HTTP/SSE](developers/RUNTIME_HTTP_API.md) · [Headless NDJSON](developers/STREAM_JSON.en.md) · [ACP](developers/ACP.en.md) · [A2A](developers/A2A.en.md) · [Image attachments](developers/IMAGE_ATTACHMENTS.en.md) |

## Maintaining the project

[Architecture](maintainers/ARCHITECTURE.en.md) · [State ownership and consistency](maintainers/ARCHITECTURE_BOUNDARIES.en.md) · [A2A adapter](maintainers/A2A.en.md) · [CI/CD](maintainers/CI_CD.en.md) · [Release checklist](maintainers/RELEASING.md) · [Development plans](plan/README.en.md)

## Participation and support

[Contributing](policy/CONTRIBUTING.en.md) · [Code of conduct](policy/CODE_OF_CONDUCT.md) · [Governance](policy/GOVERNANCE.md) · [Support](policy/SUPPORT.md) · [Security reporting](policy/SECURITY.md) · [MIT license](../LICENSE)

## Editing the docs

Choose a directory by primary audience. Keep one linked Chinese/English pair per topic and reference the appropriate language from other pages. Update the relevant guide for shipped behavior and use plans for pending designs. When changing links, check the repository home page, package guides and CI references. [Project overview](../README.md) · [Build instructions](../build/README.md)
