package impl

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestScratchEnvironmentPreservesHomeAndDoesNotMutateCaller(t *testing.T) {
	env := []string{"HOME=/original", "GOPATH=/modules", "GOCACHE=/read-only", "TMPDIR=/tmp"}
	original := slices.Clone(env)
	dir := t.TempDir()
	got := commandEnvironment(env, Profile{ScratchDir: dir})
	for _, want := range []string{
		"HOME=/original",
		"GOPATH=/modules",
		"TMPDIR=/tmp",
		"NEKOCODE_SCRATCH=" + dir,
		"GOCACHE=" + filepath.Join(dir, "cache", "go-build"),
		"pnpm_config_state_dir=" + filepath.Join(dir, "pnpm-state"),
		"pnpm_config_verify_deps_before_run=false",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	// Online runs and explicit user overrides must stay untouched.
	online := commandEnvironment(env, Profile{ScratchDir: dir, Network: true})
	if slices.Contains(online, "pnpm_config_verify_deps_before_run=false") {
		t.Errorf("offline pnpm override leaked into online profile: %v", online)
	}
	explicit := commandEnvironment(append(slices.Clone(env), "pnpm_config_verify_deps_before_run=true"), Profile{ScratchDir: dir})
	if slices.Contains(explicit, "pnpm_config_verify_deps_before_run=false") {
		t.Errorf("overrode explicit pnpm_config_verify_deps_before_run: %v", explicit)
	}
	if !slices.Equal(env, original) {
		t.Fatal("caller environment mutated")
	}
}
