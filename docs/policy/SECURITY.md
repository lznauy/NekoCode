# Security policy

[简体中文](SECURITY.zh-CN.md)

Security fixes target the latest tagged release and `master`. Report vulnerabilities privately and keep details out of public issues. [Email](mailto:lznauyfine@gmail.com) · [GitHub private vulnerability reporting, when enabled](https://github.com/lznauy/NekoCode/security/advisories/new)

Include the version or commit SHA, impact, minimal reproduction and any known mitigation. The maintainer will acknowledge a complete report within seven days. Fix timing is separate. Coordinate public disclosure to give users time to upgrade.

Reports may concern prompt injection, tool permissions, shell and file boundaries, credential or log exposure, outbound requests, the installer and local session storage. Describe the threat model and add boundary regression tests for changes in these areas.

CI uses `govulncheck` to detect reachable vulnerabilities. Call logs retain usage, endpoint origins and diagnostic hashes while omitting prompts, request bodies, response text and credentials. Permission rules and sandboxing constrain tool execution. Releases include checksums, an SBOM and build provenance. The installer verifies the digest before replacing a binary. [Approval settings](../users/configuration/CONFIGURATION_GUIDE.en.md) · [Release pipeline](../maintainers/CI_CD.en.md)
