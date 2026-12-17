#!/bin/sh

set -eu

classify='./scripts/classify-ci-paths.sh'

assert_paths() {
  expected="$(printf 'go=%s\nwebsite=%s\nrepository=%s\ndocs=%s' "$1" "$2" "$3" "$4")"
  shift 4
  actual="$(printf '%s\0' "$@" | bash "$classify" false)"
  test "$actual" = "$expected" || {
    printf 'unexpected classification for: %s\nexpected:\n%s\nactual:\n%s\n' "$*" "$expected" "$actual" >&2
    exit 1
  }
}

assert_paths false false false true 'docs/CI CD.md'
assert_paths true false false true agent/prompt/system_zh.md
assert_paths true false false true agent/subagent/prompts/subagent.md
assert_paths true false false true extension/skills/bundled/meta/SKILL.md
assert_paths true false false true tools/filesystem/edit/edit_description.md
assert_paths true false false true agent/mode/plan.md
assert_paths true false false false examples/subagent-demo/reviewer/role.yaml
assert_paths true false false false provider/catalog/snapshot.json
assert_paths true false false false extension/roles/builtin/coder/role.yaml
assert_paths true false false false tools/sandbox/impl/browser-check.mjs
assert_paths true false false false tools/compose/tools.js
assert_paths true false false false tools/compose/internal/table/formatter.js
assert_paths true false true false scripts/test-runtime-sdk.sh
assert_paths true false true false scripts/test-home.sh
assert_paths true false false false evals/agent_eval/runner.py
assert_paths true false false true evals/cases/review-clean/prompt.md
assert_paths true false false false evals/go.mod
assert_paths true false false false go.mod
assert_paths true false false false go.sum
assert_paths true false false false build/makefile
assert_paths true false false true docs/developers/RUNTIME_HTTP_API.md
assert_paths false true false false website/app/page.tsx
assert_paths true false true false .github/workflows/go.yml
assert_paths false false true true .github/workflows/docs.yml
assert_paths false false true false scripts/install.sh

expected_all="$(printf 'go=true\nwebsite=true\nrepository=true\ndocs=true')"
test "$(bash "$classify" true)" = "$expected_all"

echo 'CI path classification tests passed'
