# Contributing

[简体中文](CONTRIBUTING.md)

Use the Go version in [go.mod](../../go.mod). Zig is optional for CGO cross-compilation. Work on the `website` website requires Node.js 20.9.0 or later. Discuss public interfaces, dependencies and security boundaries under the [governance policy](GOVERNANCE.md).

## Code and checks

Keep each change focused on one task. Preserve error and cancellation behavior. Use comments for constraints and design choices. Cover new behavior and fixes with focused tests of observable outcomes. Check byte-level golden tests in `agent/prompt` when changing prompts. Format changed Go files with gofmt and run:

```sh
go build ./...
make -f build/makefile test
go vet ./...
make -f build/makefile test TEST_FLAGS=-race
govulncheck ./...
```

The Make target runs each package in a temporary home. Plain `go test` may still append to local diagnostic logs. To isolate one package, run `go test -exec="sh '$PWD/scripts/test-home.sh'" ./internal/app` from the repository root.

Run the following targeted subtask checks. The optional live-model check uses your local configuration and incurs model charges.

```sh
go test ./client/tui -run 'Hundred|TaskListRefresh|TaskHistory' -count=1
go test ./tools/executor -run TaskQueue -count=1
NEKOCODE_SUBAGENT_LIVE=1 go test ./internal/app -run '^TestSubagentLiveModelAcceptance$' -count=1 -v
```

## Submitting changes

Make commits independently revertible and state what changed, why and the related issue. Fill out the summary, test plan and manual verification in the [PR template](../../.github/PULL_REQUEST_TEMPLATE.md). Add user-visible changes to the [changelog](../users/releases/CHANGELOG.en.md). Update both languages for affected topics and follow the [documentation index](../README.en.md).

Describe the threat model, trust boundaries and failure behavior for security-sensitive changes and check maintenance status before adding dependencies. [Architecture boundaries](../maintainers/ARCHITECTURE_BOUNDARIES.en.md) · [CI gates](../maintainers/CI_CD.en.md) · [Code of conduct](CODE_OF_CONDUCT.md)
