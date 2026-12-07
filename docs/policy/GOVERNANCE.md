# Governance

[简体中文](GOVERNANCE.zh-CN.md)

The repository owner manages releases and has final review responsibility for security boundaries, public APIs, persistence formats and release automation. Submit small fixes and documentation directly by pull request. Open an issue before changing public APIs or security boundaries, adding a dependency or introducing a roadmap item. Record accepted decisions and rationale in the issue or architecture docs. Silence does not imply approval.

Each PR requires passing CI and maintainer review. When a second qualified maintainer is available, authors need their review before merging their own PR. Security-sensitive changes require explicit threat-model review. Maintainers may request tests, a migration path or a narrower change. Delegate ownership by updating this policy and [CODEOWNERS](../../.github/CODEOWNERS) in one PR.

Released changelog entries are historical records. Correct only clear factual errors. The release manager selects a tested commit, tags it and verifies artifacts using the [release checklist](../maintainers/RELEASING.md). Participation follows the [code of conduct](CODE_OF_CONDUCT.md). Report vulnerabilities under the [security policy](SECURITY.md).
