package skills

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"nekocode/internal/testutil"
)

func TestDiscoverAndLoad(t *testing.T) {
	td := t.TempDir()
	sd := filepath.Join(td, "test-skill")
	testutil.Check(t, os.MkdirAll(sd, 0755))
	testutil.Check(t, os.WriteFile(filepath.Join(sd, "SKILL.md"), []byte(`---
name: test-skill
description: A test skill
when_to_use: legacy trigger field should be ignored
context: inline
disable-model-invocation: true
---

# Test Skill

This is the test skill body.
`), 0644))
	testutil.Check(t, os.WriteFile(filepath.Join(sd, "helper.txt"), []byte("helper"), 0644))

	paths := discoverSkills([]string{td})
	if len(paths) != 1 {
		t.Fatalf("expected 1 discovered skill, got %d", len(paths))
	}

	sk, err := loadSkill(paths[0])
	if err != nil {
		t.Fatalf("loadSkill: %v", err)
	}

	if sk.Name != "test-skill" {
		t.Errorf("name = %q", sk.Name)
	}
	if sk.Description != "A test skill" {
		t.Errorf("description = %q", sk.Description)
	}
	if sk.Context != "inline" || !sk.DisableModelInvocation {
		t.Fatal("supported execution metadata not parsed")
	}
	if sk.Content != "# Test Skill\n\nThis is the test skill body." {
		t.Errorf("content = %q", sk.Content)
	}
	if len(sk.Files) != 1 || !strings.HasSuffix(sk.Files[0], "helper.txt") {
		t.Errorf("files = %v", sk.Files)
	}
}

func TestLoadErrors(t *testing.T) {
	_, err := parseSkillContent("no frontmatter")
	if err == nil {
		t.Error("expected error for missing frontmatter")
	}
	_, err = parseSkillContent("---\nname: x\n---")
	if err == nil {
		t.Error("expected error for missing description")
	}
	_, err = parseSkillContent("---\nname: x\n---\nbody")
	if err == nil || !strings.Contains(err.Error(), "description") {
		t.Error("expected missing description error")
	}
}

func TestSkillRejectsBlankDescription(t *testing.T) {
	_, err := parseSkillContent("---\nname: demo\ndescription: \" 　\"\n---\nInstructions")
	if err == nil || !strings.Contains(err.Error(), "description") {
		t.Fatalf("expected missing description error, got %v", err)
	}
}

func TestSkillNameRejectsUnicodeWhitespace(t *testing.T) {
	for _, name := range []string{"has space", "has\ttab", "has\nnewline", "has\u00a0nbsp", "has\u2003em-space", "has\u3000ideographic-space", " \t\u00a0"} {
		t.Run(name, func(t *testing.T) {
			_, err := parseSkillContent("---\nname: " + fmt.Sprintf("%q", name) + "\ndescription: test\n---\nbody")
			if err == nil || !strings.Contains(err.Error(), "$ command identifier") || !strings.Contains(err.Error(), "whitespace") {
				t.Fatalf("expected command identifier whitespace error for %q, got %v", name, err)
			}
		})
	}
}

func TestSkillNameAllowsNonWhitespaceCharacters(t *testing.T) {
	const name = "deploy.prod+工具"
	sk, err := parseSkillContent("---\nname: " + name + "\ndescription: test\n---\nbody")
	if err != nil {
		t.Fatal(err)
	}
	if sk.Name != name {
		t.Fatalf("name = %q, want %q", sk.Name, name)
	}
}

func TestBundledSkills(t *testing.T) {
	got := bundledSkills()
	want := map[string][]string{
		"skill-creator": {"Create", "skill"},
		"hunt":          {"Diagnose", "root cause", "debug"},
		"think":         {"architecture", "plan", "before coding"},
		"check":         {"Review", "diff", "after implementation"},
	}
	if len(got) != len(want) {
		t.Fatalf("bundled skills = %d, want %d", len(got), len(want))
	}
	for _, sk := range got {
		triggers, ok := want[sk.Name]
		if !ok {
			t.Errorf("unexpected bundled skill %q", sk.Name)
			continue
		}
		if sk.Description == "" || sk.Content == "" {
			t.Errorf("bundled skill %q is incomplete", sk.Name)
		}
		for _, trigger := range triggers {
			if !strings.Contains(sk.Description, trigger) {
				t.Errorf("bundled skill %q description missing trigger %q", sk.Name, trigger)
			}
		}
		delete(want, sk.Name)
	}
	if len(want) != 0 {
		t.Errorf("missing bundled skills: %v", want)
	}
}

func TestSkillMetadataCannotSetRuntimeFields(t *testing.T) {
	sk, err := ParseContent("---\nname: sample\ndescription: test\ncontent: discarded\nfiles: [/external]\ndir: /external\nmetadata: {source: other}\n---\nbody")
	if err != nil || sk.Dir != "" || len(sk.Files) != 0 || strings.TrimSpace(sk.Content) != "body" {
		t.Fatalf("metadata overrode discovered skill data: %+v %v", sk, err)
	}
}

func TestUnsupportedExecutionFields(t *testing.T) {
	for _, field := range []string{"context: fork", "context: unknown", "allowed-tools: []", "allowed-tools: null", "agent: ''", "max_steps: 0", "context_window: 0", "context: inline\n<<: {agent: coder}"} {
		t.Run(field, func(t *testing.T) {
			_, err := parseSkillContent("---\nname: x\ndescription: test\n" + field + "\n---\nbody")
			if err == nil || !strings.Contains(err.Error(), "unsupported") {
				t.Fatalf("expected explicit unsupported error, got %v", err)
			}
		})
	}
}

func TestBundledCreatorDraftIsLoadable(t *testing.T) {
	const fence = "```yaml\n"
	_, draft, ok := strings.Cut(bundledMetaContent, fence)
	if !ok {
		t.Fatal("missing draft template")
	}
	draft, _, ok = strings.Cut(draft, "```")
	if !ok {
		t.Fatal("unterminated draft template")
	}
	sk, err := parseSkillContent(draft)
	if err != nil {
		t.Fatalf("creator draft cannot load: %v", err)
	}
	if !strings.Contains(sk.Content, "## Steps") || !strings.Contains(sk.Content, "## Output") {
		t.Fatalf("missing workflow scaffold: %s", sk.Content)
	}
}

func TestSkillFrontmatterDelimiters(t *testing.T) {
	for _, input := range []string{
		"---name: example\ndescription: test\n---\nbody",
		"---\nname: example\ndescription: test\n----\nbody",
	} {
		if _, err := parseSkillContent(input); err == nil {
			t.Errorf("accepted malformed frontmatter %q", input)
		}
	}
	for _, prefix := range []string{"", "\ufeff"} {
		input := prefix + "--- \r\nname: example\r\n---notes: keep\r\ndescription: |-\r\n  first\r\n  ---\r\n  last\r\n---\t\r\n# Body"
		sk, err := parseSkillContent(input)
		if err != nil {
			t.Errorf("parse: %v", err)
		} else if sk.Description != "first\n---\nlast" || sk.Content != "# Body" {
			t.Errorf("description %q, body %q", sk.Description, sk.Content)
		}
	}
}

func TestSkillBodyPreservesIndentedMarkdown(t *testing.T) {
	const body = "    first line\n    second line"
	sk, err := ParseContent("---\nname: example\ndescription: test\n---\n\n" + body + "\n")
	if err != nil || sk.Content != body || !strings.Contains(FormatForContext(sk), body) {
		t.Fatalf("indented skill body lost: %+v, %v", sk, err)
	}
}

func TestLinkedSkillExposesReadableCompanionFiles(t *testing.T) {
	source, installed := t.TempDir(), t.TempDir()
	manifest := filepath.Join(source, "SKILL.md")
	if err := os.WriteFile(manifest, []byte("---\nname: linked\ndescription: example\n---\nbody"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "notes.txt"), []byte("reference"), 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(installed, "SKILL.md")
	if err := os.Symlink(manifest, path); err != nil {
		t.Skip(err)
	}
	sk, err := loadSkill(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(sk.Files) != 1 {
		t.Fatalf("companion files = %v", sk.Files)
	}
	for _, path := range []string{sk.Files[0], filepath.Join(sk.Dir, "notes.txt")} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "reference" {
			t.Errorf("unreadable skill reference %q: %v", path, err)
		}
	}
}
