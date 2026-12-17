## Summary

<!-- Brief description of the change. Reference ROADMAP task IDs (e.g. T4) when relevant. -->

## Compatibility and Security

<!-- List user-visible or API-breaking changes. For security-sensitive work, describe the threat model, trust boundaries, and failure modes. Write "None" when neither applies. -->

## Test Plan

<!-- How did you test this? -->

- [ ] Build passes (`go build ./...`)
- [ ] Tests pass (`make -f build/makefile test`)
- [ ] Race detector passes (`make -f build/makefile test TEST_FLAGS=-race`)
- [ ] `docs/users/releases/CHANGELOG.md` updated (if user-facing change)
- [ ] Documentation updated (if behavior, configuration, or APIs changed)
- [ ] Manual testing done
