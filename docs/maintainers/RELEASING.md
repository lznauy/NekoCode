# Release checklist

[简体中文](RELEASING.zh-CN.md)

Only the release manager creates official releases. Patch releases deliver compatible fixes. Minor releases may add features and must document migrations. Before 1.0, public Go APIs can change in minor versions. Record each breaking change in the changelog.

1. Select a tested commit on clean `master`. Move both sets of `Unreleased` entries into `docs/users/releases/vX.Y.Z.md`. Use `# vX.Y.Z - YYYY-MM-DD` followed by `## English` and `## 简体中文`. Include breaking changes and migration steps in both languages. In the [English](../users/releases/CHANGELOG.en.md) and [Chinese](../users/releases/CHANGELOG.md) changelogs, add `## vX.Y.Z - YYYY-MM-DD` below `Unreleased` and link to the corresponding language section.
2. Run the local checks in [Contributing](../policy/CONTRIBUTING.en.md), start the TUI on at least one supported platform and test the installer in a temporary directory.
3. Create and push an annotated SemVer tag, for example `git tag -a vX.Y.Z -m "vX.Y.Z"` and `git push origin vX.Y.Z`. Wait for the [release pipeline](CI_CD.en.md).
4. Download the four platform binaries, `sbom.spdx.json` and `SHA256SUMS`. Run `sha256sum -c SHA256SUMS` and check build provenance. Install with `sh scripts/install.sh --version <tag> --dir <temporary-directory>` and check `go version -m` and the version in the TUI. Review generated release notes before announcing.
5. If a public artifact or checksum is wrong, remove the faulty release immediately and publish a corrected patch version. Never move a published tag or replace assets under it.
