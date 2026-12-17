# CI and release pipelines

[简体中文](CI_CD.md)

## Branches and triggers

On pushes and PRs to `master`, [CI](../../.github/workflows/ci.yml) selects checks by changed path. `CI / gate` aggregates the results. Release runs reuse the same orchestration and force all checks.

| Changed paths | Checks |
| --- | --- | --- |
| Go, module files, embedded assets, offline evals, HTTP API contract | gofmt, build, test, vet, race, govulncheck, Windows entry-point cross-build, architecture boundaries and offline evaluations. |
| Non-Markdown files in `website` | Website lint and build. |
| `.github`, `scripts` | Actionlint, ShellCheck, installer, path classification and star-history generator tests. |
| Markdown | Offline checks of local links and heading fragments. |

## Release gates and builds

[Release](../../.github/workflows/release.yml) verifies full SemVer, the remote annotated tag object, peeled commit, checkout SHA and matching dated section in the Chinese changelog. A manual run takes an existing tag and uses its SHA for validation, builds and publication. Rerunning excludes fixes merged later into `master`.

Linux amd64/arm64 binaries use Zig cross-compilation. macOS uses matching runners. Builds use `-trimpath` and inject the tag into `nekocode/internal/version.Version` with `-ldflags`. Intermediate artifacts are kept for seven days. Normal CI is read-only. Only the final release job can write releases, request OIDC tokens and issue attestations. The installer verifies the download before replacing an installation and uses bundled checksums for v0.4.2. [Release checklist and failure handling](RELEASING.md)

## Repository maintenance

[Star History](../../.github/workflows/update-star-history.yml) generates light and dark SVGs every six hours or on demand and writes them to the separate `star-history` branch. On first use, generate and verify the assets before referencing them in READMEs. Maintainers update Go, npm and Actions dependencies by PR as needed.
