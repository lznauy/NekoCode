#!/usr/bin/env bash

set -euo pipefail

go=false
website=false
repository=false
docs=false

if [[ "${1:-false}" == "true" ]]; then
  go=true
  website=true
  repository=true
  docs=true
else
  while IFS= read -r -d '' path; do
    [[ "$path" == *.md ]] && docs=true

    case "$path" in
      *.go | go.mod | go.sum | build/makefile | agent/mode/*.md | provider/catalog/snapshot.json | examples/subagent-demo/reviewer/role.yaml | tools/sandbox/impl/browser-check.mjs | tools/compose/*.js | scripts/test-runtime-sdk.sh | scripts/test-home.sh | agent/prompt/*.md | agent/subagent/prompts/*.md | extension/roles/builtin/*/role.yaml | extension/skills/bundled/*.md | tools/filesystem/edit/*.md | evals/go.mod | evals/go.sum | evals/agent_eval/* | evals/tests/* | evals/cases/* | evals/suites/* | evals/browser-package.json | docs/developers/RUNTIME_HTTP_API.md | .github/workflows/go.yml)
        go=true
        ;;
    esac

    case "$path" in
      website/*.md) ;;
      website/* | .github/workflows/website.yml)
        website=true
        ;;
    esac

    case "$path" in
      .github/* | scripts/*)
        repository=true
        ;;
    esac

    [[ "$path" == ".github/workflows/docs.yml" ]] && docs=true
  done
fi

printf 'go=%s\n' "$go"
printf 'website=%s\n' "$website"
printf 'repository=%s\n' "$repository"
printf 'docs=%s\n' "$docs"
