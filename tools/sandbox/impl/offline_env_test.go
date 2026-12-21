package impl

import (
	"path/filepath"
	"slices"
	"testing"
)

func TestOfflineEnvDefaultsApplyOnlyWhenOfflineAndUnset(t *testing.T) {
	dir := t.TempDir()
	base := []string{"HOME=/original"}

	got := applyWritableToolEnv(slices.Clone(base), dir, true)
	for _, want := range []string{
		"HOME=/original",
		"XDG_CACHE_HOME=" + filepath.Join(dir, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(dir, "state"),
		"GOCACHE=" + filepath.Join(dir, "cache", "go-build"),
		"pnpm_config_state_dir=" + filepath.Join(dir, "pnpm-state"),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_OPTIONAL_LOCKS=0",
		"PYTHONDONTWRITEBYTECODE=1",
		"UV_OFFLINE=1",
		"CARGO_NET_OFFLINE=true",
		"COREPACK_ENABLE_DOWNLOAD_PROMPT=0",
		"npm_config_update_notifier=false",
		"npm_config_audit=false",
		"npm_config_fund=false",
		"pnpm_config_verify_deps_before_run=false",
		"NEXT_TELEMETRY_DISABLED=1",
		"DOTNET_CLI_TELEMETRY_OPTOUT=1",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("missing %s in %v", want, got)
		}
	}

	// Online runs keep cache/state redirection without forcing offline flags.
	online := applyWritableToolEnv(slices.Clone(base), dir, false)
	for _, forbidden := range []string{"CARGO_NET_OFFLINE=true", "UV_OFFLINE=1", "pnpm_config_verify_deps_before_run=false"} {
		if slices.Contains(online, forbidden) {
			t.Errorf("offline flag %s leaked into online env", forbidden)
		}
	}

	// Explicit companion overrides must prevent injecting the default.
	override := applyOfflineDefaults([]string{"npm_config_verify_deps_before_run=true", "CARGO_NET_OFFLINE=false"})
	if slices.Contains(override, "pnpm_config_verify_deps_before_run=false") || slices.Contains(override, "CARGO_NET_OFFLINE=true") {
		t.Errorf("explicit override was overwritten: %v", override)
	}
}
